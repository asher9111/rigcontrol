package peerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
)

// Error codes used in the JSON error body.
const (
	CodeBadRequest  = "bad_request"
	CodeNotFound    = "not_found"
	CodeExists      = "exists"
	CodeLocked      = "locked"
	CodeChanged     = "changed"
	CodeNotMember   = "not_member"
	CodeRevoked     = "revoked"
	CodeForbidden   = "forbidden"
	CodeInternal    = "internal"
	CodeUnavailable = "unavailable"
	// CodeNameTaken: pairing refused because another key is registered
	// under the joiner's name (e.g. the PC was reinstalled).
	CodeNameTaken = "name_taken"
	// Join requests (POST /v1/pair/request).
	CodeAlreadyMember   = "already_member"    // the joiner is already in the host's group
	CodeNotCAHolder     = "not_ca_holder"     // only a CA holder can allow a join
	CodeRateLimited     = "rate_limited"      // too many requests from one address
	CodeTooManyRequests = "too_many_requests" // too many joiners waiting
	CodeWrongCode       = "wrong_code"        // Allow named another code than the request's
	CodeShuttingDown    = "shutting_down"     // the node is stopping
	CodeJoinPaused      = "join_paused"       // join requests paused (possible relay)
	CodeNowCAHolder     = "now_ca_holder"     // the joiner became a group's main PC while it waited
)

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	// CAHolder names a PC that can let PCs in (with CodeNotCAHolder).
	CAHolder string `json:"ca_holder,omitempty"`
}

// WriteError writes {"error":{"code":..,"message":..}} with the given status.
func WriteError(w http.ResponseWriter, status int, code, msg string) {
	var b errorBody
	b.Error.Code, b.Error.Message = code, msg
	WriteJSON(w, status, b)
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Error is an error response from a peer.
type Error struct {
	Status        int
	Code, Message string
	// CAHolder names a PC that can let PCs in, when the peer knows one
	// (with CodeNotCAHolder).
	CAHolder string
}

func (e *Error) Error() string {
	return fmt.Sprintf("peer error %d %s: %s", e.Status, e.Code, e.Message)
}

// IsUnreachable reports whether err means the peer could not be contacted
// (dial failure, refused connection or timeout) as opposed to answering with
// an error.
func IsUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var pe *Error
	if errors.As(err, &pe) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return op.Op == "dial" || op.Timeout()
	}
	return false
}
