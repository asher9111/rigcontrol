// Package cli implements the rc command line.
package cli

import (
	"encoding/json"
	"errors"
	"io"
	"runtime"

	"github.com/spf13/cobra"
)

// Options holds the persistent flags shared by all subcommands.
type Options struct {
	JSON    bool
	DataDir string
	Pipe    string
}

// commandBuilders is the registration list; later files add to it from init().
var commandBuilders []func(*Options) *cobra.Command

// Register adds a subcommand constructor to the root command.
func Register(b func(*Options) *cobra.Command) {
	commandBuilders = append(commandBuilders, b)
}

// NewRoot builds the root command with all registered subcommands.
func NewRoot(stdout, stderr io.Writer) *cobra.Command {
	opts := &Options{}
	root := &cobra.Command{
		Use:           "rc",
		Short:         "RigControl: remote control for PCs on your LAN",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          UsageArgs(cobra.NoArgs),
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return UsageError(err) })
	root.SetOut(stdout)
	root.SetErr(stderr)
	pf := root.PersistentFlags()
	pf.BoolVar(&opts.JSON, "json", false, "output JSON")
	pf.StringVar(&opts.DataDir, "data-dir", "", "data directory (default from RC_DATA_DIR)")
	pf.StringVar(&opts.Pipe, "pipe", "", "node control pipe name")
	for _, b := range commandBuilders {
		root.AddCommand(b(opts))
	}
	return root
}

// Execute runs rc with args and returns the process exit code. A failure is
// reported on stderr as "error: <message>", or with --json as
// {"error":{"code":"...","message":"..."}}.
func Execute(args []string, stdout, stderr io.Writer) int {
	return processExitCode(execute(args, stdout, stderr), runtime.GOOS)
}

func execute(args []string, stdout, stderr io.Writer) int {
	root := NewRoot(stdout, stderr)
	root.SetArgs(reorderNegatives(root, args))
	if err := root.Execute(); err != nil {
		code := exitCodeFor(err)
		if errors.Is(err, errSilent) {
			return code
		}
		if wantsJSON(root, args) {
			_ = json.NewEncoder(stderr).Encode(errorDoc(err, code))
		} else {
			io.WriteString(stderr, "error: "+err.Error()+"\n")
		}
		return code
	}
	return ExitOK
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func errorDoc(err error, exit int) map[string]errorBody {
	code := ""
	var ae *apiError
	if errors.As(err, &ae) {
		code = ae.Code
	}
	if code == "" {
		switch exit {
		case ExitUsage:
			code = "usage"
		case ExitUnreachable:
			code = "unreachable"
		case ExitPartial:
			code = "partial"
		default:
			code = "error"
		}
	}
	return map[string]errorBody{"error": {Code: code, Message: err.Error()}}
}

// wantsJSON reports whether errors should be JSON: the parsed --json flag, or
// (when parsing itself failed) a --json argument.
func wantsJSON(root *cobra.Command, args []string) bool {
	if v, _ := root.PersistentFlags().GetBool("json"); v {
		return true
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" || a == "--json=true" {
			return true
		}
	}
	return false
}
