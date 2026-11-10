package obs

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTheScenePreviewIsTheDataURIOBSReturns(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.previewURI = "data:image/jpeg;base64,AAAA"

	got := f.controller.ScenePreview()

	if got != "data:image/jpeg;base64,AAAA" {
		t.Fatalf("preview = %q", got)
	}
	if !f.client.called("GetSourceScreenshot:Dota:jpg:480x270") {
		t.Fatalf("calls = %v", f.client.order())
	}
}

func TestTheScenePreviewIsBlankWhenOBSRefuses(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.previewErr = &rejectedError{"no such source"}

	if got := f.controller.ScenePreview(); got != "" {
		t.Fatalf("preview = %q, want blank", got)
	}
}

func TestTheScenePreviewIsBlankWhileOBSIsDown(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.dial = func(connectConfig) (client, error) { return nil, errors.New("connection refused") }
	f.controller.setClient(nil)
	f.health.SetConnected(false)

	if got := f.controller.ScenePreview(); got != "" {
		t.Fatalf("preview = %q, want blank", got)
	}
	if f.client.count("GetSourceScreenshot") != 0 {
		t.Fatal("asked a disconnected OBS for a screenshot")
	}
}

func TestAudioInputsReadsTheRightPropertyOfAHiddenProbe(t *testing.T) {
	cases := []struct {
		kind, obsKind, property string
	}{
		{"application", kindApplication, "window"},
		{"output", kindOutput, "device_id"},
		{"input", kindInput, "device_id"},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			f := newControllerFixture(t, nil)
			f.client.items = []propertyItem{{Name: "Speakers (Realtek)", Value: "{0.0.0}.{abc}"}, {Name: "Default", Value: "default"}}

			got, err := f.controller.AudioInputs(tc.kind)

			if err != nil {
				t.Fatal(err)
			}
			want := []AudioInputOption{{Value: "{0.0.0}.{abc}", Label: "Speakers (Realtek)"}, {Value: "default", Label: "Default"}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("options = %+v", got)
			}
			if !f.client.called("CreateHiddenInput:Dota:"+tc.obsKind) || !f.client.called("GetInputPropertyItems:"+tc.property) {
				t.Fatalf("calls = %v", f.client.order())
			}
		})
	}
}

// A probe left behind would sit in the scene as a hidden item forever.
func TestTheAudioProbeIsRemovedEvenWhenTheListFails(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.itemsErr = errTimeout

	got, err := f.controller.AudioInputs("output")

	if err != nil || len(got) != 0 {
		t.Fatalf("options = %+v, err = %v, want an empty list", got, err)
	}
	probe := f.client.inputs[len(f.client.inputs)-1].Name
	if !strings.HasPrefix(probe, probePrefix) || !f.client.called("RemoveInput:"+probe) {
		t.Fatalf("probe %q was not removed: %v", probe, f.client.order())
	}
}

func TestEachAudioProbeHasItsOwnName(t *testing.T) {
	f := newControllerFixture(t, nil)

	f.controller.AudioInputs("output")
	f.controller.AudioInputs("input")

	if first, second := f.client.inputs[0].Name, f.client.inputs[1].Name; first == second {
		t.Fatalf("two enumerations shared the probe %q", first)
	}
}

func TestNoAudioProbeMeansNoListAndNothingToRemove(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.client.hiddenErr = &rejectedError{"scene not found"}

	got, err := f.controller.AudioInputs("input")

	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("options = %#v, err = %v, want an empty non-nil list", got, err)
	}
	if f.client.count("GetInputPropertyItems") != 0 || f.client.count("RemoveInput") != 0 {
		t.Fatalf("calls = %v", f.client.order())
	}
}

func TestAudioInputsIsEmptyWhileOBSIsDown(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.dial = func(connectConfig) (client, error) { return nil, errors.New("connection refused") }
	f.controller.setClient(nil)
	f.health.SetConnected(false)

	got, err := f.controller.AudioInputs("application")

	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("options = %#v, err = %v, want an empty non-nil list", got, err)
	}
}

func TestAnUnknownAudioKindIsAnError(t *testing.T) {
	f := newControllerFixture(t, nil)

	_, err := f.controller.AudioInputs("webcam")

	if !errors.Is(err, ErrUnknownAudioKind) || !strings.Contains(err.Error(), "webcam") {
		t.Fatalf("err = %v", err)
	}
	if f.client.count("CreateHiddenInput") != 0 {
		t.Fatal("a probe was created for a kind that doesn't exist")
	}
}
