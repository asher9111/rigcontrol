package peerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"rigcontrol/internal/trust"
)

// Client talks to one peer over HTTP/2 mutual TLS.
type Client struct {
	Base string // e.g. https://192.168.1.20:47800
	HTTP *http.Client
}

// NewClient returns a client for the peer at addr (host:port).
func NewClient(st *trust.State, addr string) *Client {
	return &Client{
		Base: "https://" + addr,
		HTTP: &http.Client{Transport: &http.Transport{
			TLSClientConfig:     ClientTLSConfig(st),
			ForceAttemptHTTP2:   true,
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			// Detect a dead link in ~25 s instead of waiting for TCP
			// keepalive. There is deliberately no http.Client.Timeout: long
			// /wait polls and /output?follow streams must not be cut off.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second},
		}},
	}
}

// Close releases idle connections; call it when the client is discarded.
func (c *Client) Close() { c.HTTP.CloseIdleConnections() }

// Do sends method path with in (if non-nil) as a JSON body and decodes a
// successful response into out (if non-nil). Non-2xx responses become *Error.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func decodeError(resp *http.Response) error {
	var b errorBody
	e := &Error{Status: resp.StatusCode}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&b); err != nil || b.Error.Code == "" {
		e.Code, e.Message = CodeInternal, fmt.Sprintf("unexpected response %s", resp.Status)
		return e
	}
	e.Code, e.Message, e.CAHolder = b.Error.Code, b.Error.Message, b.CAHolder
	return e
}

// Info fetches the peer's node info.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var info Info
	err := c.Do(ctx, http.MethodGet, "/v1/info", nil, &info)
	return info, err
}
