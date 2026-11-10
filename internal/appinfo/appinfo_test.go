package appinfo

import "testing"

// A development or debug build sits in a source tree. Updating it, or pointing a sign-in entry at it,
// would act on a build folder.
func TestOnlyAReleaseVersionCountsAsInstalled(t *testing.T) {
	cases := map[string]bool{
		"0.2.0":       true,
		"1.0.0":       true,
		"dev":         false,
		"0.2.0-dev":   false,
		"0.2.0-debug": false,
	}
	for version, want := range cases {
		if got := isInstalledVersion(version); got != want {
			t.Errorf("isInstalledVersion(%q) = %v, want %v", version, got, want)
		}
	}
}
