package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vinhthang/t3-rex/internal/bridge"
)

type recordedCall struct {
	name string
	args []string
}

type fakeWindow struct {
	id             string
	label          string
	focusedBlockID string
	blocks         []fakeBlock
}

type fakeBlock struct {
	id        string
	creator   string
	flavor    string
	cwd       string
	screen    string // "primary" or "alternate"
	childName string
	childPID  int
	fgName    string
	fgPID     int
	fgArgv0   string
	fgScript  string
	ancestors []bridge.ProcEntry

	processJSON string // raw `process` payload, replacing the synthesized one
	processErr  error
}

type fakeSession struct {
	id             string
	label          string
	activeWindow   string
	revision       int64
	windows        []*fakeWindow
	detachedBlocks []fakeBlock
}

type fakeRexRunner struct {
	mu                sync.Mutex
	calls             []recordedCall
	sessions          []*fakeSession
	guiClients        []string
	clientActions     map[string][]string
	selectErr         error
	serverDown        bool
	serverErr         error
	cancelOnBlockCall bool
	cancelFunc        context.CancelFunc
	raceKillNotFound  bool
	delegateGit       bool
	omitNewBlockIDs   bool
	nextSeq           int
}

func (f *fakeRexRunner) nextID(prefix string) string {
	f.nextSeq++
	return fmt.Sprintf("%s:%d", prefix, f.nextSeq)
}

func (f *fakeRexRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, recordedCall{name: name, args: slices.Clone(args)})
	if name == "git" && f.delegateGit {
		f.mu.Unlock()
		out, err := (bridge.ExecRunner{}).Run(ctx, name, args...)
		f.mu.Lock()
		return out, err
	}
	if name != "rex" {
		return nil, fmt.Errorf("unexpected executable %q", name)
	}

	// Strip global flags before subcommand: --autostart=false, -S <host>, -C <client>
	var clientTarget string
	var autostartDisabled bool
	rest := args
	for len(rest) > 0 {
		switch rest[0] {
		case "--autostart=false":
			autostartDisabled = true
			rest = rest[1:]
		case "-S", "--server":
			if len(rest) < 2 {
				return nil, fmt.Errorf("missing -S value")
			}
			rest = rest[2:]
		case "-C", "--client":
			if len(rest) < 2 {
				return nil, fmt.Errorf("missing -C value")
			}
			clientTarget = rest[1]
			rest = rest[2:]
		case "--timeout":
			if len(rest) < 2 {
				return nil, fmt.Errorf("missing --timeout value")
			}
			rest = rest[2:]
		default:
			goto dispatch
		}
	}

dispatch:
	if f.serverErr != nil {
		return nil, f.serverErr
	}
	if f.serverDown && autostartDisabled {
		return nil, errors.New("no Rex server is running")
	}
	if len(rest) == 0 {
		return nil, errors.New("empty rex args")
	}

	switch rest[0] {
	case "ls":
		type item struct {
			SessionID string `json:"session_id"`
			Label     string `json:"label"`
		}
		out := struct {
			Sessions []item `json:"sessions"`
		}{Sessions: make([]item, 0, len(f.sessions))}
		for _, s := range f.sessions {
			out.Sessions = append(out.Sessions, item{SessionID: s.id, Label: s.label})
		}
		return json.Marshal(out)

	case "new":
		label := rest[1]
		var cwd, winLabel string
		for i := 2; i < len(rest); i++ {
			switch rest[i] {
			case "-c", "--cwd":
				i++
				cwd = rest[i]
			case "--window":
				i++
				winLabel = rest[i]
			case "--env":
				i++
			}
		}
		sid := f.nextID("session")
		wid := f.nextID("window")
		bid := f.nextID("block")
		s := &fakeSession{
			id:           sid,
			label:        label,
			activeWindow: wid,
			revision:     1,
			windows: []*fakeWindow{
				{
					id:    wid,
					label: winLabel,
					blocks: []fakeBlock{
						{id: bid, creator: "com.superlogical.terminal", flavor: "com.superlogical.terminal.shell", cwd: cwd, screen: "primary", fgName: "zsh"},
					},
				},
			},
		}
		f.sessions = append(f.sessions, s)
		blockIDs := []string{bid}
		if f.omitNewBlockIDs {
			blockIDs = nil
		}
		return json.Marshal(map[string]any{
			"session_id": sid,
			"initial_windows": []map[string]any{
				{"window_id": wid, "block_ids": blockIDs, "revision": 1},
			},
		})

	case "session":
		if len(rest) >= 3 && rest[1] == "inspect" {
			sid := rest[2]
			s := f.findSession(sid)
			if s == nil {
				return nil, fmt.Errorf("session_not_found: %s", sid)
			}
			return f.marshalSessionView(s)
		}
		return nil, fmt.Errorf("unsupported session subcommand: %v", rest)

	case "window":
		if len(rest) < 2 {
			return nil, fmt.Errorf("missing window subcommand")
		}
		switch rest[1] {
		case "new":
			var sid, cwd, winLabel string
			for i := 2; i < len(rest); i++ {
				switch rest[i] {
				case "-s", "--session":
					i++
					sid = rest[i]
				case "-c", "--cwd":
					i++
					cwd = rest[i]
				case "--env":
					i++
				case "--json":
				default:
					if !strings.HasPrefix(rest[i], "-") && winLabel == "" {
						winLabel = rest[i]
					}
				}
			}
			s := f.findSession(sid)
			if s == nil {
				return nil, fmt.Errorf("session_not_found: %s", sid)
			}
			wid := f.nextID("window")
			bid := f.nextID("block")
			s.revision++
			s.activeWindow = wid
			s.windows = append(s.windows, &fakeWindow{
				id:    wid,
				label: winLabel,
				blocks: []fakeBlock{
					{id: bid, creator: "com.superlogical.terminal", flavor: "com.superlogical.terminal.shell", cwd: cwd, screen: "primary", fgName: "zsh"},
				},
			})
			return json.Marshal(map[string]any{
				"window_id": wid,
				"block_ids": []string{bid},
				"revision":  s.revision,
			})

		case "focus":
			var sid, wid string
			for i := 2; i < len(rest); i++ {
				if rest[i] == "-s" || rest[i] == "--session" {
					i++
					sid = rest[i]
				} else if !strings.HasPrefix(rest[i], "-") {
					wid = rest[i]
				}
			}
			s := f.findSession(sid)
			if s == nil {
				return nil, fmt.Errorf("session_not_found: %s", sid)
			}
			s.activeWindow = wid
			s.revision++
			return []byte("{}"), nil

		case "close":
			var sid, wid string
			for i := 2; i < len(rest); i++ {
				if rest[i] == "-s" || rest[i] == "--session" {
					i++
					sid = rest[i]
				} else if !strings.HasPrefix(rest[i], "-") {
					wid = rest[i]
				}
			}
			s := f.findSession(sid)
			if s == nil {
				return nil, fmt.Errorf("session_not_found: %s", sid)
			}
			kept := make([]*fakeWindow, 0, len(s.windows))
			found := false
			for _, w := range s.windows {
				if w.id == wid {
					found = true
					continue
				}
				kept = append(kept, w)
			}
			if !found {
				return nil, fmt.Errorf("not_found: %s", wid)
			}
			s.windows = kept
			s.revision++
			return []byte("{}"), nil
		}
		return nil, fmt.Errorf("unsupported window subcommand: %v", rest)

	case "split":
		var sid, bid, cwd string
		for i := 1; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--session":
				i++
				sid = rest[i]
			case "-b", "--block":
				i++
				bid = rest[i]
			case "-c", "--cwd":
				i++
				cwd = rest[i]
			case "--ratio":
				i++
			}
		}
		s := f.findSession(sid)
		if s == nil {
			return nil, fmt.Errorf("session_not_found: %s", sid)
		}
		newBid := f.nextID("block")
		splitID := f.nextID("split")
		for _, w := range s.windows {
			for _, b := range w.blocks {
				if b.id == bid {
					w.blocks = append(w.blocks, fakeBlock{
						id:      newBid,
						creator: "com.superlogical.terminal",
						flavor:  "com.superlogical.terminal.shell",
						cwd:     cwd,
						screen:  "primary",
						fgName:  "zsh",
					})
					s.revision++
					return json.Marshal(map[string]any{
						"anchor_id": bid,
						"block_ids": []string{newBid},
						"split_ids": []string{splitID},
						"revision":  s.revision,
					})
				}
			}
		}
		return nil, fmt.Errorf("block_not_found: %s", bid)

	case "block":
		if len(rest) >= 2 && rest[1] == "ls" {
			var sid string
			for i := 2; i < len(rest); i++ {
				if (rest[i] == "-s" || rest[i] == "--session") && i+1 < len(rest) {
					i++
					sid = rest[i]
				}
			}
			s := f.findSession(sid)
			if s == nil {
				return nil, fmt.Errorf("session_not_found: %s", sid)
			}
			var ids []string
			for _, w := range s.windows {
				for _, b := range w.blocks {
					ids = append(ids, b.id)
				}
			}
			for _, b := range s.detachedBlocks {
				ids = append(ids, b.id)
			}
			if len(ids) == 0 {
				return []byte(""), nil
			}
			return []byte(strings.Join(ids, "\n") + "\n"), nil
		}
		if len(rest) >= 2 && rest[1] == "call" {
			if f.cancelOnBlockCall && f.cancelFunc != nil {
				f.cancelFunc()
				return nil, context.Canceled
			}
			var sid, bid, method string
			for i := 2; i < len(rest); i++ {
				switch rest[i] {
				case "-s", "--session":
					i++
					sid = rest[i]
				case "-b", "--block":
					i++
					bid = rest[i]
				default:
					if !strings.HasPrefix(rest[i], "-") && method == "" {
						method = rest[i]
					}
				}
			}
			blk := f.findBlock(sid, bid)
			if blk == nil {
				return nil, fmt.Errorf("block_not_found: %s", bid)
			}
			switch method {
			case "modes":
				return json.Marshal(map[string]any{
					"screen": blk.screen,
					"modes":  []any{},
				})
			case "process":
				if blk.processErr != nil {
					return nil, blk.processErr
				}
				if blk.processJSON != "" {
					return []byte(blk.processJSON), nil
				}
				childName := blk.childName
				if childName == "" {
					childName = "zsh"
				}
				childPID := blk.childPID
				if childPID == 0 {
					childPID = 100
				}
				fgName := blk.fgName
				if fgName == "" {
					fgName = childName
				}
				fgPID := blk.fgPID
				if fgPID == 0 {
					if fgName == childName {
						fgPID = childPID
					} else {
						fgPID = 101
					}
				}
				fgMap := map[string]any{
					"pid":     fgPID,
					"user_id": 1000,
					"name":    fgName,
					"cwd":     blk.cwd,
				}
				if blk.fgArgv0 != "" {
					fgMap["argv0"] = blk.fgArgv0
				}
				if blk.fgScript != "" {
					fgMap["script"] = blk.fgScript
				}
				resp := map[string]any{
					"last_exit": nil,
					"child": map[string]any{
						"pid":     childPID,
						"user_id": 1000,
						"name":    childName,
						"cwd":     blk.cwd,
					},
					"foreground": fgMap,
				}
				if len(blk.ancestors) > 0 {
					resp["ancestors"] = blk.ancestors
				}
				return json.Marshal(resp)
			}
		}
		return nil, fmt.Errorf("unsupported block call: %v", rest)

	case "kill":
		sid := rest[1]
		if f.raceKillNotFound {
			return nil, fmt.Errorf("session_not_found: %s", sid)
		}
		kept := make([]*fakeSession, 0, len(f.sessions))
		for _, s := range f.sessions {
			if s.id == sid {
				continue
			}
			kept = append(kept, s)
		}
		f.sessions = kept
		return []byte(""), nil

	case "client":
		if len(rest) >= 2 && rest[1] == "ls" {
			return []byte(strings.Join(f.guiClients, "\n") + "\n"), nil
		}
		return nil, fmt.Errorf("unsupported client subcommand: %v", rest)

	case "actions":
		if clientTarget == "" {
			return nil, errors.New("missing -C client target for actions")
		}
		names := []string{"session.select"}
		if f.clientActions != nil {
			if configured, ok := f.clientActions[clientTarget]; ok {
				names = configured
			}
		}
		items := make([]map[string]any, 0, len(names))
		for _, n := range names {
			items = append(items, map[string]any{"name": n})
		}
		return json.Marshal(map[string]any{"actions": items})

	case "do":
		if clientTarget == "" {
			return nil, errors.New("missing -C client target")
		}
		if f.selectErr != nil {
			return nil, f.selectErr
		}
		return []byte("null"), nil
	}

	return nil, fmt.Errorf("unhandled rex command: %v", rest)
}

func (f *fakeRexRunner) findSession(sid string) *fakeSession {
	for _, s := range f.sessions {
		if s.id == sid {
			return s
		}
	}
	return nil
}

func (f *fakeRexRunner) findBlock(sid, bid string) *fakeBlock {
	s := f.findSession(sid)
	if s == nil {
		return nil
	}
	for _, w := range s.windows {
		for i := range w.blocks {
			if w.blocks[i].id == bid {
				return &w.blocks[i]
			}
		}
	}
	return nil
}

func (f *fakeRexRunner) marshalSessionView(s *fakeSession) ([]byte, error) {
	wins := make([]map[string]any, 0, len(s.windows))
	for _, w := range s.windows {
		blks := make([]map[string]any, 0, len(w.blocks))
		focused := w.focusedBlockID
		for i, b := range w.blocks {
			if i == 0 && focused == "" {
				focused = b.id
			}
			blks = append(blks, map[string]any{
				"block_id":     b.id,
				"creator_name": b.creator,
				"flavor":       b.flavor,
				"label":        "",
			})
		}
		wins = append(wins, map[string]any{
			"window_id":        w.id,
			"label":            w.label,
			"focused_block_id": focused,
			"layers": []map[string]any{
				{
					"layer_id": "layer:1",
					"kind":     "tiled",
					"blocks":   blks,
				},
			},
		})
	}
	return json.Marshal(map[string]any{
		"session_id":       s.id,
		"label":            s.label,
		"active_window_id": s.activeWindow,
		"revision":         s.revision,
		"windows":          wins,
	})
}

func (f *fakeRexRunner) countSubcommand(sub string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, c := range f.calls {
		if slices.Contains(c.args, sub) {
			count++
		}
	}
	return count
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestResolveWorktree_GitTopology(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "sample-repo")
	if err := os.MkdirAll(filepath.Join(repoDir, "nested", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoDir, "add", "README.md")
	runGit(t, repoDir, "commit", "-m", "initial")
	headSHA := runGit(t, repoDir, "rev-parse", "--short=7", "HEAD")

	// Simulate T3 Code linked worktrees living outside the main repo under random IDs.
	branchWT := filepath.Join(tmp, "t3-worktrees", "wt-9f2c11")
	runGit(t, repoDir, "worktree", "add", "-b", "feat/wireguard-bridge", branchWT)

	detachedWT := filepath.Join(tmp, "t3-worktrees", "wt-detached")
	runGit(t, repoDir, "worktree", "add", "--detach", detachedWT)

	nonGitDir := filepath.Join(tmp, "not-a-repo")
	if err := os.MkdirAll(nonGitDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	runner := bridge.ExecRunner{}

	canonicalRepo, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	canonicalBranchWT, err := filepath.EvalSymlinks(branchWT)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("main checkout and nested subdir", func(t *testing.T) {
		for _, dir := range []string{repoDir, filepath.Join(repoDir, "nested", "pkg")} {
			wt, err := bridge.ResolveWorktree(ctx, runner, dir)
			if err != nil {
				t.Fatalf("ResolveWorktree(%s): %v", dir, err)
			}
			if wt.ProjectName != "sample-repo" {
				t.Errorf("ProjectName = %q, want sample-repo", wt.ProjectName)
			}
			if wt.Root != canonicalRepo {
				t.Errorf("Root = %q, want %q", wt.Root, canonicalRepo)
			}
			if wt.IsLinkedWorktree {
				t.Errorf("IsLinkedWorktree = true, want false")
			}
			if wt.WindowLabel != "main" {
				t.Errorf("WindowLabel = %q, want main", wt.WindowLabel)
			}
		}
	})

	t.Run("linked worktree resolves parent repo name", func(t *testing.T) {
		wt, err := bridge.ResolveWorktree(ctx, runner, branchWT)
		if err != nil {
			t.Fatalf("ResolveWorktree(branchWT): %v", err)
		}
		if wt.ProjectName != "sample-repo" {
			t.Errorf("ProjectName = %q, want sample-repo", wt.ProjectName)
		}
		if wt.Root != canonicalBranchWT {
			t.Errorf("Root = %q, want %q", wt.Root, canonicalBranchWT)
		}
		if !wt.IsLinkedWorktree {
			t.Errorf("IsLinkedWorktree = false, want true")
		}
		if wt.WindowLabel != "feat/wireguard-bridge" {
			t.Errorf("WindowLabel = %q, want feat/wireguard-bridge", wt.WindowLabel)
		}
	})

	t.Run("detached HEAD worktree gets deterministic wt label", func(t *testing.T) {
		wt, err := bridge.ResolveWorktree(ctx, runner, detachedWT)
		if err != nil {
			t.Fatalf("ResolveWorktree(detachedWT): %v", err)
		}
		if wt.ProjectName != "sample-repo" {
			t.Errorf("ProjectName = %q, want sample-repo", wt.ProjectName)
		}
		if !wt.IsLinkedWorktree {
			t.Errorf("IsLinkedWorktree = false, want true")
		}
		wantLabel := "wt:wt-detached:" + headSHA
		if wt.WindowLabel != wantLabel {
			t.Errorf("WindowLabel = %q, want %q", wt.WindowLabel, wantLabel)
		}
	})

	t.Run("non-git directory returns ErrNotGitRepo", func(t *testing.T) {
		_, err := bridge.ResolveWorktree(ctx, runner, nonGitDir)
		if !errors.Is(err, bridge.ErrNotGitRepo) {
			t.Fatalf("err = %v, want errors.Is(_, ErrNotGitRepo)", err)
		}
	})
}

func TestOpen_IdempotentLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fake := &fakeRexRunner{
		guiClients: []string{"client:hub-linux", "client:macbook"},
		clientActions: map[string][]string{
			"client:hub-linux": {}, // rex-webui-hub advertises no session.select action
			"client:macbook":   {"session.select"},
		},
	}
	client := &bridge.RexClient{Runner: fake, Autostart: true}

	wt1 := bridge.WorktreeInfo{
		Root:             "/srv/worktrees/api/wt-1",
		ProjectName:      "api",
		Branch:           "feat/auth",
		WindowLabel:      "feat/auth",
		IsLinkedWorktree: true,
	}
	wt2 := bridge.WorktreeInfo{
		Root:             "/srv/worktrees/api/wt-2",
		ProjectName:      "api",
		Branch:           "fix/race",
		WindowLabel:      "fix/race",
		IsLinkedWorktree: true,
	}

	// 1. Cold start creates session + tab + focuses Mac GUI client.
	res1, err := bridge.Open(ctx, client, wt1, bridge.OpenOptions{Layout: bridge.LayoutSingle})
	if err != nil {
		t.Fatalf("cold Open: %v", err)
	}
	if res1.Action != "created_session" {
		t.Fatalf("Action = %q, want created_session", res1.Action)
	}
	if res1.SessionID == "" || res1.WindowID == "" || res1.PrimaryBlockID == "" {
		t.Fatalf("missing IDs in OpenResult: %+v", res1)
	}
	if len(res1.FocusedClients) != 1 || res1.FocusedClients[0] != "client:macbook" {
		t.Fatalf("FocusedClients = %v, want [client:macbook]", res1.FocusedClients)
	}
	for _, c := range fake.calls {
		if slices.Contains(c.args, "actions") && !slices.Contains(c.args, "--timeout") {
			t.Fatalf("expected ClientSupportsAction to bound RPC with --timeout, got args: %v", c.args)
		}
	}
	if len(res1.Warnings) != 0 {
		t.Fatalf("headless hub client without session.select should be skipped cleanly, got warnings: %v", res1.Warnings)
	}
	if res1.SplitBlockID != "" {
		t.Fatalf("unexpected split block on single layout: %q", res1.SplitBlockID)
	}

	// 2. Warm session + new worktree with split layout creates window + 70/30 split.
	res2, err := bridge.Open(ctx, client, wt2, bridge.OpenOptions{Layout: bridge.LayoutSplit})
	if err != nil {
		t.Fatalf("warm split Open: %v", err)
	}
	if res2.Action != "created_window" {
		t.Fatalf("Action = %q, want created_window", res2.Action)
	}
	if res2.SessionID != res1.SessionID {
		t.Fatalf("SessionID = %q, want reuse %q", res2.SessionID, res1.SessionID)
	}
	if res2.SplitBlockID == "" {
		t.Fatalf("expected SplitBlockID on LayoutSplit")
	}

	// 3. Re-opening existing worktree focuses without duplicate window or extra split.
	splitsBefore := fake.countSubcommand("split")
	res3, err := bridge.Open(ctx, client, wt2, bridge.OpenOptions{Layout: bridge.LayoutSplit})
	if err != nil {
		t.Fatalf("re-open existing tab: %v", err)
	}
	if res3.Action != "focused_window" || res3.WindowID != res2.WindowID {
		t.Fatalf("re-open = %+v, want focused_window on %q", res3, res2.WindowID)
	}
	if fake.countSubcommand("split") != splitsBefore {
		t.Fatalf("re-opening an existing tab must not create another split")
	}

	// 4. Remote Control disabled on GUI client degrades gracefully (non-fatal warning).
	fake.selectErr = errors.New("client refused remote control")
	res4, err := bridge.Open(ctx, client, wt1, bridge.OpenOptions{Layout: bridge.LayoutSingle})
	if err != nil {
		t.Fatalf("Open with remote control refused should not fail: %v", err)
	}
	if len(res4.Warnings) == 0 {
		t.Fatalf("expected warning when GUI client refuses session.select")
	}
	fake.selectErr = nil

	// 5. Dry-run makes no mutating calls.
	wt3 := bridge.WorktreeInfo{
		Root:             "/srv/worktrees/api/wt-3",
		ProjectName:      "api",
		Branch:           "chore/dry",
		WindowLabel:      "chore/dry",
		IsLinkedWorktree: true,
	}
	callsBefore := len(fake.calls)
	res5, err := bridge.Open(ctx, client, wt3, bridge.OpenOptions{Layout: bridge.LayoutSingle, DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Open: %v", err)
	}
	if res5.Action != "dry_run" {
		t.Fatalf("Action = %q, want dry_run", res5.Action)
	}
	for _, c := range fake.calls[callsBefore:] {
		if slices.Contains(c.args, "new") || slices.Contains(c.args, "focus") || slices.Contains(c.args, "do") {
			t.Fatalf("dry-run issued mutating call: %v", c.args)
		}
	}
}

func TestSettle_SafeGuardsAndLIFOCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	fake := &fakeRexRunner{}
	client := &bridge.RexClient{Runner: fake, Autostart: false}

	// Seed one project session with two worktree windows.
	fake.sessions = []*fakeSession{
		{
			id:           "session:1",
			label:        "api",
			activeWindow: "window:1",
			revision:     4,
			windows: []*fakeWindow{
				{
					id:    "window:1",
					label: "feat/editor",
					blocks: []fakeBlock{
						{id: "block:1", creator: "com.superlogical.terminal", flavor: "com.superlogical.terminal.shell", cwd: "/srv/wt/api/wt-editor", screen: "alternate", fgName: "nvim"},
					},
				},
				{
					id:    "window:2",
					label: "feat/original-branch",
					blocks: []fakeBlock{
						{id: "block:2", creator: "com.superlogical.terminal", flavor: "com.superlogical.terminal.shell", cwd: "/srv/wt/api/wt-renamed/subdir", screen: "primary", fgName: "zsh"},
					},
				},
			},
		},
	}

	// 1. Main checkout is protected without --force.
	mainWT := bridge.WorktreeInfo{
		Root:             "/srv/repos/api",
		ProjectName:      "api",
		WindowLabel:      "main",
		IsLinkedWorktree: false,
	}
	resMain, err := bridge.Settle(ctx, client, mainWT, bridge.SettleOptions{})
	if err != nil {
		t.Fatalf("main checkout Settle: %v", err)
	}
	if resMain.Action != "skipped_main_checkout" {
		t.Fatalf("Action = %q, want skipped_main_checkout", resMain.Action)
	}

	// 2. Active full-screen TUI editor (alternate screen) is protected without --force.
	editorWT := bridge.WorktreeInfo{
		Root:             "/srv/wt/api/wt-editor",
		ProjectName:      "api",
		WindowLabel:      "feat/editor",
		IsLinkedWorktree: true,
	}
	resAlt, err := bridge.Settle(ctx, client, editorWT, bridge.SettleOptions{})
	if err != nil {
		t.Fatalf("alternate screen Settle: %v", err)
	}
	if resAlt.Action != "skipped_alternate_screen" || resAlt.ProtectedBlockID != "block:1" {
		t.Fatalf("unexpected alternate-screen result: %+v", resAlt)
	}
	if len(fake.sessions[0].windows) != 2 {
		t.Fatalf("editor window should still be open")
	}

	// 3. Branch-rename survival via block process.cwd closes only window:2 and keeps session alive.
	renamedWT := bridge.WorktreeInfo{
		Root:             "/srv/wt/api/wt-renamed",
		ProjectName:      "api",
		WindowLabel:      "feat/renamed-mid-thread",
		IsLinkedWorktree: true,
	}
	resRenamed, err := bridge.Settle(ctx, client, renamedWT, bridge.SettleOptions{})
	if err != nil {
		t.Fatalf("renamed-branch Settle: %v", err)
	}
	if resRenamed.Action != "closed_window" || resRenamed.WindowID != "window:2" {
		t.Fatalf("unexpected renamed settle result: %+v", resRenamed)
	}
	if len(fake.sessions) != 1 || len(fake.sessions[0].windows) != 1 {
		t.Fatalf("session should remain with 1 sibling window")
	}

	// 4. Force settle closes the last remaining window AND destroys empty 0-window session.
	resForce, err := bridge.Settle(ctx, client, editorWT, bridge.SettleOptions{Force: true})
	if err != nil {
		t.Fatalf("force Settle: %v", err)
	}
	if resForce.Action != "closed_window_and_session" {
		t.Fatalf("Action = %q, want closed_window_and_session", resForce.Action)
	}
	if len(fake.sessions) != 0 {
		t.Fatalf("empty session should have been killed, remaining = %d", len(fake.sessions))
	}

	// 5. Server not running with Autostart=false settles cleanly as not_found without error.
	fake.serverDown = true
	resDown, err := bridge.Settle(ctx, client, editorWT, bridge.SettleOptions{})
	if err != nil {
		t.Fatalf("server-down Settle should not fail: %v", err)
	}
	if resDown.Action != "not_found" {
		t.Fatalf("Action = %q, want not_found", resDown.Action)
	}
}

func TestRunSelfTest(t *testing.T) {
	t.Parallel()
	if err := bridge.RunSelfTest(); err != nil {
		t.Fatalf("RunSelfTest failed: %v", err)
	}
}

func TestExecRunner_FallbackPathResolution(t *testing.T) {
	tmpHome := t.TempDir()
	localBin := filepath.Join(tmpHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	probeScript := filepath.Join(localBin, "t3-rex-path-probe")
	if err := os.WriteFile(probeScript, []byte("#!/bin/sh\necho fallback-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)
	t.Setenv("PATH", "/nonexistent-gui-path")

	out, err := (bridge.ExecRunner{}).Run(context.Background(), "t3-rex-path-probe")
	if err != nil {
		t.Fatalf("ExecRunner failed to resolve binary from ~/.local/bin under stripped GUI PATH: %v", err)
	}
	if strings.TrimSpace(string(out)) != "fallback-ok" {
		t.Fatalf("unexpected output %q, want fallback-ok", string(out))
	}
}

func TestWindowIdentity_StaleLabelAndRepoCollision(t *testing.T) {
	t.Parallel()

	t.Run("stale window label from switched branch never matches another worktree root", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		fake := &fakeRexRunner{
			nextSeq: 1,
			sessions: []*fakeSession{
				{
					id:           "session:1",
					label:        "api",
					activeWindow: "window:1",
					revision:     2,
					windows: []*fakeWindow{
						{
							id:    "window:1",
							label: "feat/auth", // stale label: wt-1 switched branches inside shell
							blocks: []fakeBlock{
								{id: "block:1", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-1", screen: "primary", fgName: "zsh"},
							},
						},
					},
				},
			},
		}

		wt2 := bridge.WorktreeInfo{
			Root:             "/srv/wt/api/wt-2",
			ProjectName:      "api",
			Branch:           "feat/auth",
			WindowLabel:      "feat/auth",
			IsLinkedWorktree: true,
		}

		// Settle on wt-2 must NOT close wt-1's live tab just because the window label matches.
		settleClient := &bridge.RexClient{Runner: fake, Autostart: false}
		settleRes, err := bridge.Settle(ctx, settleClient, wt2, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle(wt2): %v", err)
		}
		if settleRes.Action != "not_found" {
			t.Fatalf("Settle(wt2) action = %q, want not_found (closed wrong worktree window!)", settleRes.Action)
		}
		if len(fake.sessions[0].windows) != 1 {
			t.Fatalf("wt-1 window was wrongly closed")
		}

		// Open on wt-2 must create a distinct window for wt-2 instead of focusing wt-1.
		openClient := &bridge.RexClient{Runner: fake, Autostart: true}
		openRes, err := bridge.Open(ctx, openClient, wt2, bridge.OpenOptions{Layout: bridge.LayoutSingle, NoClientFocus: true})
		if err != nil {
			t.Fatalf("Open(wt2): %v", err)
		}
		if openRes.Action != "created_window" || openRes.WindowID == "window:1" || len(fake.sessions[0].windows) != 2 {
			t.Fatalf("Open(wt2) = %+v, windows=%d, want created_window distinct from window:1", openRes, len(fake.sessions[0].windows))
		}
	})

	t.Run("distinct repos with identical basename do not collide", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		repoA := filepath.Join(tmp, "org-a", "api")
		repoB := filepath.Join(tmp, "org-b", "api")
		for _, r := range []string{repoA, repoB} {
			if err := os.MkdirAll(r, 0o755); err != nil {
				t.Fatal(err)
			}
			runGit(t, r, "init", "-b", "main")
			if err := os.WriteFile(filepath.Join(r, "README.md"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, r, "add", "README.md")
			runGit(t, r, "commit", "-m", "init")
		}

		wtADir := filepath.Join(tmp, "t3-wt", "wt-a")
		wtBDir := filepath.Join(tmp, "t3-wt", "wt-b")
		runGit(t, repoA, "worktree", "add", "-b", "feat/shared", wtADir)
		runGit(t, repoB, "worktree", "add", "-b", "feat/shared", wtBDir)

		ctx := context.Background()
		wtA, err := bridge.ResolveWorktree(ctx, bridge.ExecRunner{}, wtADir)
		if err != nil {
			t.Fatalf("ResolveWorktree(wtA): %v", err)
		}
		wtB, err := bridge.ResolveWorktree(ctx, bridge.ExecRunner{}, wtBDir)
		if err != nil {
			t.Fatalf("ResolveWorktree(wtB): %v", err)
		}

		fake := &fakeRexRunner{delegateGit: true}
		openClient := &bridge.RexClient{Runner: fake, Autostart: true}

		resA, err := bridge.Open(ctx, openClient, wtA, bridge.OpenOptions{NoClientFocus: true})
		if err != nil {
			t.Fatalf("Open(wtA): %v", err)
		}
		resB, err := bridge.Open(ctx, openClient, wtB, bridge.OpenOptions{NoClientFocus: true})
		if err != nil {
			t.Fatalf("Open(wtB): %v", err)
		}
		if resB.SessionID == resA.SessionID {
			t.Fatalf("colliding repo org-b/api attached to org-a/api session %s", resA.SessionID)
		}

		// Settle on wtB closes only org-b/api's session and leaves org-a/api intact.
		settleClient := &bridge.RexClient{Runner: fake, Autostart: false}
		settleB, err := bridge.Settle(ctx, settleClient, wtB, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle(wtB): %v", err)
		}
		if settleB.Action != "closed_window_and_session" {
			t.Fatalf("Settle(wtB) action = %q, want closed_window_and_session", settleB.Action)
		}
		if len(fake.sessions) != 1 || fake.sessions[0].id != resA.SessionID {
			t.Fatalf("org-a/api session was disturbed: %+v", fake.sessions)
		}
	})
}

func TestResilience_DuplicateSessions_Errors_AndDetachedBlocks(t *testing.T) {
	t.Parallel()

	t.Run("scans across duplicate session labels from concurrent cold-start", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		fake := &fakeRexRunner{
			sessions: []*fakeSession{
				{
					id:    "session:1",
					label: "api",
					windows: []*fakeWindow{
						{
							id:    "window:1",
							label: "feat/a",
							blocks: []fakeBlock{
								{id: "block:1", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-a", screen: "primary", fgName: "zsh"},
							},
						},
					},
				},
				{
					id:    "session:2",
					label: "api",
					windows: []*fakeWindow{
						{
							id:             "window:2",
							label:          "feat/b",
							focusedBlockID: "block:web",
							blocks: []fakeBlock{
								{id: "block:web", creator: "com.superlogical.webview"},
								{id: "block:2", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-b", screen: "primary", fgName: "go"},
							},
						},
					},
				},
			},
		}
		wtB := bridge.WorktreeInfo{
			Root:             "/srv/wt/api/wt-b",
			ProjectName:      "api",
			WindowLabel:      "feat/b",
			IsLinkedWorktree: true,
		}

		statusClient := &bridge.RexClient{Runner: fake, Autostart: false}
		st, err := bridge.Status(ctx, statusClient, wtB)
		if err != nil {
			t.Fatalf("Status(wtB): %v", err)
		}
		if st.SessionID != "session:2" || st.WindowID != "window:2" {
			t.Fatalf("Status missed second duplicate session: %+v", st)
		}

		openClient := &bridge.RexClient{Runner: fake, Autostart: true}
		openRes, err := bridge.Open(ctx, openClient, wtB, bridge.OpenOptions{NoClientFocus: true})
		if err != nil {
			t.Fatalf("Open(wtB): %v", err)
		}
		if openRes.Action != "focused_window" || openRes.SessionID != "session:2" || openRes.PrimaryBlockID != "block:2" {
			t.Fatalf("Open(wtB) = %+v, want focused_window on session:2 with terminal block:2", openRes)
		}
	})

	t.Run("remote server SSH failure surfaces instead of false not_found", func(t *testing.T) {
		t.Parallel()
		fake := &fakeRexRunner{
			serverErr: errors.New("ssh: connect to host 10.10.0.5 port 22: Connection refused"),
		}
		client := &bridge.RexClient{Runner: fake, Server: "hub", Autostart: false}
		wt := bridge.WorktreeInfo{
			Root:             "/srv/wt/api/wt-1",
			ProjectName:      "api",
			WindowLabel:      "feat/a",
			IsLinkedWorktree: true,
		}
		if _, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{}); err == nil {
			t.Fatalf("expected SSH connection refused on remote --server to return an error")
		}
	})

	t.Run("context cancellation during block CWD scan propagates error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake := &fakeRexRunner{
			cancelOnBlockCall: true,
			cancelFunc:        cancel,
			sessions: []*fakeSession{
				{
					id:    "session:1",
					label: "api",
					windows: []*fakeWindow{
						{
							id:    "window:1",
							label: "feat/old-name",
							blocks: []fakeBlock{
								{id: "block:1", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-1", screen: "primary"},
							},
						},
					},
				},
			},
		}
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		wt := bridge.WorktreeInfo{
			Root:             "/srv/wt/api/wt-1",
			ProjectName:      "api",
			WindowLabel:      "feat/new-name",
			IsLinkedWorktree: true,
		}
		if _, err := bridge.Settle(ctx, client, wt, bridge.SettleOptions{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("Settle err = %v, want context.Canceled", err)
		}
	})

	t.Run("preserves 0-window session with detached blocks and tolerates concurrent kill race", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		fake := &fakeRexRunner{
			sessions: []*fakeSession{
				{
					id:    "session:detached",
					label: "api",
					windows: []*fakeWindow{
						{
							id:    "window:1",
							label: "feat/a",
							blocks: []fakeBlock{
								{id: "block:1", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-a", screen: "primary"},
							},
						},
					},
					detachedBlocks: []fakeBlock{
						{id: "block:daemon", creator: "com.superlogical.terminal"},
					},
				},
			},
		}
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		wt := bridge.WorktreeInfo{
			Root:             "/srv/wt/api/wt-a",
			ProjectName:      "api",
			WindowLabel:      "feat/a",
			IsLinkedWorktree: true,
		}
		res, err := bridge.Settle(ctx, client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle with detached block: %v", err)
		}
		if res.Action != "closed_window" || len(fake.sessions) != 1 {
			t.Fatalf("session with detached block should be kept alive: res=%+v sessions=%d", res, len(fake.sessions))
		}

		// Clear detached block, re-add window, and simulate concurrent Settle winning KillSession first.
		fake.sessions[0].detachedBlocks = nil
		fake.sessions[0].windows = []*fakeWindow{
			{
				id:    "window:2",
				label: "feat/a",
				blocks: []fakeBlock{
					{id: "block:2", creator: "com.superlogical.terminal", cwd: "/srv/wt/api/wt-a", screen: "primary"},
				},
			},
		}
		fake.raceKillNotFound = true
		resRace, err := bridge.Settle(ctx, client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle concurrent kill race should succeed idempotently: %v", err)
		}
		if resRace.Action != "closed_window_and_session" {
			t.Fatalf("Action = %q, want closed_window_and_session", resRace.Action)
		}
	})
}

func TestSettle_ForegroundBusyGuard(t *testing.T) {
	t.Parallel()

	wt := bridge.WorktreeInfo{
		Root:             "/srv/wt/api/wt-busy",
		ProjectName:      "api",
		WindowLabel:      "feat/busy",
		IsLinkedWorktree: true,
	}

	makeFake := func(blocks []fakeBlock) *fakeRexRunner {
		return &fakeRexRunner{
			sessions: []*fakeSession{
				{
					id:           "session:1",
					label:        "api",
					activeWindow: "window:1",
					revision:     2,
					windows: []*fakeWindow{
						{
							id:     "window:1",
							label:  "feat/busy",
							blocks: blocks,
						},
					},
				},
			},
		}
	}

	t.Run("protects primary-screen inline CLI and labels via argv0", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "bash",
			childPID:  100,
			fgName:    "agy.1797526330540579651.old",
			fgArgv0:   "agy",
			fgPID:     250,
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "skipped_busy_foreground" || res.ProtectedBlockID != "block:1" || res.ProtectedForeground != "agy" {
			t.Fatalf("Settle = %+v, want skipped_busy_foreground block:1 agy", res)
		}
		if len(fake.sessions) != 1 || len(fake.sessions[0].windows) != 1 {
			t.Fatalf("busy window should stay open")
		}
	})

	t.Run("protects busy secondary split pane", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{
			{
				id:        "block:1",
				creator:   "com.superlogical.terminal",
				cwd:       wt.Root,
				screen:    "primary",
				childName: "bash",
				childPID:  100,
				fgName:    "bash",
				fgPID:     100,
			},
			{
				id:        "block:2",
				creator:   "com.superlogical.terminal",
				cwd:       wt.Root,
				screen:    "primary",
				childName: "bash",
				childPID:  110,
				fgName:    "sleep",
				fgPID:     111,
			},
		})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "skipped_busy_foreground" || res.ProtectedBlockID != "block:2" || res.ProtectedForeground != "sleep" {
			t.Fatalf("Settle = %+v, want skipped_busy_foreground block:2 sleep", res)
		}
	})

	t.Run("protects Linux subshell when foreground PID differs from root shell", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "bash",
			childPID:  100,
			fgName:    "bash",
			fgPID:     205,
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "skipped_busy_foreground" || res.ProtectedForeground != "bash" {
			t.Fatalf("Settle = %+v, want skipped_busy_foreground bash", res)
		}
	})

	t.Run("allows idle macOS login shell to settle", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "login",
			childPID:  789,
			fgName:    "zsh",
			fgArgv0:   "-zsh",
			fgPID:     790,
			ancestors: []bridge.ProcEntry{{PID: 789, Name: "login"}},
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "closed_window_and_session" {
			t.Fatalf("Settle = %+v, want closed_window_and_session for idle macOS login shell", res)
		}
	})

	t.Run("protects macOS nested subshell under login", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "login",
			childPID:  789,
			fgName:    "bash",
			fgPID:     850,
			ancestors: []bridge.ProcEntry{{PID: 790, Name: "zsh"}, {PID: 789, Name: "login"}},
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "skipped_busy_foreground" || res.ProtectedForeground != "bash" {
			t.Fatalf("Settle = %+v, want skipped_busy_foreground bash", res)
		}
	})

	t.Run("AllowForeground matches script basename and permits settle", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "bash",
			childPID:  100,
			fgName:    "node",
			fgScript:  "/srv/wt/node_modules/.bin/vite",
			fgPID:     300,
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{
			AllowForeground: bridge.ParseProcessAllowlist("vite, air"),
		})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "closed_window_and_session" {
			t.Fatalf("Settle = %+v, want closed_window_and_session with AllowForeground=vite", res)
		}
	})

	t.Run("Force overrides busy foreground", func(t *testing.T) {
		t.Parallel()
		fake := makeFake([]fakeBlock{{
			id:        "block:1",
			creator:   "com.superlogical.terminal",
			cwd:       wt.Root,
			screen:    "primary",
			childName: "bash",
			childPID:  100,
			fgName:    "claude",
			fgPID:     400,
		}})
		client := &bridge.RexClient{Runner: fake, Autostart: false}
		res, err := bridge.Settle(context.Background(), client, wt, bridge.SettleOptions{Force: true})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if res.Action != "closed_window_and_session" {
			t.Fatalf("Settle = %+v, want closed_window_and_session with Force=true", res)
		}
	})
}

func TestOpen_WarnsWhenSplitHasNoPrimaryBlockID(t *testing.T) {
	t.Parallel()
	fake := &fakeRexRunner{omitNewBlockIDs: true}
	client := &bridge.RexClient{Runner: fake, Autostart: true}
	wt := bridge.WorktreeInfo{
		Root:             "/srv/wt/api/wt-nosplit",
		ProjectName:      "api",
		WindowLabel:      "feat/nosplit",
		IsLinkedWorktree: true,
	}
	res, err := bridge.Open(context.Background(), client, wt, bridge.OpenOptions{
		Layout:        bridge.LayoutSplit,
		NoClientFocus: true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "split") {
		t.Fatalf("expected warning when split has no primary block ID, got warnings=%v", res.Warnings)
	}
}
