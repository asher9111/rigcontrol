package cli

import (
	"errors"

	"github.com/spf13/cobra"
)

// Process exit codes.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitUnreachable = 3
	ExitPartial     = 4
)

// CodedError carries a specific exit code. Subcommands return it (or wrap it)
// to select a code; any other error maps to ExitError (1).
type CodedError struct {
	Code int
	Err  error
}

func (e *CodedError) Error() string { return e.Err.Error() }
func (e *CodedError) Unwrap() error { return e.Err }

// WithCode wraps err with an exit code.
func WithCode(code int, err error) error { return &CodedError{Code: code, Err: err} }

// UsageError wraps err as a usage error (exit 2).
func UsageError(err error) error { return WithCode(ExitUsage, err) }

// UsageArgs wraps a cobra positional-argument validator so its failures are
// usage errors (exit 2).
func UsageArgs(v cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := v(cmd, args); err != nil {
			return UsageError(err)
		}
		return nil
	}
}

// exitCodeFor maps an error to a process exit code.
func exitCodeFor(err error) int {
	if err == nil {
		return ExitOK
	}
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ExitError
}
