package fsm

import "testing"

// fallbackWithState is an encoder fallback that also tells about its switch, as the OBS config
// writer does.
type fallbackWithState struct {
	from  string
	drops int
}

func (f *fallbackWithState) FallBackToX264() bool            { return false }
func (f *fallbackWithState) AutoEncoderFallbackFrom() string { return f.from }
func (f *fallbackWithState) DropAutoEncoderFallback()        { f.drops++; f.from = "" }

func TestTheMachineReportsAndDropsTheFallbackItsEncoderFallbackKnows(t *testing.T) {
	fallback := &fallbackWithState{from: "jim_nvenc"}
	machine := New(Options{EncoderFallback: fallback})

	if got := machine.AutoEncoderFallbackFrom(); got != "jim_nvenc" {
		t.Fatalf("AutoEncoderFallbackFrom = %q, want jim_nvenc", got)
	}
	machine.DropAutoEncoderFallback()
	if fallback.drops != 1 || machine.AutoEncoderFallbackFrom() != "" {
		t.Fatalf("after the drop: %d drops, from %q", fallback.drops, machine.AutoEncoderFallbackFrom())
	}
}

func TestAMachineWithoutAFallbackStateReportsNone(t *testing.T) {
	machine := New(Options{EncoderFallback: fallbackFunc(func() bool { return true })})
	if got := machine.AutoEncoderFallbackFrom(); got != "" {
		t.Fatalf("AutoEncoderFallbackFrom = %q, want blank", got)
	}
	machine.DropAutoEncoderFallback()
}
