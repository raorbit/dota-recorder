package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseHeroSlugsStripsThePrefixAndDeduplicates(t *testing.T) {
	body := []byte(`[
		{"name": "npc_dota_hero_antimage"},
		{"name": "npc_dota_hero_AXE"},
		{"name": "npc_dota_hero_antimage"},
		{"name": ""},
		{"other": "ignored"}
	]`)

	got, err := parseHeroSlugs(body)
	if err != nil {
		t.Fatalf("parseHeroSlugs: %v", err)
	}
	if want := []string{"antimage", "axe"}; !slices.Equal(got, want) {
		t.Fatalf("slugs = %v, want %v", got, want)
	}
}

func TestParseHeroSlugsRejectsUnusableBodies(t *testing.T) {
	for _, body := range []string{`{"error": "rate limited"}`, `[]`, `[{"id": 1}]`, `not json`} {
		if slugs, err := parseHeroSlugs([]byte(body)); err == nil {
			t.Fatalf("parseHeroSlugs(%q) = %v, want an error", body, slugs)
		}
	}
}

func TestRecordedPortraitsReadsTheMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	if err := os.WriteFile(marker, []byte("2026-07-14\n127 portraits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := recordedPortraits(marker); got != 127 {
		t.Fatalf("recordedPortraits = %d, want 127", got)
	}
	if got := recordedPortraits(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("recordedPortraits on a missing file = %d, want 0", got)
	}
}

func TestDownloadPortraitSkipsAnExistingFileUnlessForced(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte("new art"))
	}))
	defer server.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "axe.png")
	if err := os.WriteFile(dest, []byte("old art"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := downloadPortrait("axe", dir, server.URL+"/", false); err != nil {
		t.Fatalf("downloadPortrait: %v", err)
	}
	if requests != 0 {
		t.Fatalf("an existing portrait was downloaded again (%d requests)", requests)
	}

	if err := downloadPortrait("axe", dir, server.URL+"/", true); err != nil {
		t.Fatalf("downloadPortrait forced: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new art" {
		t.Fatalf("content = %q, want the refreshed art", got)
	}
}

func TestDownloadAllReportsOnlyTheFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad.png" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("art"))
	}))
	defer server.Close()

	dir := t.TempDir()
	failures := downloadAll([]string{"good", "bad", "fine"}, dir, server.URL+"/", false)

	if !slices.Equal(failures, []string{"bad"}) {
		t.Fatalf("failures = %v, want [bad]", failures)
	}
	for _, name := range []string{"good.png", "fine.png"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
