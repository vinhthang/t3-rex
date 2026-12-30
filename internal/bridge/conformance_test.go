package bridge_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/vinhthang/t3-rex/internal/bridge"
)

const terminalCreator = "com.superlogical.terminal"

func idleShell(id, cwd string) fakeBlock {
	return fakeBlock{id: id, creator: terminalCreator, cwd: cwd, screen: "primary", fgName: "zsh"}
}

func newRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "commit", "--allow-empty", "-m", "init")
	return dir
}

func addWorktree(t *testing.T, repo, dir, branch string) bridge.WorktreeInfo {
	t.Helper()
	runGit(t, repo, "worktree", "add", "-b", branch, dir)
	return resolve(t, dir)
}

func resolve(t *testing.T, dir string) bridge.WorktreeInfo {
	t.Helper()
	wt, err := bridge.ResolveWorktree(t.Context(), bridge.ExecRunner{}, dir)
	if err != nil {
		t.Fatalf("ResolveWorktree(%s): %v", dir, err)
	}
	return wt
}

func apiSession(windows ...*fakeWindow) *fakeRexRunner {
	return &fakeRexRunner{
		delegateGit: true,
		nextSeq:     100,
		sessions:    []*fakeSession{{id: "session:1", label: "api", windows: windows}},
	}
}

func windowIDs(f *fakeRexRunner) []string {
	var ids []string
	for _, s := range f.sessions {
		for _, w := range s.windows {
			ids = append(ids, w.id)
		}
	}
	return ids
}

func settle(t *testing.T, f bridge.Runner, wt bridge.WorktreeInfo, opts bridge.SettleOptions) (bridge.SettleResult, error) {
	t.Helper()
	return bridge.Settle(t.Context(), &bridge.RexClient{Runner: f}, wt, opts)
}

func open(t *testing.T, f bridge.Runner, wt bridge.WorktreeInfo) (bridge.OpenResult, error) {
	t.Helper()
	return bridge.Open(t.Context(), &bridge.RexClient{Runner: f, Autostart: true}, wt, bridge.OpenOptions{NoClientFocus: true})
}

// Rex omits `foreground` when it "can't be found or read", so absence proves nothing about idleness.
func TestSettle_UnreadableForegroundIsProtected(t *testing.T) {
	t.Parallel()
	wt := bridge.WorktreeInfo{Root: "/srv/wt/api/wt-1", ProjectName: "api", WindowLabel: "feat/a", IsLinkedWorktree: true}

	cases := []struct {
		name        string
		secondPane  string
		wantAction  string
		wantForegnd string
	}{
		{"live child without foreground", `{"last_exit":null,"child":{"pid":5,"user_id":1,"name":"claude","cwd":"/srv/wt/api/wt-1"}}`, "skipped_busy_foreground", "unknown"},
		{"nothing readable and no exit recorded", `{"last_exit":null}`, "skipped_busy_foreground", "unknown"},
		{"live child despite a recorded exit", `{"last_exit":{"exit_code":0},"child":{"pid":5,"user_id":1,"name":"claude"}}`, "skipped_busy_foreground", "unknown"},
		{"program exited in a kept-open pane", `{"last_exit":{"exit_code":0}}`, "closed_window_and_session", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := apiSession(&fakeWindow{id: "window:1", label: "feat/a", blocks: []fakeBlock{
				idleShell("block:1", wt.Root),
				{id: "block:2", creator: terminalCreator, screen: "primary", processJSON: tc.secondPane},
			}})
			res, err := settle(t, f, wt, bridge.SettleOptions{AllowForeground: []string{"vite"}})
			if err != nil {
				t.Fatalf("Settle: %v", err)
			}
			if res.Action != tc.wantAction || res.ProtectedForeground != tc.wantForegnd {
				t.Fatalf("Settle = %+v, want action %q foreground %q", res, tc.wantAction, tc.wantForegnd)
			}
			if tc.wantForegnd != "" && (res.ProtectedBlockID != "block:2" || len(windowIDs(f)) != 1) {
				t.Fatalf("protected tab was disturbed: %+v windows=%v", res, windowIDs(f))
			}
		})
	}
}

func TestCWDMatch_RejectsTabsClaimedByAnotherCheckout(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	wt1 := addWorktree(t, repo, filepath.Join(tmp, "wt", "one"), "feat/one")
	wt2 := addWorktree(t, repo, filepath.Join(tmp, "wt", "two"), "feat/two")
	nested := addWorktree(t, repo, filepath.Join(wt1.Root, ".worktrees", "deep"), "feat/deep")
	mainRoot := resolve(t, repo).Root

	cases := []struct {
		name    string
		window  *fakeWindow
		claimed bool
	}{
		{"main tab with a split inside the worktree", &fakeWindow{id: "window:x", label: "main", blocks: []fakeBlock{idleShell("b1", mainRoot), idleShell("b2", wt1.Root)}}, true},
		{"main tab with its worktree split focused", &fakeWindow{id: "window:x", label: "main", focusedBlockID: "b2", blocks: []fakeBlock{idleShell("b1", mainRoot), idleShell("b2", wt1.Root)}}, true},
		{"main tab whose only shell visits the worktree", &fakeWindow{id: "window:x", label: "main", blocks: []fakeBlock{idleShell("b1", wt1.Root)}}, true},
		{"sibling tab with a split inside the worktree", &fakeWindow{id: "window:x", label: "stale", blocks: []fakeBlock{idleShell("b1", wt2.Root), idleShell("b2", wt1.Root)}}, true},
		{"tab of a worktree nested inside this one", &fakeWindow{id: "window:x", label: "stale", blocks: []fakeBlock{idleShell("b1", nested.Root)}}, true},
		{"own tab after a branch rename", &fakeWindow{id: "window:x", label: "feat/renamed-away", blocks: []fakeBlock{idleShell("b1", wt1.Root), idleShell("b2", "/")}}, false},
		{"own labelled tab with a split in the main checkout", &fakeWindow{id: "window:x", label: "feat/one", blocks: []fakeBlock{idleShell("b1", mainRoot), idleShell("b2", wt1.Root)}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := apiSession(tc.window)
			opened, err := open(t, f, wt1)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			wantOpen := "focused_window"
			if tc.claimed {
				wantOpen = "created_window"
			}
			if opened.Action != wantOpen {
				t.Fatalf("Open action = %q, want %q", opened.Action, wantOpen)
			}

			f = apiSession(tc.window)
			res, err := settle(t, f, wt1, bridge.SettleOptions{})
			if err != nil {
				t.Fatalf("Settle: %v", err)
			}
			wantSettle, wantLeft := "closed_window_and_session", 0
			if tc.claimed {
				wantSettle, wantLeft = "not_found", 1
			}
			if res.Action != wantSettle || len(windowIDs(f)) != wantLeft {
				t.Fatalf("Settle action = %q windows=%v, want %q with %d left", res.Action, windowIDs(f), wantSettle, wantLeft)
			}
		})
	}
}

func TestSettle_RequiresObservedCWD(t *testing.T) {
	t.Parallel()
	wt := bridge.WorktreeInfo{Root: "/srv/wt/api/wt-1", ProjectName: "api", WindowLabel: "feat/a", IsLinkedWorktree: true}

	t.Run("label match without a readable CWD is never closed", func(t *testing.T) {
		t.Parallel()
		for name, blk := range map[string]fakeBlock{
			"webview only":   {id: "block:1", creator: "com.superlogical.webview"},
			"cwd unreadable": {id: "block:1", creator: terminalCreator, screen: "primary", processJSON: `{"last_exit":null,"child":{"pid":5,"user_id":0,"name":"zsh"},"foreground":{"pid":5,"user_id":0,"name":"zsh"}}`},
		} {
			for _, force := range []bool{false, true} {
				f := apiSession(&fakeWindow{id: "window:1", label: "feat/a", blocks: []fakeBlock{blk}})
				res, err := settle(t, f, wt, bridge.SettleOptions{Force: force})
				if err != nil {
					t.Fatalf("%s force=%t: %v", name, force, err)
				}
				if res.Action != "not_found" || len(windowIDs(f)) != 1 {
					t.Fatalf("%s force=%t: action=%q windows=%v, want not_found with the tab intact", name, force, res.Action, windowIDs(f))
				}
			}
			f := apiSession(&fakeWindow{id: "window:1", label: "feat/a", blocks: []fakeBlock{blk}})
			if res, err := open(t, f, wt); err != nil || res.Action != "focused_window" {
				t.Fatalf("%s: Open = %q, %v; want focused_window on the label match", name, res.Action, err)
			}
		}
	})

	t.Run("probe failure is an error, not an absent tab", func(t *testing.T) {
		t.Parallel()
		probeErr := errors.New("rpc: connection reset by peer")
		for _, label := range []string{"feat/a", "feat/old-name"} {
			f := apiSession(&fakeWindow{id: "window:1", label: label, blocks: []fakeBlock{{id: "block:1", creator: terminalCreator, processErr: probeErr}}})
			if res, err := settle(t, f, wt, bridge.SettleOptions{}); !errors.Is(err, probeErr) {
				t.Fatalf("label %q: Settle = %q, %v; want the probe error", label, res.Action, err)
			}
			if res, err := open(t, f, wt); !errors.Is(err, probeErr) || len(windowIDs(f)) != 1 {
				t.Fatalf("label %q: Open = %q, %v windows=%v; want the probe error and no new tab", label, res.Action, err, windowIDs(f))
			}
		}
	})

	t.Run("pane closed between inspect and probe is not an error", func(t *testing.T) {
		t.Parallel()
		f := apiSession(&fakeWindow{id: "window:1", label: "feat/z", blocks: []fakeBlock{{id: "block:1", creator: terminalCreator, processErr: errors.New("block_not_found: block:1")}}})
		if res, err := settle(t, f, wt, bridge.SettleOptions{}); err != nil || res.Action != "not_found" {
			t.Fatalf("Settle = %q, %v; want not_found", res.Action, err)
		}
	})

	t.Run("probe failure elsewhere does not hide a verified tab", func(t *testing.T) {
		t.Parallel()
		f := apiSession(
			&fakeWindow{id: "window:broken", label: "feat/z", blocks: []fakeBlock{{id: "block:1", creator: terminalCreator, processErr: errors.New("boom")}}},
			&fakeWindow{id: "window:mine", label: "feat/old-name", blocks: []fakeBlock{idleShell("block:2", wt.Root)}},
		)
		res, err := settle(t, f, wt, bridge.SettleOptions{})
		if err != nil || res.Action != "closed_window" || res.WindowID != "window:mine" {
			t.Fatalf("Settle = %+v, %v; want window:mine closed", res, err)
		}
	})
}

// hookedRunner lets a test act at the exact moment a given rex subcommand is issued.
type hookedRunner struct {
	*fakeRexRunner
	before func(args []string)
}

func (h *hookedRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	h.before(args)
	return h.fakeRexRunner.Run(ctx, name, args...)
}

func TestSettle_KillNeverDestroysConcurrentlyOpenedTab(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	wt1 := addWorktree(t, repo, filepath.Join(tmp, "wt", "one"), "feat/one")
	wt2 := addWorktree(t, repo, filepath.Join(tmp, "wt", "two"), "feat/two")
	f := apiSession(&fakeWindow{id: "window:1", label: "feat/one", blocks: []fakeBlock{idleShell("block:1", wt1.Root)}})

	type outcome struct {
		res bridge.OpenResult
		err error
	}
	opened := make(chan outcome, 1)
	h := &hookedRunner{fakeRexRunner: f, before: func(args []string) {
		if !slices.Contains(args, "kill") {
			return
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			res, err := open(t, f, wt2)
			opened <- outcome{res, err}
		}()
		select {
		case <-done:
		case <-time.After(300 * time.Millisecond):
		}
	}}

	res, err := settle(t, h, wt1, bridge.SettleOptions{})
	if err != nil || res.Action != "closed_window_and_session" {
		t.Fatalf("Settle = %+v, %v", res, err)
	}
	got := <-opened
	if got.err != nil {
		t.Fatalf("concurrent Open: %v", got.err)
	}
	if !slices.Contains(windowIDs(f), got.res.WindowID) {
		t.Fatalf("Open returned %s (%s) but rex kill destroyed it; live windows=%v", got.res.WindowID, got.res.Action, windowIDs(f))
	}
}

func TestRepoLock_BoundedByContextAndSkippedOnDryRun(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	wt := addWorktree(t, repo, filepath.Join(tmp, "wt", "one"), "feat/one")

	held, err := os.OpenFile(filepath.Join(wt.CommonDir, "t3-rex.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(); err != nil {
			t.Errorf("close lock: %v", err)
		}
	})
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	f := apiSession(&fakeWindow{id: "window:1", label: "feat/one", blocks: []fakeBlock{idleShell("block:1", wt.Root)}})
	client := &bridge.RexClient{Runner: f}
	settleCtx, cancelSettle := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancelSettle()
	if _, err := bridge.Settle(settleCtx, client, wt, bridge.SettleOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Settle under a held lock: err = %v, want DeadlineExceeded", err)
	}
	openCtx, cancelOpen := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancelOpen()
	if _, err := bridge.Open(openCtx, client, wt, bridge.OpenOptions{NoClientFocus: true}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Open under a held lock: err = %v, want DeadlineExceeded", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("rex was called without holding the lock: %v", f.calls)
	}

	if res, err := settle(t, f, wt, bridge.SettleOptions{DryRun: true}); err != nil || res.Action != "dry_run" {
		t.Fatalf("dry-run Settle = %q, %v; want dry_run without waiting for the lock", res.Action, err)
	}
	if res, err := bridge.Open(t.Context(), client, wt, bridge.OpenOptions{DryRun: true}); err != nil || res.Action != "dry_run" {
		t.Fatalf("dry-run Open = %q, %v; want dry_run without waiting for the lock", res.Action, err)
	}
}

// A descendant that outlives the killed child (such as ssh under `rex -S`) keeps the output pipes open.
func TestExecRunner_DeadlineBoundsInheritedPipes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := (bridge.ExecRunner{}).Run(ctx, "sh", "-c", "sleep 8 & wait")
	if err == nil {
		t.Fatal("expected an error after the deadline")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("returned after %s with a 200ms deadline", elapsed)
	}
}

func TestSessionOwnership_IgnoresUnrelatedReposButNotRivals(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	api := newRepo(t, filepath.Join(tmp, "org-a", "api"))
	rival := newRepo(t, filepath.Join(tmp, "org-b", "api"))
	other := newRepo(t, filepath.Join(tmp, "org-a", "web"))
	linked := addWorktree(t, api, filepath.Join(tmp, "wt", "new"), "feat/new")
	mainWT := resolve(t, api)
	runGit(t, api, "checkout", "-b", "feat/unopened")
	mainOnNewBranch := resolve(t, api)

	cases := []struct {
		name string
		wt   bridge.WorktreeInfo
		cwds []string
		want string
	}{
		{"unrelated repo first", linked, []string{other, api}, "created_window"},
		{"unrelated repo last", linked, []string{api, other}, "created_window"},
		{"only an unrelated repo", linked, []string{other}, "created_window"},
		{"same-named repo only", linked, []string{rival}, "created_session"},
		{"same-named repo first", linked, []string{rival, api}, "created_session"},
		{"same-named repo last", linked, []string{api, rival}, "created_session"},
		{"main checkout, unrelated repo first", mainOnNewBranch, []string{other, "/"}, "created_window"},
		{"main checkout, same-named repo last", mainOnNewBranch, []string{"/", other, rival}, "created_session"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var wins []*fakeWindow
			for i, cwd := range tc.cwds {
				wins = append(wins, &fakeWindow{id: fmt.Sprintf("window:%d", i), label: fmt.Sprintf("tab-%d", i), blocks: []fakeBlock{idleShell(fmt.Sprintf("block:%d", i), cwd)}})
			}
			f := apiSession(wins...)
			res, err := open(t, f, tc.wt)
			if err != nil || res.Action != tc.want {
				t.Fatalf("Open(%s) = %q in %q, %v; want %q", mainWT.ProjectName, res.Action, res.SessionLabel, err, tc.want)
			}
		})
	}
}

func TestOpen_RefocusesTabAfterDrift(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	unrelated := newRepo(t, filepath.Join(tmp, "org", "web"))
	linked := addWorktree(t, repo, filepath.Join(tmp, "wt", "one"), "feat/one")
	nested := addWorktree(t, repo, filepath.Join(repo, ".worktrees", "deep"), "feat/deep")
	mainBefore := resolve(t, repo)
	runGit(t, repo, "checkout", "-b", "feat/switched")
	mainAfter := resolve(t, repo)

	cases := []struct {
		name       string
		wt         bridge.WorktreeInfo
		label      string
		cwd        string
		wantOpen   string
		wantForced string // settle --force
	}{
		{"main checkout switched branch", mainAfter, mainBefore.WindowLabel, mainBefore.Root, "focused_window", "closed_window_and_session"},
		{"main checkout ignores a nested worktree's tab", mainAfter, nested.WindowLabel, nested.Root, "created_window", "not_found"},
		{"main checkout ignores a nested worktree's relabelled tab", mainAfter, "stale", nested.Root, "created_window", "not_found"},
		{"worktree shell moved outside any repository", linked, "feat/one", "/", "focused_window", "not_found"},
		{"worktree shell moved to an unrelated repository", linked, "feat/one", unrelated, "focused_window", "not_found"},
		{"label is stale and the shell is in another checkout", linked, "feat/one", nested.Root, "created_window", "not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			win := &fakeWindow{id: "window:x", label: tc.label, blocks: []fakeBlock{idleShell("b1", tc.cwd)}}
			if res, err := open(t, apiSession(win), tc.wt); err != nil || res.Action != tc.wantOpen {
				t.Fatalf("Open = %q, %v; want %q", res.Action, err, tc.wantOpen)
			}
			if res, err := settle(t, apiSession(win), tc.wt, bridge.SettleOptions{Force: true}); err != nil || res.Action != tc.wantForced {
				t.Fatalf("Settle --force = %q, %v; want %q", res.Action, err, tc.wantForced)
			}
		})
	}
}

// Rex omits `ancestors` for chains over 16 deep or with an exited member, and `child` when unreadable.
func TestSettle_ShellIsIdleOnlyWhenProvenRoot(t *testing.T) {
	t.Parallel()
	wt := bridge.WorktreeInfo{Root: "/srv/wt/api/wt-1", ProjectName: "api", WindowLabel: "feat/a", IsLinkedWorktree: true}
	const (
		login = `"child":{"pid":10,"user_id":0,"name":"login"}`
		zsh   = `"foreground":{"pid":11,"user_id":1,"name":"zsh","argv0":"-zsh","cwd":"/srv/wt/api/wt-1"}`
	)
	for name, tc := range map[string]struct{ payload, want string }{
		"login is the direct parent":   {`{"last_exit":null,` + login + `,` + zsh + `,"ancestors":[{"pid":10,"user_id":0,"name":"login"}]}`, "closed_window_and_session"},
		"login without ancestors":      {`{"last_exit":null,` + login + `,` + zsh + `}`, "skipped_busy_foreground"},
		"parent is not the login root": {`{"last_exit":null,` + login + `,` + zsh + `,"ancestors":[{"pid":12,"user_id":1,"name":"zsh"}]}`, "skipped_busy_foreground"},
		"root process unreadable":      {`{"last_exit":null,` + zsh + `}`, "skipped_busy_foreground"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := apiSession(&fakeWindow{id: "window:1", label: "feat/a", blocks: []fakeBlock{{id: "block:1", creator: terminalCreator, screen: "primary", processJSON: tc.payload}}})
			if res, err := settle(t, f, wt, bridge.SettleOptions{}); err != nil || res.Action != tc.want {
				t.Fatalf("Settle = %+v, %v; want %q", res, err, tc.want)
			}
		})
	}
}

func TestCWDMatch_DetachedHeadPrefixDoesNotCollide(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	wtPrefixDir := filepath.Join(tmp, "wt", "wt-api")
	wtLongerDir := filepath.Join(tmp, "wt", "wt-api-2")
	runGit(t, repo, "worktree", "add", "--detach", wtPrefixDir)
	runGit(t, repo, "worktree", "add", "--detach", wtLongerDir)
	wtPrefix := resolve(t, wtPrefixDir)
	wtLongerDetached := resolve(t, wtLongerDir)

	// Switch wt-api-2 onto a branch so lookup must fall back from its stale detached label to CWD matching.
	runGit(t, wtLongerDir, "checkout", "-b", "feat/two")
	wtLonger := resolve(t, wtLongerDir)

	cases := []struct {
		name    string
		label   string
		claimed bool
	}{
		{"own detached label sharing prefix with sibling worktree", wtLongerDetached.WindowLabel, false},
		{"sibling detached label with sha still claims its own tab", wtPrefix.WindowLabel, true},
		{"sibling detached label without sha still claims its own tab", "wt:" + filepath.Base(wtPrefix.Root), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			win := &fakeWindow{id: "window:x", label: tc.label, blocks: []fakeBlock{idleShell("b1", wtLonger.Root)}}
			wantOpen := "focused_window"
			wantSettle := "closed_window_and_session"
			if tc.claimed {
				wantOpen = "created_window"
				wantSettle = "not_found"
			}
			if res, err := open(t, apiSession(win), wtLonger); err != nil || res.Action != wantOpen {
				t.Fatalf("Open(label=%q) = %q, %v; want %q", tc.label, res.Action, err, wantOpen)
			}
			if res, err := settle(t, apiSession(win), wtLonger, bridge.SettleOptions{}); err != nil || res.Action != wantSettle {
				t.Fatalf("Settle(label=%q) = %q, %v; want %q", tc.label, res.Action, err, wantSettle)
			}
		})
	}
}

func TestResolveCommonDir_ResolvesRelativePath(t *testing.T) {
	tmp := t.TempDir()
	repo := newRepo(t, filepath.Join(tmp, "org", "api"))
	sub := filepath.Join(repo, "nested", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	want := resolve(t, repo).CommonDir

	t.Chdir(repo)
	for _, rel := range []string{".", filepath.Join("nested", "pkg")} {
		got, err := bridge.ResolveCommonDir(t.Context(), bridge.ExecRunner{}, rel)
		if err != nil {
			t.Fatalf("ResolveCommonDir(%q): %v", rel, err)
		}
		if !filepath.IsAbs(got) || got != want {
			t.Fatalf("ResolveCommonDir(%q) = %q, want absolute %q", rel, got, want)
		}
	}
}
