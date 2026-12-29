package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vinhthang/t3-rex/internal/bridge"
)

func TestCLI_ExitCodesAndSelfTest(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "no args prints usage",
			args:       nil,
			wantCode:   2,
			wantStderr: "Usage:",
		},
		{
			name:       "help flag",
			args:       []string{"--help"},
			wantCode:   0,
			wantStdout: "t3-rex open",
		},
		{
			name:       "version",
			args:       []string{"version"},
			wantCode:   0,
			wantStdout: "t3-rex " + version,
		},
		{
			name:       "embedded self-test",
			args:       []string{"--self-test"},
			wantCode:   0,
			wantStdout: "PASS",
		},
		{
			name:       "unknown subcommand",
			args:       []string{"bogus"},
			wantCode:   2,
			wantStderr: "unknown subcommand",
		},
		{
			name:       "invalid layout rejected",
			args:       []string{"open", "--layout", "quad"},
			wantCode:   2,
			wantStderr: "invalid layout",
		},
		{
			name:       "open rejects unexpected positional arg",
			args:       []string{"open", "/tmp/worktree"},
			wantCode:   2,
			wantStderr: "unexpected positional argument",
		},
		{
			name:       "settle rejects positional arg before flags",
			args:       []string{"settle", "/tmp/worktree", "--dry-run"},
			wantCode:   2,
			wantStderr: "unexpected positional argument",
		},
		{
			name:       "status rejects unexpected positional arg",
			args:       []string{"status", "/tmp/worktree"},
			wantCode:   2,
			wantStderr: "unexpected positional argument",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			got := run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("exit code = %d, want %d\nstdout: %s\nstderr: %s", got, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

type stubCLIRunner struct {
	sessionOpen bool
	windowOpen  bool
	wtRoot      string
	commonDir   string
	fgName      string
	fgPID       int
}

func (s *stubCLIRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "git" {
		switch {
		case len(args) >= 4 && args[2] == "rev-parse" && args[3] == "--git-dir":
			return []byte(fmt.Sprintf("%s/.git/worktrees/wt1\n%s\n%s\n", s.commonDir, s.commonDir, s.wtRoot)), nil
		case len(args) >= 4 && args[2] == "rev-parse" && args[3] == "--git-common-dir":
			return []byte(s.commonDir + "\n"), nil
		case len(args) >= 3 && args[2] == "symbolic-ref":
			return []byte("feat/cli-json\n"), nil
		case len(args) >= 3 && args[2] == "rev-parse":
			return []byte("a1b2c3d\n"), nil
		}
		return nil, fmt.Errorf("unexpected git args: %v", args)
	}
	if name != "rex" {
		return nil, fmt.Errorf("unexpected bin %q", name)
	}
	rest := args
	for len(rest) > 0 && rest[0] == "--autostart=false" {
		rest = rest[1:]
	}
	switch rest[0] {
	case "ls":
		var list []bridge.SessionSummary
		if s.sessionOpen {
			list = append(list, bridge.SessionSummary{SessionID: "session:cli", Label: "demo"})
		}
		return json.Marshal(map[string]any{"sessions": list})
	case "new":
		s.sessionOpen = true
		s.windowOpen = true
		return json.Marshal(map[string]any{
			"session_id": "session:cli",
			"initial_windows": []map[string]any{
				{"window_id": "window:cli", "block_ids": []string{"block:cli"}},
			},
		})
	case "session":
		var wins []bridge.WindowView
		if s.windowOpen {
			wins = append(wins, bridge.WindowView{
				WindowID:       "window:cli",
				Label:          "feat/cli-json",
				FocusedBlockID: "block:cli",
				Layers: []bridge.LayerView{{
					LayerID: "layer:1",
					Kind:    "tiled",
					Blocks:  []bridge.BlockView{{BlockID: "block:cli", CreatorName: "com.superlogical.terminal"}},
				}},
			})
		}
		return json.Marshal(bridge.SessionView{SessionID: "session:cli", Label: "demo", Windows: wins})
	case "block":
		if len(rest) >= 2 && rest[1] == "ls" {
			if s.windowOpen {
				return []byte("block:cli\n"), nil
			}
			return []byte(""), nil
		}
		if rest[len(rest)-1] == "process" {
			fgName := s.fgName
			if fgName == "" {
				fgName = "zsh"
			}
			fgPID := s.fgPID
			if fgPID == 0 {
				if fgName == "zsh" {
					fgPID = 42
				} else {
					fgPID = 99
				}
			}
			return json.Marshal(bridge.BlockProcess{
				Child:      &bridge.ProcEntry{PID: 42, Name: "zsh", CWD: s.wtRoot},
				Foreground: &bridge.ProcEntry{PID: fgPID, Name: fgName, CWD: s.wtRoot},
			})
		}
		return json.Marshal(bridge.BlockModes{Screen: "primary"})
	case "window":
		if len(rest) >= 2 && rest[1] == "close" {
			s.windowOpen = false
		}
		return []byte("{}"), nil
	case "kill":
		s.sessionOpen = false
		return []byte(""), nil
	default:
		return nil, fmt.Errorf("unexpected rex args: %v", rest)
	}
}

func TestCLI_JSONWorkflowsAndPatchUEK(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	wtRoot := filepath.Join(tmp, "wt1")
	commonDir := filepath.Join(tmp, "demo", ".git")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(commonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := &stubCLIRunner{wtRoot: wtRoot, commonDir: commonDir}

	// 1. open --json
	var out, errBuf bytes.Buffer
	if code := runWithRunner([]string{"open", "--cwd", wtRoot, "--no-client-focus", "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("open --json exit=%d stderr=%s", code, errBuf.String())
	}
	var openRes bridge.OpenResult
	if err := json.Unmarshal(out.Bytes(), &openRes); err != nil {
		t.Fatalf("decode open --json: %v", err)
	}
	if openRes.Action != "created_session" || openRes.SessionID != "session:cli" {
		t.Fatalf("unexpected open --json: %+v", openRes)
	}

	// 2. status --json
	out.Reset()
	errBuf.Reset()
	if code := runWithRunner([]string{"status", "--cwd", wtRoot, "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("status --json exit=%d stderr=%s", code, errBuf.String())
	}
	var statusRes bridge.StatusResult
	if err := json.Unmarshal(out.Bytes(), &statusRes); err != nil {
		t.Fatalf("decode status --json: %v", err)
	}
	if !statusRes.ServerRunning || statusRes.WindowID != "window:cli" || len(statusRes.Blocks) != 1 {
		t.Fatalf("unexpected status --json: %+v", statusRes)
	}

	// 3. settle --json
	out.Reset()
	errBuf.Reset()
	if code := runWithRunner([]string{"settle", "--cwd", wtRoot, "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("settle --json exit=%d stderr=%s", code, errBuf.String())
	}
	var settleRes bridge.SettleResult
	if err := json.Unmarshal(out.Bytes(), &settleRes); err != nil {
		t.Fatalf("decode settle --json: %v", err)
	}
	if settleRes.Action != "closed_window_and_session" {
		t.Fatalf("unexpected settle --json: %+v", settleRes)
	}

	// 4. patch-uek --json on minimal valid ELF64
	elfPath := filepath.Join(tmp, "mini.elf")
	elf := make([]byte, 64+56+32)
	copy(elf[0:6], []byte{0x7f, 'E', 'L', 'F', 2, 1})
	binary.LittleEndian.PutUint64(elf[32:40], 64)
	binary.LittleEndian.PutUint16(elf[54:56], 56)
	binary.LittleEndian.PutUint16(elf[56:58], 1)
	binary.LittleEndian.PutUint32(elf[64:68], 4)
	binary.LittleEndian.PutUint64(elf[64+8:64+16], 120)
	binary.LittleEndian.PutUint64(elf[64+32:64+40], 32)
	if err := os.WriteFile(elfPath, elf, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"patch-uek", "--json", elfPath}, &out, &errBuf); code != 0 {
		t.Fatalf("patch-uek --json exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"path"`) {
		t.Fatalf("unexpected patch-uek --json output: %s", out.String())
	}

	// 5. patch-uek accepts --json after the path, as documented, and still rejects extra operands.
	for _, tc := range []struct {
		args     []string
		wantCode int
	}{
		{[]string{"patch-uek", elfPath, "--json"}, 0},
		{[]string{"patch-uek", elfPath, "extra"}, 2},
		{[]string{"patch-uek", elfPath, "--json", "extra"}, 2},
		{[]string{"patch-uek", elfPath, "--bogus"}, 2},
		{[]string{"patch-uek", "--json"}, 2},
	} {
		out.Reset()
		errBuf.Reset()
		if code := run(tc.args, &out, &errBuf); code != tc.wantCode {
			t.Fatalf("%v exit=%d, want %d; stderr=%s", tc.args, code, tc.wantCode, errBuf.String())
		}
		if tc.wantCode == 0 && !json.Valid(out.Bytes()) {
			t.Fatalf("%v stdout is not JSON: %s", tc.args, out.String())
		}
	}
}

func TestCLI_SettleBusyForegroundAndAllowlist(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	wtRoot := filepath.Join(tmp, "wt1")
	commonDir := filepath.Join(tmp, "demo", ".git")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(commonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := &stubCLIRunner{
		sessionOpen: true,
		windowOpen:  true,
		wtRoot:      wtRoot,
		commonDir:   commonDir,
		fgName:      "agy",
		fgPID:       99,
	}

	var out, errBuf bytes.Buffer
	if code := runWithRunner([]string{"settle", "--cwd", wtRoot}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("settle busy exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "agy") || !strings.Contains(out.String(), "skipped settle") {
		t.Fatalf("expected busy foreground skip message mentioning agy, got: %q", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runWithRunner([]string{"settle", "--cwd", wtRoot, "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("settle busy --json exit=%d stderr=%s", code, errBuf.String())
	}
	var skipRes bridge.SettleResult
	if err := json.Unmarshal(out.Bytes(), &skipRes); err != nil {
		t.Fatalf("decode settle busy --json: %v", err)
	}
	if skipRes.Action != "skipped_busy_foreground" || skipRes.ProtectedForeground != "agy" {
		t.Fatalf("unexpected settle busy --json: %+v", skipRes)
	}

	out.Reset()
	errBuf.Reset()
	if code := runWithRunner([]string{"settle", "--cwd", wtRoot, "--allow-foreground", "agy", "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("settle --allow-foreground exit=%d stderr=%s", code, errBuf.String())
	}
	var closedRes bridge.SettleResult
	if err := json.Unmarshal(out.Bytes(), &closedRes); err != nil {
		t.Fatalf("decode settle allowlist --json: %v", err)
	}
	if closedRes.Action != "closed_window_and_session" {
		t.Fatalf("unexpected settle allowlist --json: %+v", closedRes)
	}
}

// stoppedServerRunner behaves like a stopped local Rex server: it starts unless told not to.
type stoppedServerRunner struct {
	*stubCLIRunner
	started bool
}

func (s *stoppedServerRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "rex" {
		if args[0] == "--autostart=false" {
			return nil, errors.New("no Rex server is running")
		}
		s.started = true
	}
	return s.stubCLIRunner.Run(ctx, name, args...)
}

func TestCLI_OpenDryRunNeverStartsServer(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	stub := &stoppedServerRunner{stubCLIRunner: &stubCLIRunner{wtRoot: tmp, commonDir: filepath.Join(tmp, "demo", ".git")}}

	var out, errBuf bytes.Buffer
	if code := runWithRunner([]string{"open", "--cwd", tmp, "--dry-run", "--json"}, &out, &errBuf, stub); code != 0 {
		t.Fatalf("open --dry-run exit=%d stderr=%s", code, errBuf.String())
	}
	var res bridge.OpenResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if stub.started || res.Action != "dry_run" || len(res.Warnings) != 1 {
		t.Fatalf("started=%t result=%+v, want a dry_run warning about the stopped server", stub.started, res)
	}
}
