package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vinhthang/t3-rex/internal/bridge"
)

const version = "0.1.1"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWithRunner(args, stdout, stderr, bridge.ExecRunner{})
}

func runWithRunner(args []string, stdout, stderr io.Writer, runner bridge.Runner) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "version", "--version", "-v":
		writef(stdout, "t3-rex %s\n", version)
		return 0
	case "--self-test", "self-test":
		if err := bridge.RunSelfTest(); err != nil {
			writef(stderr, "t3-rex self-test failed: %v\n", err)
			return 1
		}
		writeln(stdout, "t3-rex self-test: PASS (open -> idempotent focus -> alternate-screen & busy-foreground guards -> LIFO settle)")
		return 0
	case "open":
		return runOpen(args[1:], stdout, stderr, runner)
	case "settle":
		return runSettle(args[1:], stdout, stderr, runner)
	case "status":
		return runStatus(args[1:], stdout, stderr, runner)
	case "patch-uek":
		return runPatchUEK(args[1:], stdout, stderr)
	default:
		writef(stderr, "t3-rex: unknown subcommand %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func runOpen(args []string, stdout, stderr io.Writer, runner bridge.Runner) int {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cwd := fs.String("cwd", "", "Working directory inside the project or linked worktree (default: current directory)")
	layoutRaw := fs.String("layout", os.Getenv("T3_REX_LAYOUT"), "Pane layout for new tabs: single or split (default: T3_REX_LAYOUT or single)")
	server := fs.String("server", os.Getenv("T3_REX_SERVER"), "Optional Rex server label or address (-S)")
	noClientFocus := fs.Bool("no-client-focus", false, "Skip switching connected Rex GUI clients to the opened tab")
	noAutostart := fs.Bool("no-autostart", false, "Pass --autostart=false to rex instead of starting a stopped local server")
	dryRun := fs.Bool("dry-run", false, "Resolve worktree and inspect Rex state without mutating sessions or windows")
	asJSON := fs.Bool("json", false, "Emit structured JSON output")
	timeout := fs.Duration("timeout", 15*time.Second, "Maximum total execution duration")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		writef(stderr, "t3-rex open: unexpected positional argument %q (use --cwd DIR)\n", fs.Arg(0))
		return 2
	}

	layout, err := bridge.ParseLayout(*layoutRaw)
	if err != nil {
		writef(stderr, "t3-rex open: %v\n", err)
		return 2
	}

	ctx, cancel := commandContext(*timeout)
	defer cancel()

	wt, err := bridge.ResolveWorktree(ctx, runner, *cwd)
	if err != nil {
		writef(stderr, "t3-rex open: %v\n", err)
		return 1
	}

	client := &bridge.RexClient{
		Runner:    runner,
		Server:    strings.TrimSpace(*server),
		Autostart: !*noAutostart && !*dryRun,
	}

	res, err := bridge.Open(ctx, client, wt, bridge.OpenOptions{
		Layout:        layout,
		NoClientFocus: *noClientFocus,
		DryRun:        *dryRun,
	})
	if err != nil {
		writef(stderr, "t3-rex open: %v\n", err)
		return 1
	}

	if *asJSON {
		return writeJSON(stdout, stderr, res)
	}
	writef(stdout, "[t3-rex] %s: session=%s (%s) window=%s (%s)\n",
		res.Action, displaySessionLabel(res.SessionLabel, res.Worktree.ProjectName), res.SessionID, res.Worktree.WindowLabel, res.WindowID)
	for _, w := range res.Warnings {
		writef(stderr, "[t3-rex] warning: %s\n", w)
	}
	return 0
}

func runSettle(args []string, stdout, stderr io.Writer, runner bridge.Runner) int {
	fs := flag.NewFlagSet("settle", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cwd := fs.String("cwd", "", "Working directory inside the settled linked worktree (default: current directory)")
	server := fs.String("server", os.Getenv("T3_REX_SERVER"), "Optional Rex server label or address (-S)")
	force := fs.Bool("force", false, "Close even on main checkout, alternate-screen TUI, or active foreground process")
	allowForeground := fs.String("allow-foreground", os.Getenv("T3_REX_ALLOW_FOREGROUND"), "Comma-separated foreground process names safe to close on settle (default: T3_REX_ALLOW_FOREGROUND)")
	keepEmpty := fs.Bool("keep-empty-session", false, "Leave the project Rex session alive even when its last window closes")
	dryRun := fs.Bool("dry-run", false, "Evaluate guards and target tab without closing anything")
	asJSON := fs.Bool("json", false, "Emit structured JSON output")
	timeout := fs.Duration("timeout", 15*time.Second, "Maximum total execution duration")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		writef(stderr, "t3-rex settle: unexpected positional argument %q (use --cwd DIR)\n", fs.Arg(0))
		return 2
	}

	ctx, cancel := commandContext(*timeout)
	defer cancel()

	wt, err := bridge.ResolveWorktree(ctx, runner, *cwd)
	if err != nil {
		writef(stderr, "t3-rex settle: %v\n", err)
		return 1
	}

	client := &bridge.RexClient{
		Runner:    runner,
		Server:    strings.TrimSpace(*server),
		Autostart: false, // Never start a stopped rex server purely to tear down a thread.
	}

	res, err := bridge.Settle(ctx, client, wt, bridge.SettleOptions{
		Force:            *force,
		KeepEmptySession: *keepEmpty,
		DryRun:           *dryRun,
		AllowForeground:  bridge.ParseProcessAllowlist(*allowForeground),
	})
	if err != nil {
		writef(stderr, "t3-rex settle: %v\n", err)
		return 1
	}

	if *asJSON {
		return writeJSON(stdout, stderr, res)
	}
	sessionLabel := displaySessionLabel(res.SessionLabel, res.Worktree.ProjectName)
	switch res.Action {
	case "skipped_alternate_screen":
		writef(stdout, "[t3-rex] skipped settle: protected alternate-screen TUI active in block %s (pass --force to override)\n", res.ProtectedBlockID)
	case "skipped_busy_foreground":
		writef(stdout, "[t3-rex] skipped settle: foreground process %q active in block %s (pass --force or --allow-foreground to override)\n", res.ProtectedForeground, res.ProtectedBlockID)
	case "skipped_main_checkout":
		writef(stdout, "[t3-rex] skipped settle: %s is the main repository checkout (pass --force to override)\n", res.Worktree.Root)
	case "not_found":
		writef(stdout, "[t3-rex] no open Rex tab found for %s/%s\n", sessionLabel, res.Worktree.WindowLabel)
	default:
		writef(stdout, "[t3-rex] %s: session=%s (%s) window=%s (%s)\n",
			res.Action, sessionLabel, res.SessionID, res.Worktree.WindowLabel, res.WindowID)
	}
	return 0
}

func runStatus(args []string, stdout, stderr io.Writer, runner bridge.Runner) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cwd := fs.String("cwd", "", "Working directory inside the repository or worktree (default: current directory)")
	server := fs.String("server", os.Getenv("T3_REX_SERVER"), "Optional Rex server label or address (-S)")
	asJSON := fs.Bool("json", false, "Emit structured JSON output")
	timeout := fs.Duration("timeout", 15*time.Second, "Maximum total execution duration")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		writef(stderr, "t3-rex status: unexpected positional argument %q (use --cwd DIR)\n", fs.Arg(0))
		return 2
	}

	ctx, cancel := commandContext(*timeout)
	defer cancel()

	wt, err := bridge.ResolveWorktree(ctx, runner, *cwd)
	if err != nil {
		writef(stderr, "t3-rex status: %v\n", err)
		return 1
	}

	client := &bridge.RexClient{
		Runner:    runner,
		Server:    strings.TrimSpace(*server),
		Autostart: false,
	}

	res, err := bridge.Status(ctx, client, wt)
	if err != nil {
		writef(stderr, "t3-rex status: %v\n", err)
		return 1
	}

	if *asJSON {
		return writeJSON(stdout, stderr, res)
	}
	writef(stdout, "project=%s worktree=%s linked=%t tab=%s server_running=%t session=%s window=%s\n",
		displaySessionLabel(res.SessionLabel, res.Worktree.ProjectName), res.Worktree.Root, res.Worktree.IsLinkedWorktree,
		res.Worktree.WindowLabel, res.ServerRunning, res.SessionID, res.WindowID)
	return 0
}

func runPatchUEK(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("patch-uek", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "Emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	target := fs.Arg(0)
	if fs.NArg() > 0 {
		// flag stops at the first operand; the documented form puts --json after it.
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
	}
	if target == "" || fs.NArg() != 0 {
		writeln(stderr, "t3-rex patch-uek: expected exactly one ELF binary path")
		return 2
	}
	trimmed, err := bridge.PatchELFForUEK(target)
	if err != nil {
		writef(stderr, "t3-rex patch-uek: %v\n", err)
		return 1
	}
	if *asJSON {
		return writeJSON(stdout, stderr, map[string]any{
			"path":    target,
			"trimmed": trimmed,
		})
	}
	if len(trimmed) == 0 {
		writef(stdout, "[t3-rex] patch-uek: %s already UEK-compatible (no oversized PT_NOTE)\n", target)
		return 0
	}
	for _, n := range trimmed {
		writef(stdout, "[t3-rex] patch-uek: trimmed PT_NOTE[%d] p_filesz %d -> %d bytes in %s\n",
			n.Index, n.OldFileSize, n.TrimmedFileSize, target)
	}
	return 0
}

func commandContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(sigCtx, timeout)
	return ctx, func() {
		cancel()
		stop()
	}
}

func writeJSON(stdout, stderr io.Writer, value any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		writef(stderr, "t3-rex: encode JSON: %v\n", err)
		return 1
	}
	return 0
}

func displaySessionLabel(sessionLabel, fallbackProject string) string {
	if strings.TrimSpace(sessionLabel) != "" {
		return sessionLabel
	}
	return fallbackProject
}

func writef(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return
	}
}

func writeln(w io.Writer, msg string) {
	if _, err := fmt.Fprintln(w, msg); err != nil {
		return
	}
}

func printUsage(w io.Writer) {
	writef(w, `t3-rex %s — Stateless T3 Code worktree <-> Rex Server 1.0.1 lifecycle bridge

Usage:
  t3-rex open   [--cwd DIR] [--layout single|split] [--server HOST] [--no-client-focus] [--dry-run] [--json]
  t3-rex settle [--cwd DIR] [--force] [--allow-foreground NAMES] [--keep-empty-session] [--server HOST] [--dry-run] [--json]
  t3-rex status [--cwd DIR] [--server HOST] [--json]
  t3-rex patch-uek <elf-path> [--json]
  t3-rex --self-test
  t3-rex version
`, version)
}
