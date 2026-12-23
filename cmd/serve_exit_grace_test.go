package cmd

import (
	"testing"
	"time"
)

func TestBoundedFlowExitGrace(t *testing.T) {
	if f := serveCmd.Flags().Lookup("flow-exit-grace"); f == nil || f.DefValue != "5s" {
		t.Fatal("unexpected default grace")
	}
	for _, d := range []time.Duration{0, 5 * time.Second, time.Minute, 135 * time.Second, 180 * time.Second} {
		if err := validateExitGrace(d); err != nil {
			t.Errorf("%v: %v", d, err)
		}
	}
	for _, d := range []time.Duration{-time.Nanosecond, 180*time.Second + time.Nanosecond} {
		if validateExitGrace(d) == nil {
			t.Errorf("accepted %v", d)
		}
	}
}
