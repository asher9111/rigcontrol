package power_test

import (
	"testing"
	"time"

	"rigcontrol/internal/power"
)

// The real implementation is never called here: a test must not reboot,
// shut down or log off the machine it runs on.
func TestNewImplementsPower(t *testing.T) {
	var p power.Power = power.New()
	if p == nil {
		t.Fatal("New returned nil")
	}
	if power.Delay != 10*time.Second {
		t.Errorf("Delay = %v", power.Delay)
	}
}
