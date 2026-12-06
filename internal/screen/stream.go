package screen

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"rigcontrol/internal/winutil"
)

const (
	diffTile = 64
	// regionMax is the largest encoded region: dirty tiles are grouped into
	// one image per regionMax×regionMax block, so a full frame is a few dozen
	// JPEGs instead of hundreds (each JPEG costs ~600 B of headers and one
	// decode in the page).
	regionMax     = 256
	keepaliveIdle = 2 * time.Second
	// maxNoDesktop is how many consecutive ticks without an input desktop
	// (a desktop switch in progress) are tolerated before giving up.
	maxNoDesktop = 10
)

// Capturer produces screen images of one monitor.
type Capturer interface {
	// Rect is the captured area in virtual-desktop coordinates.
	Rect() image.Rectangle
	// Next returns the newest image and the monitor-relative tiles that
	// changed since the previous call. img == nil means nothing changed
	// before timeout. The caller owns a returned image: the capturer never
	// modifies it afterwards (Stream may still be encoding it later).
	Next(timeout time.Duration) (img *image.RGBA, dirty []image.Rectangle, err error)
	// Close releases the capturer. Stream never calls it; the owner does.
	Close() error
}

// Options configures a stream.
type Options struct {
	Monitor int
	FPS     int
	Quality Quality
}

// Validate checks the option values.
func (o Options) Validate() error {
	switch o.FPS {
	case 5, 10, 20, 30:
	default:
		return fmt.Errorf("fps must be 5, 10, 20 or 30, got %d", o.FPS)
	}
	if o.Monitor < 0 {
		return fmt.Errorf("monitor must be >= 0, got %d", o.Monitor)
	}
	if _, err := ParseQuality(string(o.Quality)); err != nil {
		return err
	}
	return nil
}

// config holds the injectable parts of the loop (tests replace the ticker).
type config struct {
	newTicker func(d time.Duration) (<-chan time.Time, func())
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Stream writes the header, then frames for everything the capturer reports,
// until ctx is cancelled (nil) or capturing/writing fails. Capturing never
// waits for the network: while the sender is busy, dirty tiles accumulate
// and only the newest image is kept.
//
// Stream does not Close the capturer. On return the sender goroutine has
// finished, so w is never used afterwards; to guarantee that, Stream waits
// for a write in flight. Cancelling ctx must therefore unblock the
// underlying writer (as it does for net/http responses and pipe
// connections tied to the request context).
func Stream(ctx context.Context, c Capturer, o Options, w *Writer) error {
	return stream(ctx, c, o, w, config{newTicker: realTicker})
}

// pending is the hand-off slot between the capture loop and the sender.
type pending struct {
	mu        sync.Mutex
	img       *image.RGBA
	dirty     []image.Rectangle
	keepalive bool
}

func stream(ctx context.Context, c Capturer, o Options, w *Writer, cfg config) error {
	if err := o.Validate(); err != nil {
		return err
	}
	q := o.Quality
	if q == "" {
		q = QualityBalanced
	}
	if err := w.Header(Header{Rect: c.Rect(), Monitor: o.Monitor}); err != nil {
		return err
	}

	var slot pending
	notify := make(chan struct{}, 1) // capacity 1: "slot has something"
	stop := make(chan struct{})
	senderErr := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var seq uint32
		for {
			select {
			case <-stop:
				return
			case <-notify:
			}
			slot.mu.Lock()
			img, dirty, ka := slot.img, slot.dirty, slot.keepalive
			slot.img, slot.dirty, slot.keepalive = nil, nil, false
			slot.mu.Unlock()
			var err error
			if img != nil {
				seq++
				err = sendFrame(w, seq, img, dirty, q)
			} else if ka {
				err = w.Keepalive()
			}
			if err != nil {
				senderErr <- err
				return
			}
		}
	}()
	finish := func() { close(stop); wg.Wait() }

	interval := time.Second / time.Duration(o.FPS)
	ticks, stopTicker := cfg.newTicker(interval)
	defer stopTicker()
	var lastSend time.Time
	noDesktop := 0
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			finish()
			return nil
		case err := <-senderErr:
			finish()
			if ctx.Err() != nil {
				return nil
			}
			return err
		case now = <-ticks:
		}
		if lastSend.IsZero() {
			lastSend = now
		}
		img, dirty, err := c.Next(interval)
		if err != nil && errors.Is(err, winutil.ErrNoDesktop) && noDesktop < maxNoDesktop {
			noDesktop++
			img, dirty, err = nil, nil, nil
		} else if err != nil {
			finish()
			if ctx.Err() != nil {
				return nil
			}
			_ = w.Error("capture_failed", err.Error())
			return err
		} else {
			noDesktop = 0
		}
		queued := false
		if img != nil && len(dirty) > 0 {
			slot.mu.Lock()
			slot.img = img
			slot.dirty = Merge(slot.dirty, dirty)
			slot.mu.Unlock()
			queued = true
		} else if now.Sub(lastSend) >= keepaliveIdle {
			slot.mu.Lock()
			slot.keepalive = true
			slot.mu.Unlock()
			queued = true
		}
		if queued {
			lastSend = now
			select {
			case notify <- struct{}{}:
			default:
			}
		}
	}
}

func sendFrame(w *Writer, seq uint32, img *image.RGBA, dirty []image.Rectangle, q Quality) error {
	f := Frame{Seq: seq}
	for _, r := range Regions(dirty, img.Bounds(), regionMax) {
		t, err := EncodeTile(img, r, q)
		if err != nil {
			return err
		}
		f.Tiles = append(f.Tiles, t)
	}
	return w.Frame(f)
}
