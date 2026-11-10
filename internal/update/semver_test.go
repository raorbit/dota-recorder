package update

import "testing"

func TestVersionsCompareBySemverPrecedence(t *testing.T) {
	// Each is lower than the next.
	ordered := []string{
		"0.1.20",
		"0.2.0-alpha",
		"0.2.0-alpha.1",
		"0.2.0-alpha.beta",
		"0.2.0-beta",
		"0.2.0-beta.2",
		"0.2.0-beta.11",
		"0.2.0-rc.1",
		"0.2.0",
		"0.2.1",
		"0.10.0",
		"1.0.0",
		"10.0.0",
	}
	for i := 0; i+1 < len(ordered); i++ {
		a, err := parseSemver(ordered[i])
		if err != nil {
			t.Fatal(err)
		}
		b, err := parseSemver(ordered[i+1])
		if err != nil {
			t.Fatal(err)
		}
		if a.compare(b) != -1 || b.compare(a) != 1 {
			t.Errorf("%s should sort below %s", ordered[i], ordered[i+1])
		}
	}
	a, _ := parseSemver("1.2.3+build.5")
	b, _ := parseSemver("1.2.3")
	if a.compare(b) != 0 {
		t.Error("build metadata changed precedence")
	}
}

func TestMalformedVersionsAreRejected(t *testing.T) {
	for _, s := range []string{"", "dev", "1", "1.2", "1.2.3.4", "01.2.3", "1.2.x", "1.2.3-", "1.2.3+", "1.2.3-a..b", "-1.2.3", "v1.2.3"} {
		if _, err := parseSemver(s); err == nil {
			t.Errorf("parsed %q", s)
		}
	}
}

func TestOnlyAHigherVersionIsNewer(t *testing.T) {
	if !versionNewer("1.3.0", "1.2.9") || versionNewer("1.2.0", "1.2.0") || versionNewer("1.2.0", "1.3.0") || versionNewer("junk", "1.0.0") {
		t.Fatal("versionNewer disagrees with semver")
	}
}
