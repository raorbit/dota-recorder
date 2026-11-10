package bridge

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/obs"
)

func TestTheScenePreviewIsTheFrameOBSGave(t *testing.T) {
	f := newFixture(t)
	f.obs.preview = "data:image/jpeg;base64,AAAA"

	rec := f.get("/obs/preview")

	wantStatus(t, rec, http.StatusOK)
	if got := decode[scenePreview](t, rec).DataURI; got == nil || *got != "data:image/jpeg;base64,AAAA" {
		t.Fatalf("dataUri = %v", got)
	}
}

// The key is always there, null included, so the page's fetch never has to guess at the shape.
func TestTheScenePreviewIsAnExplicitNullWithoutAFrame(t *testing.T) {
	cases := map[string]func(*Options){
		"OBS has no frame":  func(*Options) {},
		"a dry run, no OBS": func(opts *Options) { opts.OBS = nil },
	}
	for name, customize := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, customize)

			rec := f.get("/obs/preview")

			wantStatus(t, rec, http.StatusOK)
			if body := strings.TrimSpace(rec.Body.String()); body != `{"dataUri":null}` {
				t.Fatalf("body = %s", body)
			}
		})
	}
}

func TestAudioInputsListsWhatOBSOffersForTheKind(t *testing.T) {
	f := newFixture(t)
	f.obs.inputs = []obs.AudioInputOption{{Value: "{0.0.0}.{abc}", Label: "Speakers"}, {Value: "default", Label: "Default"}}

	rec := f.get("/audio/inputs?kind=output")

	wantStatus(t, rec, http.StatusOK)
	if got := decode[[]obs.AudioInputOption](t, rec); !reflect.DeepEqual(got, f.obs.inputs) {
		t.Fatalf("options = %+v", got)
	}
	if !reflect.DeepEqual(f.obs.kindsAsked, []string{"output"}) {
		t.Fatalf("OBS was asked for %v", f.obs.kindsAsked)
	}
	// The picker reads these two keys.
	var raw []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || raw[0]["value"] != "{0.0.0}.{abc}" || raw[0]["label"] != "Speakers" {
		t.Fatalf("body = %s, err = %v", rec.Body.String(), err)
	}
}

func TestAudioInputsIsAnEmptyListNotNullWithNothingToOffer(t *testing.T) {
	cases := map[string]func(*Options){
		"OBS is down":       func(*Options) {},
		"a dry run, no OBS": func(opts *Options) { opts.OBS = nil },
	}
	for name, customize := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, customize)

			rec := f.get("/audio/inputs?kind=application")

			wantStatus(t, rec, http.StatusOK)
			if body := strings.TrimSpace(rec.Body.String()); body != "[]" {
				t.Fatalf("body = %s, want an empty list", body)
			}
		})
	}
}

func TestAnUnknownAudioKindIsRefusedBeforeOBSIsAsked(t *testing.T) {
	for _, target := range []string{"/audio/inputs?kind=webcam", "/audio/inputs"} {
		f := newFixture(t)

		rec := f.get(target)

		wantStatus(t, rec, http.StatusBadRequest)
		if message := failureMessage(t, rec); !strings.Contains(message, "application|output|input") {
			t.Fatalf("%s: message = %q", target, message)
		}
		if len(f.obs.kindsAsked) != 0 {
			t.Fatalf("%s: OBS was asked for %v", target, f.obs.kindsAsked)
		}
	}
}
