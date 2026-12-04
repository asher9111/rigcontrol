package testenv

import (
	"context"
	"errors"
	"testing"

	"rigcontrol/internal/peerapi"
)

// A default test node must not reach the real power backend or desktop.
func TestStartNode_NoRealPowerOrDesktop(t *testing.T) {
	n := StartNode(t, "rig")
	var pe *peerapi.Error
	err := n.Peer("rig").Power(context.Background(), "reboot")
	if !errors.As(err, &pe) || pe.Status != 503 {
		t.Fatalf("power on a default node: %v, want a 503 peer error", err)
	}
	if _, _, err := n.Peer("rig").Screenshot(context.Background(), 0); !errors.As(err, &pe) || pe.Status != 503 {
		t.Fatalf("screenshot on a default node: %v, want a 503 peer error", err)
	}
}
