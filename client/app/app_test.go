package app

import (
	"testing"

	"snowlink.local/client/engine"
)

func TestSetModeRejectsInvalidWithoutMutation(t *testing.T) {
	a, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	orig := a.Settings().Mode
	if err := a.SetMode(engine.Mode("invalid_mode")); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if got := a.Settings().Mode; got != orig {
		t.Fatalf("settings.Mode mutated on invalid SetMode: got %q want %q", got, orig)
	}
}
