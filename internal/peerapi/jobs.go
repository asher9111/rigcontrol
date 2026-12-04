package peerapi

import (
	"context"
	"errors"
	"io"
	"net/http"

	"rigcontrol/internal/jobs"
)

func (s *Server) registerJobs() {
	s.Mux.Handle("POST /v1/jobs", s.Member(s.handleJobSubmit))
	s.Mux.Handle("GET /v1/jobs", s.Member(s.handleJobList))
	s.Mux.Handle("GET /v1/jobs/{id}", s.Member(s.handleJobGet))
	s.Mux.Handle("POST /v1/jobs/{id}/cancel", s.Member(s.handleJobCancel))
	s.Mux.Handle("GET /v1/jobs/{id}/wait", s.Member(s.handleJobWait))
	s.Mux.Handle("GET /v1/jobs/{id}/output", s.Member(s.handleJobOutput))
}

// jobsOrFail returns the manager, or answers 503 when the node has none.
func (s *Server) jobsOrFail(w http.ResponseWriter) *jobs.Manager {
	if s.Jobs == nil {
		WriteError(w, http.StatusServiceUnavailable, CodeUnavailable, "job manager not running")
		return nil
	}
	return s.Jobs
}

func writeJobError(w http.ResponseWriter, err error) {
	if errors.Is(err, jobs.ErrNotFound) {
		WriteError(w, http.StatusNotFound, CodeNotFound, err.Error())
		return
	}
	WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error())
}

func (s *Server) handleJobSubmit(w http.ResponseWriter, r *http.Request) {
	m := s.jobsOrFail(w)
	if m == nil {
		return
	}
	var spec jobs.Spec
	if !decodeBody(w, r, &spec) {
		return
	}
	j, err := m.Submit(spec, PeerFrom(r.Context()).Name)
	if err != nil {
		// Submit validates the spec first; anything else it reports is ours.
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, j)
}

func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request) {
	if m := s.jobsOrFail(w); m != nil {
		WriteJSON(w, http.StatusOK, m.List())
	}
}

func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request) {
	m := s.jobsOrFail(w)
	if m == nil {
		return
	}
	j, err := m.Get(r.PathValue("id"))
	if err != nil {
		writeJobError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, j)
}

func (s *Server) handleJobCancel(w http.ResponseWriter, r *http.Request) {
	m := s.jobsOrFail(w)
	if m == nil {
		return
	}
	id := r.PathValue("id")
	if err := m.Cancel(id); err != nil {
		if errors.Is(err, jobs.ErrNotFound) {
			writeJobError(w, err)
		} else {
			WriteError(w, http.StatusConflict, CodeExists, err.Error())
		}
		return
	}
	j, err := m.Get(id)
	if err != nil {
		writeJobError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, j)
}

// handleJobWait blocks until the job is finished or the client goes away.
func (s *Server) handleJobWait(w http.ResponseWriter, r *http.Request) {
	m := s.jobsOrFail(w)
	if m == nil {
		return
	}
	j, err := m.Wait(r.Context(), r.PathValue("id"))
	if err != nil {
		if r.Context().Err() != nil {
			return // client disconnected; nobody to answer
		}
		writeJobError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, j)
}

func (s *Server) handleJobOutput(w http.ResponseWriter, r *http.Request) {
	m := s.jobsOrFail(w)
	if m == nil {
		return
	}
	follow := r.URL.Query().Get("follow") == "1"
	rc, err := m.OpenOutput(r.PathValue("id"), follow)
	if err != nil {
		writeJobError(w, err)
		return
	}
	defer rc.Close()
	// Closing the reader unblocks a follower stuck waiting for new output.
	stop := context.AfterFunc(r.Context(), func() { rc.Close() })
	defer stop()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	rcFlush := http.NewResponseController(w)
	_ = rcFlush.Flush() // send headers now so followers see the stream open
	buf := make([]byte, 32<<10)
	for {
		n, err := rc.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rcFlush.Flush()
		}
		if err != nil {
			return
		}
	}
}

// SubmitJob submits spec to the peer's job manager.
func (c *Client) SubmitJob(ctx context.Context, spec jobs.Spec) (*jobs.Job, error) {
	var j jobs.Job
	if err := c.Do(ctx, http.MethodPost, "/v1/jobs", spec, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// Jobs lists the peer's jobs, oldest first.
func (c *Client) Jobs(ctx context.Context) ([]*jobs.Job, error) {
	var js []*jobs.Job
	if err := c.Do(ctx, http.MethodGet, "/v1/jobs", nil, &js); err != nil {
		return nil, err
	}
	return js, nil
}

// Job fetches one job.
func (c *Client) Job(ctx context.Context, id string) (*jobs.Job, error) {
	var j jobs.Job
	if err := c.Do(ctx, http.MethodGet, "/v1/jobs/"+id, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// CancelJob asks the peer to cancel a job; the returned snapshot may still be
// running (use WaitJob to see it settle).
func (c *Client) CancelJob(ctx context.Context, id string) (*jobs.Job, error) {
	var j jobs.Job
	if err := c.Do(ctx, http.MethodPost, "/v1/jobs/"+id+"/cancel", nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// WaitJob blocks until the job finishes or ctx ends. Cancelling ctx only
// stops waiting; it never cancels the job.
func (c *Client) WaitJob(ctx context.Context, id string) (*jobs.Job, error) {
	var j jobs.Job
	if err := c.Do(ctx, http.MethodGet, "/v1/jobs/"+id+"/wait", nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// JobOutput streams the job's output records (JSON lines). With follow the
// stream stays open until the job finishes; closing it detaches without
// affecting the job.
func (c *Client) JobOutput(ctx context.Context, id string, follow bool) (io.ReadCloser, error) {
	path := "/v1/jobs/" + id + "/output"
	if follow {
		path += "?follow=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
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
	return resp.Body, nil
}
