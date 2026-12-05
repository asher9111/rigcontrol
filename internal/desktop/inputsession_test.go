package desktop

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type recDesktop struct {
	got     []InputEvent
	failOn  string
	failErr error
}

func (r *recDesktop) Monitors(context.Context) ([]Monitor, error) { return nil, nil }
func (r *recDesktop) Screenshot(context.Context, int) ([]byte, Rect, error) {
	return nil, Rect{}, nil
}
func (r *recDesktop) Thumbnail(context.Context, int, int) ([]byte, Rect, error) {
	return nil, Rect{}, nil
}
func (r *recDesktop) Input(ctx context.Context, ev InputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.got = append(r.got, ev)
	if r.failOn != "" && ev.Kind == r.failOn {
		return r.failErr
	}
	return nil
}

func TestInputSession_ReleaseAllReverseOrder(t *testing.T) {
	d := &recDesktop{}
	s := NewInputSession(d)
	ctx := context.Background()
	for _, ev := range []InputEvent{
		{Kind: "keydown", Scan: 0x2A},
		{Kind: "keydown", Scan: 0x1E},
		{Kind: "keydown", Scan: 0x1E}, // repeat, must not double-count
		{Kind: "mousedown", Button: "left", X: 10, Y: 20},
		{Kind: "move", X: 30, Y: 40},
	} {
		if err := s.Apply(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	d.got = nil
	if err := s.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	want := []InputEvent{
		{Kind: "keyup", Scan: 0x1E},
		{Kind: "keyup", Scan: 0x2A},
		{Kind: "mouseup", Button: "left", X: 30, Y: 40},
	}
	if !reflect.DeepEqual(d.got, want) {
		t.Fatalf("got %+v\nwant %+v", d.got, want)
	}
	d.got = nil
	if err := s.ReleaseAll(ctx); err != nil || len(d.got) != 0 {
		t.Fatalf("second ReleaseAll sent %+v err %v", d.got, err)
	}
}

func TestInputSession_KeyupRemovesHeld(t *testing.T) {
	d := &recDesktop{}
	s := NewInputSession(d)
	ctx := context.Background()
	s.Apply(ctx, InputEvent{Kind: "keydown", Scan: 0x4B, Ext: true})
	s.Apply(ctx, InputEvent{Kind: "keydown", Scan: 0x4B}) // distinct from the extended key
	s.Apply(ctx, InputEvent{Kind: "keyup", Scan: 0x4B, Ext: true})
	s.Apply(ctx, InputEvent{Kind: "mousedown", Button: "right"})
	s.Apply(ctx, InputEvent{Kind: "mouseup", Button: "right"})
	d.got = nil
	if err := s.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	want := []InputEvent{{Kind: "keyup", Scan: 0x4B}}
	if !reflect.DeepEqual(d.got, want) {
		t.Fatalf("got %+v want %+v", d.got, want)
	}
}

func TestInputSession_ReleaseAllContinuesOnError(t *testing.T) {
	boom := errors.New("boom")
	d := &recDesktop{failOn: "keyup", failErr: boom}
	s := NewInputSession(d)
	ctx := context.Background()
	s.Apply(ctx, InputEvent{Kind: "keydown", Scan: 1})
	s.Apply(ctx, InputEvent{Kind: "keydown", Scan: 2})
	s.Apply(ctx, InputEvent{Kind: "mousedown", Button: "middle"})
	d.got = nil
	if err := s.ReleaseAll(ctx); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if len(d.got) != 3 {
		t.Fatalf("sent %d releases, want 3: %+v", len(d.got), d.got)
	}
}

func TestInputSession_FailedApplyNotTracked(t *testing.T) {
	d := &recDesktop{failOn: "keydown", failErr: errors.New("x")}
	s := NewInputSession(d)
	if err := s.Apply(context.Background(), InputEvent{Kind: "keydown", Scan: 5}); err == nil {
		t.Fatal("want error")
	}
	d.got = nil
	s.ReleaseAll(context.Background())
	if len(d.got) != 0 {
		t.Fatalf("untracked key released: %+v", d.got)
	}
}

func TestInputSession_ReleaseAllWithCancelledContext(t *testing.T) {
	d := &recDesktop{}
	s := NewInputSession(d)
	ctx, cancel := context.WithCancel(context.Background())
	s.Apply(ctx, InputEvent{Kind: "keydown", Scan: 0x2A})
	s.Apply(ctx, InputEvent{Kind: "mousedown", Button: "left", X: 1, Y: 2})
	cancel()
	d.got = nil
	if err := s.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	if len(d.got) != 2 {
		t.Fatalf("got %+v, want keyup and mouseup", d.got)
	}
}
