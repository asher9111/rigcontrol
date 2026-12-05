package localapi

import (
	"testing"

	"rigcontrol/internal/peerapi/peertest"
)

func TestPool_LiveClientIsSeparateAndPooled(t *testing.T) {
	g := peertest.NewGroup(t, "rig", "work")
	pool := NewPool(g[0].Trust)
	t.Cleanup(pool.Close)
	fp, addr := g[1].Trust.Fingerprint(), g[1].Addr
	c, err := pool.Client(fp, addr)
	if err != nil {
		t.Fatal(err)
	}
	l1, err := pool.LiveClient(fp, addr)
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := pool.LiveClient(fp, addr)
	if l1 == c || l1.HTTP.Transport == c.HTTP.Transport {
		t.Error("live client shares the normal connection")
	}
	if l1 != l2 {
		t.Error("live client is not pooled")
	}
	if c2, _ := pool.Client(fp, addr); c2 != c {
		t.Error("normal client changed")
	}
}
