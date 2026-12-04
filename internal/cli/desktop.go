package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/peerapi"
)

func init() {
	Register(newScreenshotCmd)
	Register(newClickCmd)
	Register(newMoveCmd)
	Register(newScrollCmd)
	Register(newTypeCmd)
	Register(newKeyCmd)
}

const negativeHint = "A negative number needs -- before it, e.g. rc scroll rig 100 100 -- -3"

// desktopErr maps a desktop call error to a CLI error.
func desktopErr(err error, machine string) error {
	if errors.Is(err, desktop.ErrNoDesktop) {
		return fail(ExitError, peerapi.CodeNoDesktop, machine+" has no interactive desktop (nobody is logged in, or the screen is locked)")
	}
	return mapErr(err, machine)
}

func intArg(what, s string) (int, error) {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, usageFail(fmt.Sprintf("invalid %s %q (expected a whole number)", what, s))
	}
	return v, nil
}

func newScreenshotCmd(opts *Options) *cobra.Command {
	var monitor int
	var outFile string
	cmd := &cobra.Command{
		Use:   "screenshot <machine>",
		Short: "Save a PNG screenshot of a machine's desktop",
		Long: `Save a screenshot of the machine's whole desktop (or one monitor) as a PNG.
The default file is <machine>-<yyyymmdd-hhmmss>.png in the current folder.
The printed rectangle is in desktop pixels: use it to turn picture positions
into rc click coordinates.`,
		Args: UsageArgs(cobra.ExactArgs(1)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			if monitor < -1 {
				return usageFail("invalid --monitor (use a monitor index from rc info)")
			}
			png, rect, err := n.client(machine).Screenshot(cmd.Context(), monitor)
			if err != nil {
				return desktopErr(err, machine)
			}
			path := outFile
			if path == "" {
				path = machine + "-" + time.Now().Format("20060102-150405") + ".png"
			}
			if err := os.WriteFile(path, png, 0o644); err != nil {
				return fail(ExitError, "write_failed", err.Error())
			}
			shown := path
			if abs, err := filepath.Abs(path); err == nil && outFile == "" {
				shown = abs
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return printJSON(out, map[string]any{"path": shown, "rect": rect})
			}
			fmt.Fprintf(out, "%s  (%dx%d at %d,%d)\n", shown, rect.W, rect.H, rect.X, rect.Y)
			return nil
		}),
	}
	cmd.Flags().IntVar(&monitor, "monitor", -1, "monitor index (default: all monitors)")
	cmd.Flags().StringVarP(&outFile, "output", "o", "", "file to write (default <machine>-<time>.png)")
	return cmd
}

// sendInput sends one event and reports it.
func sendInput(cmd *cobra.Command, opts *Options, n *node, machine string, ev desktop.InputEvent, human string, extra map[string]any) error {
	if err := n.client(machine).Input(cmd.Context(), ev); err != nil {
		return desktopErr(err, machine)
	}
	out := cmd.OutOrStdout()
	if opts.JSON {
		res := map[string]any{"ok": true}
		for k, v := range extra {
			res[k] = v
		}
		return printJSON(out, res)
	}
	fmt.Fprintln(out, human)
	return nil
}

func newClickCmd(opts *Options) *cobra.Command {
	var right, middle, double bool
	cmd := &cobra.Command{
		Use:     "click <machine> X Y",
		Short:   "Click at desktop coordinates",
		Example: "  rc click rig 640 360\n  rc click rig 640 360 --right\n  rc click rig -- -200 100   (a monitor left of the primary)",
		Args:    UsageArgs(cobra.ExactArgs(3)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			x, y, err := coordArgs(args[1], args[2])
			if err != nil {
				return err
			}
			if right && middle {
				return usageFail("--right and --middle cannot be combined")
			}
			button := "left"
			if right {
				button = "right"
			} else if middle {
				button = "middle"
			}
			what := "clicked"
			if double {
				what = "double-clicked"
			}
			return sendInput(cmd, opts, n, machine,
				desktop.InputEvent{Kind: "click", X: x, Y: y, Button: button, Double: double},
				fmt.Sprintf("%s (%s) at %d,%d", what, button, x, y), nil)
		}),
	}
	cmd.Flags().BoolVar(&right, "right", false, "right button")
	cmd.Flags().BoolVar(&middle, "middle", false, "middle button")
	cmd.Flags().BoolVar(&double, "double", false, "double click")
	return cmd
}

func coordArgs(xs, ys string) (x, y int, err error) {
	if x, err = intArg("X", xs); err != nil {
		return
	}
	y, err = intArg("Y", ys)
	return
}

func newMoveCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "move <machine> X Y",
		Short: "Move the mouse pointer to desktop coordinates",
		Args:  UsageArgs(cobra.ExactArgs(3)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			x, y, err := coordArgs(args[1], args[2])
			if err != nil {
				return err
			}
			return sendInput(cmd, opts, n, machine, desktop.InputEvent{Kind: "move", X: x, Y: y},
				fmt.Sprintf("moved to %d,%d", x, y), nil)
		}),
	}
}

func newScrollCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "scroll <machine> X Y <notches>",
		Short: "Scroll the mouse wheel at desktop coordinates (negative = down)",
		Long:  "Scroll the mouse wheel at desktop coordinates. Positive notches scroll up, negative down.\n" + negativeHint,
		Args:  UsageArgs(cobra.ExactArgs(4)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			x, y, err := coordArgs(args[1], args[2])
			if err != nil {
				return err
			}
			d, err := intArg("notches", args[3])
			if err != nil {
				return err
			}
			return sendInput(cmd, opts, n, machine, desktop.InputEvent{Kind: "scroll", X: x, Y: y, Delta: d},
				fmt.Sprintf("scrolled %d at %d,%d", d, x, y), nil)
		}),
	}
}

func newTypeCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "type <machine> <text>",
		Short: "Type text into the focused window",
		Long:  "Type text into the focused window. The text is never echoed back or logged by rc.",
		Args:  UsageArgs(cobra.ExactArgs(2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			text := args[1]
			if text == "" {
				return usageFail("nothing to type")
			}
			chars := utf8.RuneCountInString(text)
			return sendInput(cmd, opts, n, machine, desktop.InputEvent{Kind: "type", Text: text},
				fmt.Sprintf("typed %d characters", chars), map[string]any{"chars": chars})
		}),
	}
}

func newKeyCmd(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:     "key <machine> <keys>",
		Short:   "Press a key or chord, e.g. ctrl+s, alt+f4, enter",
		Example: "  rc key rig ctrl+shift+esc",
		Args:    UsageArgs(cobra.ExactArgs(2)),
		RunE: withNode(opts, func(cmd *cobra.Command, n *node, args []string) error {
			machine, err := machineArg(args[0])
			if err != nil {
				return err
			}
			if _, err := desktop.ParseKeys(args[1]); err != nil {
				return usageFail(err.Error())
			}
			return sendInput(cmd, opts, n, machine, desktop.InputEvent{Kind: "key", Keys: args[1]},
				"pressed "+args[1], map[string]any{"keys": args[1]})
		}),
	}
}
