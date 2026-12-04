package peerapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"rigcontrol/internal/lowio"
)

const (
	copyBufSize = 256 << 10
	rateBurst   = 256 << 10

	hdrSize    = "X-RC-Size"
	hdrMtime   = "X-RC-Mtime"
	trailerSHA = "X-RC-SHA256"
	trailerChg = "X-RC-Changed"
)

// afterOpenHook, when non-nil, runs right after a file is opened and stat'ed.
// Tests use it to modify the file mid-transfer.
var afterOpenHook func(path string)

func (s *Server) registerFile() {
	s.Mux.Handle("GET /v1/fs/file", s.Member(s.handleFSFile))
	s.Mux.Handle("GET /v1/fs/hash", s.Member(s.handleFSHash))
}

// openForRead opens path for reading and writes the error response on failure.
func openForRead(w http.ResponseWriter, path string) (*os.File, os.FileInfo, bool) {
	f, err := openShared(path)
	if err != nil {
		if isSharingViolation(err) {
			WriteError(w, http.StatusLocked, CodeLocked, "file is locked by another process: "+path)
		} else {
			writeFSError(w, err)
		}
		return nil, nil, false
	}
	fi, err := f.Stat()
	if err == nil && fi.IsDir() {
		f.Close()
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "is a directory: "+path)
		return nil, nil, false
	}
	if err != nil {
		f.Close()
		writeFSError(w, err)
		return nil, nil, false
	}
	if afterOpenHook != nil {
		afterOpenHook(path)
	}
	return f, fi, true
}

// sameFile reports whether path still has the size and mtime of before.
func sameFile(path string, before os.FileInfo) bool {
	after, err := os.Stat(path)
	return err == nil && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime())
}

func (s *Server) handleFSFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := q.Get("path")
	if !requireAbs(w, path) {
		return
	}
	offset, ok := parseNonNeg(w, q, "offset")
	if !ok {
		return
	}
	limit, ok := parseNonNeg(w, q, "limit")
	if !ok {
		return
	}
	f, fi, ok := openForRead(w, path)
	if !ok {
		return
	}
	defer f.Close()
	size := fi.Size()
	if offset > size {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "offset beyond end of file")
		return
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			writeFSError(w, err)
			return
		}
	}

	if s.Transfer.LowIOPriority {
		defer lowio.Begin()()
	}

	h := w.Header()
	h.Set("Trailer", trailerSHA+", "+trailerChg)
	h.Set("Content-Type", "application/octet-stream")
	h.Set(hdrSize, strconv.FormatInt(size, 10))
	h.Set(hdrMtime, fi.ModTime().UTC().Format(time.RFC3339Nano))
	w.WriteHeader(http.StatusOK)

	var lim *rate.Limiter
	if bps := effectiveLimit(limit, s.Transfer.SendLimitBps); bps > 0 {
		lim = rate.NewLimiter(rate.Limit(bps), rateBurst)
	}
	hasher := sha256.New()
	expect := size - offset
	n, err := copyStream(r.Context(), w, io.LimitReader(f, expect), lim, offset == 0, hasher)
	if err != nil {
		// Headers are already sent; reset the stream so the client sees a read
		// error instead of a clean (but short) body.
		panic(http.ErrAbortHandler)
	}
	changed := n != expect || !sameFile(path, fi)
	if offset == 0 && !changed {
		h.Set(trailerSHA, hex.EncodeToString(hasher.Sum(nil)))
	}
	if changed {
		h.Set(trailerChg, "1")
	} else {
		h.Set(trailerChg, "0")
	}
}

// copyStream copies src to w in chunks, pacing with lim (if non-nil) and
// feeding hasher when hash is true. It returns the bytes written.
func copyStream(ctx context.Context, w io.Writer, src io.Reader, lim *rate.Limiter, hash bool, hasher io.Writer) (int64, error) {
	buf := make([]byte, copyBufSize)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if lim != nil {
				if err := lim.WaitN(ctx, n); err != nil {
					return total, err
				}
			}
			if hash {
				hasher.Write(buf[:n])
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func effectiveLimit(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	}
	return min(a, b)
}

func parseNonNeg(w http.ResponseWriter, q url.Values, name string) (int64, bool) {
	v := q.Get(name)
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "invalid "+name+": "+v)
		return 0, false
	}
	return n, true
}

// HashInfo is the /v1/fs/hash response.
type HashInfo struct {
	SHA256 string    `json:"sha256"`
	Size   int64     `json:"size"`
	Mtime  time.Time `json:"mtime"`
}

func (s *Server) handleFSHash(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !requireAbs(w, path) {
		return
	}
	f, fi, ok := openForRead(w, path)
	if !ok {
		return
	}
	defer f.Close()
	if s.Transfer.LowIOPriority {
		defer lowio.Begin()()
	}
	hasher := sha256.New()
	buf := make([]byte, copyBufSize)
	n, err := io.CopyBuffer(hasher, io.LimitReader(f, fi.Size()), buf)
	if err != nil {
		writeFSError(w, err)
		return
	}
	if n != fi.Size() || !sameFile(path, fi) {
		WriteError(w, http.StatusConflict, CodeChanged, "file changed while hashing: "+path)
		return
	}
	WriteJSON(w, http.StatusOK, HashInfo{SHA256: hex.EncodeToString(hasher.Sum(nil)), Size: fi.Size(), Mtime: fi.ModTime()})
}

// FileStream is an open download from a peer. Read Body to EOF, then call
// Trailer.
type FileStream struct {
	Body  io.ReadCloser
	Size  int64     // full size of the remote file (not the bytes remaining)
	Mtime time.Time // remote modification time when the stream opened
	// Trailer returns the whole-file SHA-256 (hex; empty when the stream did
	// not start at offset 0 or the file changed) and whether the file changed
	// while it was being read. HTTP trailers arrive only after the body ends,
	// so before Body has returned io.EOF it returns "", false. A missing
	// X-RC-Changed trailer is reported as changed=true, never as unchanged.
	// Body returns io.ErrUnexpectedEOF if it ends short of the bytes promised.
	Trailer func() (sha string, changed bool)
}

type eofReader struct {
	rc   io.ReadCloser
	want int64 // bytes the body must deliver
	got  int64
	eof  bool
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.rc.Read(p)
	e.got += int64(n)
	if err == io.EOF {
		if e.got != e.want {
			return n, io.ErrUnexpectedEOF
		}
		e.eof = true
	}
	return n, err
}

func (e *eofReader) Close() error { return e.rc.Close() }

// OpenFile starts downloading path from offset. limitBps (0 = none) asks the
// peer to pace the stream; the peer also applies its own limit.
func (c *Client) OpenFile(ctx context.Context, path string, offset, limitBps int64) (*FileStream, error) {
	q := url.Values{"path": {path}}
	if offset > 0 {
		q.Set("offset", strconv.FormatInt(offset, 10))
	}
	if limitBps > 0 {
		q.Set("limit", strconv.FormatInt(limitBps, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/v1/fs/file?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, decodeError(resp)
	}
	size, err := strconv.ParseInt(resp.Header.Get(hdrSize), 10, 64)
	if err != nil {
		resp.Body.Close()
		return nil, errors.New("peer sent no valid " + hdrSize + " header")
	}
	mt, err := time.Parse(time.RFC3339Nano, resp.Header.Get(hdrMtime))
	if err != nil {
		resp.Body.Close()
		return nil, errors.New("peer sent no valid " + hdrMtime + " header")
	}
	if offset > size {
		resp.Body.Close()
		return nil, errors.New("peer sent a size smaller than the requested offset")
	}
	body := &eofReader{rc: resp.Body, want: size - offset}
	return &FileStream{
		Body:  body,
		Size:  size,
		Mtime: mt,
		Trailer: func() (string, bool) {
			if !body.eof {
				return "", false
			}
			return resp.Trailer.Get(trailerSHA), resp.Trailer.Get(trailerChg) != "0"
		},
	}, nil
}

// Hash asks the peer for the SHA-256, size and mtime of path.
func (c *Client) Hash(ctx context.Context, path string) (sha string, size int64, mtime time.Time, err error) {
	var h HashInfo
	err = c.Do(ctx, http.MethodGet, "/v1/fs/hash?"+url.Values{"path": {path}}.Encode(), nil, &h)
	return h.SHA256, h.Size, h.Mtime, err
}
