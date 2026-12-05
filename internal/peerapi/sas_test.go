package peerapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/sas"
)

func TestSAS_CallsFunc(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	calls := 0
	g[1].Server.SAS = func() error { calls++; return nil }
	if err := g[0].Client(g[1]).SAS(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("SAS called %d times", calls)
	}
}

func TestSAS_NotService503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	err := g[0].Client(g[1]).SAS(context.Background())
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Code != "not_service" {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, peerapi.ErrNotService) {
		t.Fatalf("err %v does not match ErrNotService", err)
	}
}

func TestSAS_UnavailableEdition503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.SAS = func() error { return sas.ErrUnavailable }
	err := g[0].Client(g[1]).SAS(context.Background())
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusServiceUnavailable || pe.Code != peerapi.CodeUnavailable ||
		pe.Message != "Ctrl+Alt+Del isn't available on this Windows edition" {
		t.Fatalf("err = %v", err)
	}
}

func TestSAS_OtherFailure500(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.SAS = func() error { return errors.New("boom") }
	var pe *peerapi.Error
	if err := g[0].Client(g[1]).SAS(context.Background()); !errors.As(err, &pe) || pe.Status != http.StatusInternalServerError {
		t.Fatalf("err = %v", err)
	}
}
