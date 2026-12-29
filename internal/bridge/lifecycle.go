package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	maxBlockProbeConcurrency = 4
	unknownForeground        = "unknown"
)

// LayoutMode selects the initial pane topology for newly created worktree tabs.
type LayoutMode string

const (
	LayoutSingle LayoutMode = "single"
	LayoutSplit  LayoutMode = "split"
)

// ParseLayout validates and normalizes a layout flag/env value.
func ParseLayout(raw string) (LayoutMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "single":
		return LayoutSingle, nil
	case "split":
		return LayoutSplit, nil
	default:
		return "", fmt.Errorf("invalid layout %q: expected single or split", raw)
	}
}

// OpenOptions configures `t3-rex open`.
type OpenOptions struct {
	Layout        LayoutMode
	NoClientFocus bool
	DryRun        bool
}

// OpenResult summarizes the outcome of `t3-rex open`.
type OpenResult struct {
	Action         string       `json:"action"`
	Worktree       WorktreeInfo `json:"worktree"`
	SessionID      string       `json:"session_id,omitempty"`
	SessionLabel   string       `json:"session_label,omitempty"`
	WindowID       string       `json:"window_id,omitempty"`
	PrimaryBlockID string       `json:"primary_block_id,omitempty"`
	SplitBlockID   string       `json:"split_block_id,omitempty"`
	FocusedClients []string     `json:"focused_clients,omitempty"`
	Warnings       []string     `json:"warnings,omitempty"`
}

// SettleOptions configures `t3-rex settle`.
type SettleOptions struct {
	Force            bool
	KeepEmptySession bool
	DryRun           bool
	AllowForeground  []string
}

// ParseProcessAllowlist parses a comma-separated list of foreground process names allowed to close during settle.
func ParseProcessAllowlist(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		tok := baseProcName(part)
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SettleResult summarizes the outcome of `t3-rex settle`.
type SettleResult struct {
	Action              string       `json:"action"`
	Worktree            WorktreeInfo `json:"worktree"`
	SessionID           string       `json:"session_id,omitempty"`
	SessionLabel        string       `json:"session_label,omitempty"`
	WindowID            string       `json:"window_id,omitempty"`
	ProtectedBlockID    string       `json:"protected_block_id,omitempty"`
	ProtectedForeground string       `json:"protected_foreground,omitempty"`
}

// BlockStatusEntry summarizes one terminal pane inside a worktree tab.
type BlockStatusEntry struct {
	BlockID    string `json:"block_id"`
	Screen     string `json:"screen,omitempty"`
	Foreground string `json:"foreground,omitempty"`
	CWD        string `json:"cwd,omitempty"`
}

// StatusResult summarizes read-only mapping state for `t3-rex status`.
type StatusResult struct {
	Worktree      WorktreeInfo       `json:"worktree"`
	ServerRunning bool               `json:"server_running"`
	ServerError   string             `json:"server_error,omitempty"`
	SessionID     string             `json:"session_id,omitempty"`
	SessionLabel  string             `json:"session_label,omitempty"`
	WindowID      string             `json:"window_id,omitempty"`
	WindowLabel   string             `json:"window_label,omitempty"`
	Blocks        []BlockStatusEntry `json:"blocks,omitempty"`
}

// Open idempotently ensures a project session and worktree tab exist in Rex and focuses connected GUI clients.
func Open(ctx context.Context, client *RexClient, wt WorktreeInfo, opts OpenOptions) (OpenResult, error) {
	layout, err := ParseLayout(string(opts.Layout))
	if err != nil {
		return OpenResult{}, err
	}

	res, err := ensureTab(ctx, client, wt, layout, opts.DryRun)
	if err != nil || opts.DryRun || opts.NoClientFocus {
		return res, err
	}

	clients, err := client.ListGUIClients(ctx)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("list GUI clients: %v", err))
		return res, nil
	}
	for _, cid := range clients {
		supported, checkErr := client.ClientSupportsAction(ctx, cid, "session.select")
		if checkErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("inspect client %s actions: %v", cid, checkErr))
			continue
		}
		if !supported {
			continue
		}
		if err := client.SelectClientSession(ctx, cid, res.SessionID, res.WindowID); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("focus client %s: %v", cid, err))
			continue
		}
		res.FocusedClients = append(res.FocusedClients, cid)
	}
	return res, nil
}

// ensureTab finds or creates the worktree's tab, holding the repository lock unless dryRun is set.
func ensureTab(ctx context.Context, client *RexClient, wt WorktreeInfo, layout LayoutMode, dryRun bool) (res OpenResult, err error) {
	res = OpenResult{Worktree: wt}
	if !dryRun {
		unlock, lockErr := lockRepo(ctx, wt.CommonDir)
		if lockErr != nil {
			return res, lockErr
		}
		defer func() { err = errors.Join(err, unlock()) }()
	}

	sessions, err := client.ListSessions(ctx)
	if err != nil {
		if dryRun && client.isServerUnavailable(err) {
			res.Action = "dry_run"
			res.Warnings = append(res.Warnings, "rex server not running (autostart disabled)")
			return res, nil
		}
		return res, err
	}

	resolved, err := resolveRepoTarget(ctx, client, sessions, wt)
	if err != nil {
		return res, err
	}

	var createdFreshTab bool
	if resolved.matchedSession == nil {
		res.SessionLabel = resolved.newSessionLabel
		if dryRun {
			res.Action = "dry_run"
			return res, nil
		}
		created, err := client.CreateSession(ctx, resolved.newSessionLabel, wt.Root, wt.WindowLabel)
		if err != nil {
			return res, err
		}
		res.Action = "created_session"
		res.SessionID = created.SessionID
		res.WindowID = created.WindowID
		res.PrimaryBlockID = created.PrimaryBlockID
		createdFreshTab = true
	} else {
		res.SessionID = resolved.matchedSession.SessionID
		res.SessionLabel = resolved.matchedSession.Label
		if resolved.matchedWindow != nil {
			res.WindowID = resolved.matchedWindow.WindowID
			res.PrimaryBlockID = firstTerminalBlockID(*resolved.matchedWindow)
			if dryRun {
				res.Action = "dry_run"
				return res, nil
			}
			if err := client.FocusWindow(ctx, res.SessionID, res.WindowID); err != nil {
				return res, err
			}
			res.Action = "focused_window"
		} else {
			if dryRun {
				res.Action = "dry_run"
				return res, nil
			}
			created, err := client.CreateWindow(ctx, res.SessionID, wt.WindowLabel, wt.Root)
			if err != nil {
				return res, err
			}
			res.Action = "created_window"
			res.WindowID = created.WindowID
			res.PrimaryBlockID = created.PrimaryBlockID
			createdFreshTab = true
		}
	}

	if createdFreshTab && layout == LayoutSplit {
		if res.PrimaryBlockID != "" {
			splitBid, err := client.SplitRight(ctx, res.SessionID, res.PrimaryBlockID, wt.Root)
			if err != nil {
				return res, err
			}
			res.SplitBlockID = splitBid
		} else {
			res.Warnings = append(res.Warnings, "split layout requested but rex returned no primary terminal block ID")
		}
	}

	return res, nil
}

// Settle safely closes the Rex tab matching a settled linked worktree and destroys the session if empty.
func Settle(ctx context.Context, client *RexClient, wt WorktreeInfo, opts SettleOptions) (res SettleResult, err error) {
	res = SettleResult{Worktree: wt}
	if !wt.IsLinkedWorktree && !opts.Force {
		res.Action = "skipped_main_checkout"
		return res, nil
	}
	if !opts.DryRun {
		unlock, lockErr := lockRepo(ctx, wt.CommonDir)
		if lockErr != nil {
			return res, lockErr
		}
		defer func() { err = errors.Join(err, unlock()) }()
	}

	sessions, err := client.ListSessions(ctx)
	if err != nil {
		if !client.Autostart && client.isServerUnavailable(err) {
			res.Action = "not_found"
			return res, nil
		}
		return res, err
	}

	resolved, err := resolveRepoTarget(ctx, client, sessions, wt)
	if err != nil {
		return res, err
	}
	// A label alone can be stale, and --force overrides the guards below, not the tab's identity.
	if resolved.matchedWindow == nil || !resolved.cwdVerified {
		res.Action = "not_found"
		return res, nil
	}

	res.SessionID = resolved.matchedSession.SessionID
	res.SessionLabel = resolved.matchedSession.Label
	win := resolved.matchedWindow
	res.WindowID = win.WindowID

	if !opts.Force {
		for _, blk := range terminalBlocks(*win) {
			modes, err := client.GetBlockModes(ctx, res.SessionID, blk.BlockID)
			if err != nil {
				if cErr := contextErr(ctx, err); cErr != nil {
					return res, cErr
				}
				if isRexResourceNotFound(err) {
					continue
				}
				return res, err
			}
			if strings.EqualFold(modes.Screen, "alternate") {
				res.Action = "skipped_alternate_screen"
				res.ProtectedBlockID = blk.BlockID
				return res, nil
			}

			proc, cached := resolved.procCache[blk.BlockID]
			if !cached {
				proc, err = client.GetBlockProcess(ctx, res.SessionID, blk.BlockID)
				if err != nil {
					if cErr := contextErr(ctx, err); cErr != nil {
						return res, cErr
					}
					if isRexResourceNotFound(err) {
						continue
					}
					return res, err
				}
			}
			if fgLabel, busy := busyForegroundProcess(proc, opts.AllowForeground); busy {
				res.Action = "skipped_busy_foreground"
				res.ProtectedBlockID = blk.BlockID
				res.ProtectedForeground = fgLabel
				return res, nil
			}
		}
	}

	if opts.DryRun {
		res.Action = "dry_run"
		return res, nil
	}

	if err := client.CloseWindow(ctx, res.SessionID, res.WindowID); err != nil && !isRexResourceNotFound(err) {
		return res, err
	}

	if opts.KeepEmptySession {
		res.Action = "closed_window"
		return res, nil
	}

	after, err := client.InspectSession(ctx, res.SessionID)
	if err != nil {
		if isRexResourceNotFound(err) {
			res.Action = "closed_window_and_session"
			return res, nil
		}
		return res, err
	}
	if len(after.Windows) == 0 {
		remainingBlocks, bErr := client.ListSessionBlockIDs(ctx, res.SessionID)
		if bErr != nil {
			if isRexResourceNotFound(bErr) {
				res.Action = "closed_window_and_session"
				return res, nil
			}
			return res, bErr
		}
		if len(remainingBlocks) == 0 {
			if err := client.KillSession(ctx, res.SessionID); err != nil && !isRexResourceNotFound(err) {
				return res, err
			}
			res.Action = "closed_window_and_session"
			return res, nil
		}
	}

	res.Action = "closed_window"
	return res, nil
}

// Status reports read-only Git worktree resolution and matching Rex session/window state.
func Status(ctx context.Context, client *RexClient, wt WorktreeInfo) (StatusResult, error) {
	res := StatusResult{Worktree: wt}
	sessions, err := client.ListSessions(ctx)
	if err != nil {
		if !client.Autostart && client.isServerUnavailable(err) {
			res.ServerRunning = false
			res.ServerError = err.Error()
			return res, nil
		}
		return res, err
	}
	res.ServerRunning = true

	resolved, err := resolveRepoTarget(ctx, client, sessions, wt)
	if err != nil {
		return res, err
	}
	if resolved.matchedSession == nil {
		return res, nil
	}
	res.SessionID = resolved.matchedSession.SessionID
	res.SessionLabel = resolved.matchedSession.Label
	if resolved.matchedWindow == nil {
		return res, nil
	}

	win := resolved.matchedWindow
	res.WindowID = win.WindowID
	res.WindowLabel = win.Label

	entries, err := inspectWindowBlocks(ctx, client, res.SessionID, *win, resolved.procCache)
	if err != nil {
		return res, err
	}
	res.Blocks = entries
	return res, nil
}

type repoTargetResolution struct {
	matchedSession  *SessionSummary
	matchedWindow   *WindowView
	cwdVerified     bool // an observed pane CWD, not only the label, ties matchedWindow to the worktree
	newSessionLabel string
	procCache       map[string]BlockProcess
}

func resolveRepoTarget(ctx context.Context, client *RexClient, sessions []SessionSummary, wt WorktreeInfo) (repoTargetResolution, error) {
	candidateLabels := wt.CandidateSessionLabels()
	takenLabels := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		takenLabels[s.Label] = true
	}

	newLabel := candidateLabels[len(candidateLabels)-1]
	for _, lbl := range candidateLabels {
		if !takenLabels[lbl] {
			newLabel = lbl
			break
		}
	}

	checkouts := sync.OnceValues(func() ([]checkout, error) {
		if wt.CommonDir == "" {
			return nil, nil
		}
		return listCheckouts(ctx, client.Runner, wt.Root)
	})

	fallback := repoTargetResolution{newSessionLabel: newLabel}
	var probeErr error
	for _, session := range sessions {
		if !slices.Contains(candidateLabels, session.Label) {
			continue
		}
		view, err := client.InspectSession(ctx, session.SessionID)
		if err != nil {
			if cErr := contextErr(ctx, err); cErr != nil {
				return repoTargetResolution{}, cErr
			}
			if isRexResourceNotFound(err) {
				continue
			}
			return repoTargetResolution{}, err
		}

		candidate, err := inspectCandidateSession(ctx, client, view, wt, checkouts)
		if err != nil {
			return repoTargetResolution{}, err
		}
		if probeErr == nil {
			probeErr = candidate.probeErr
		}
		if !candidate.sameRepo {
			continue
		}
		found := repoTargetResolution{
			matchedSession:  &session,
			matchedWindow:   candidate.window,
			cwdVerified:     candidate.cwdVerified,
			newSessionLabel: newLabel,
			procCache:       candidate.procCache,
		}
		if found.cwdVerified {
			return found, nil
		}
		if fallback.matchedSession == nil || (fallback.matchedWindow == nil && found.matchedWindow != nil) {
			fallback = found
		}
	}

	// Without a verified tab, an unreadable pane could be the one being looked for.
	if probeErr != nil {
		return repoTargetResolution{}, probeErr
	}
	return fallback, nil
}

type candidateSession struct {
	window      *WindowView
	cwdVerified bool
	sameRepo    bool
	procCache   map[string]BlockProcess
	probeErr    error // first pane probe failure; the absence of a match proves nothing while set
}

func inspectCandidateSession(
	ctx context.Context,
	client *RexClient,
	view SessionView,
	wt WorktreeInfo,
	checkouts func() ([]checkout, error),
) (candidateSession, error) {
	res := candidateSession{sameRepo: true, procCache: make(map[string]BlockProcess)}
	probed := make(map[string]bool)

	probeBlocks := func(blockIDs ...string) error {
		pending := make([]string, 0, len(blockIDs))
		for _, bid := range blockIDs {
			if bid != "" && !probed[bid] {
				probed[bid] = true
				pending = append(pending, bid)
			}
		}
		if len(pending) == 0 {
			return ctx.Err()
		}
		procs, errs, err := fetchBlockProcesses(ctx, client, view.SessionID, pending)
		if err != nil {
			return err
		}
		for idx, bid := range pending {
			if errs[idx] == nil {
				res.procCache[bid] = procs[idx]
			} else if res.probeErr == nil && !isRexResourceNotFound(errs[idx]) {
				res.probeErr = errs[idx]
			}
		}
		return nil
	}
	hasPaneInRoot := func(w WindowView) bool {
		return slices.ContainsFunc(windowCWDs(w, res.procCache), func(cwd string) bool {
			return pathWithinRoot(cwd, wt.Root)
		})
	}
	verified := func(w *WindowView) (candidateSession, error) {
		res.window, res.cwdVerified = w, true
		return res, nil
	}

	var primaryIDs, allIDs []string
	for _, w := range view.Windows {
		primaryIDs = append(primaryIDs, firstTerminalBlockID(w))
		allIDs = append(allIDs, terminalBlockIDs(w)...)
	}

	// Pass 1: Verify windows whose tab label matches wt.WindowLabel.
	var unverifiedLabelWin *WindowView
	for i := range view.Windows {
		w := &view.Windows[i]
		if w.Label != wt.WindowLabel {
			continue
		}
		for _, stage := range [][]string{{firstTerminalBlockID(*w)}, terminalBlockIDs(*w)} {
			if err := probeBlocks(stage...); err != nil {
				return candidateSession{}, err
			}
			if hasPaneInRoot(*w) {
				return verified(w)
			}
		}
		if unverifiedLabelWin != nil {
			continue
		}
		// The label still identifies the tab when its CWD is unreadable or outside every checkout.
		if len(windowCWDs(*w, res.procCache)) == 0 {
			unverifiedLabelWin = w
			continue
		}
		known, err := checkouts()
		if err != nil {
			return candidateSession{}, err
		}
		if len(known) > 0 && !claimedByOtherCheckout(*w, res.procCache, wt.Root, known) {
			unverifiedLabelWin = w
		}
	}

	// Pass 2: Match by CWD alone, since a branch can be switched or renamed after its tab was labelled.
	// A shell can also be visiting from another checkout's tab, so skip windows another checkout claims.
	for _, stage := range [][]string{primaryIDs, allIDs} {
		if err := probeBlocks(stage...); err != nil {
			return candidateSession{}, err
		}
		for i := range view.Windows {
			w := &view.Windows[i]
			if !hasPaneInRoot(*w) {
				continue
			}
			if err := probeBlocks(terminalBlockIDs(*w)...); err != nil {
				return candidateSession{}, err
			}
			known, err := checkouts()
			if err != nil {
				return candidateSession{}, err
			}
			if !claimedByOtherCheckout(*w, res.procCache, wt.Root, known) {
				return verified(w)
			}
		}
	}

	res.window = unverifiedLabelWin
	if wt.CommonDir == "" || client.Server != "" {
		return res, nil
	}

	// Pass 3: Reject the session if it belongs to a different repository with the same basename.
	known, err := checkouts()
	if err != nil {
		return candidateSession{}, err
	}
	rival, err := hasRivalRepoPane(ctx, client.Runner, view, res.procCache, wt, known)
	if err != nil {
		return candidateSession{}, err
	}
	if rival {
		res.window, res.sameRepo = nil, false
	}
	return res, nil
}

// claimedByOtherCheckout reports whether w carries another checkout's label or has a pane inside one.
func claimedByOtherCheckout(w WindowView, procCache map[string]BlockProcess, root string, checkouts []checkout) bool {
	for _, c := range checkouts {
		if c.root != root && c.ownsLabel(w.Label) {
			return true
		}
	}
	return slices.ContainsFunc(windowCWDs(w, procCache), func(cwd string) bool {
		owner := checkoutContaining(checkouts, cwd)
		return owner != "" && owner != root
	})
}

// hasRivalRepoPane reports whether any pane sits in a different repository that would itself use this
// session's label. A pane visiting an unrelated repository says nothing about who owns the session.
func hasRivalRepoPane(
	ctx context.Context,
	runner Runner,
	view SessionView,
	procCache map[string]BlockProcess,
	wt WorktreeInfo,
	checkouts []checkout,
) (bool, error) {
	wantCommon := canonicalPath(wt.CommonDir)
	seen := make(map[string]bool)
	for _, w := range view.Windows {
		for _, raw := range windowCWDs(w, procCache) {
			cwd := canonicalPath(raw)
			if seen[cwd] || checkoutContaining(checkouts, cwd) != "" {
				continue
			}
			seen[cwd] = true
			common, err := ResolveCommonDir(ctx, runner, cwd)
			if cErr := contextErr(ctx, err); cErr != nil {
				return false, cErr
			}
			if err != nil || common == wantCommon {
				continue // outside any repository, or inside this one
			}
			other := WorktreeInfo{CommonDir: common, ProjectName: deriveProjectName(common, cwd)}
			if slices.Contains(other.CandidateSessionLabels(), view.Label) {
				return true, nil
			}
		}
	}
	return false, nil
}

// fetchBlockProcesses probes blockIDs with bounded concurrency and returns one error slot per block.
func fetchBlockProcesses(
	ctx context.Context,
	client *RexClient,
	sessionID string,
	blockIDs []string,
) ([]BlockProcess, []error, error) {
	results := make([]BlockProcess, len(blockIDs))
	errs := make([]error, len(blockIDs))
	sem := make(chan struct{}, maxBlockProbeConcurrency)

	var wg sync.WaitGroup
	for i, blockID := range blockIDs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			results[i], errs[i] = client.GetBlockProcess(ctx, sessionID, blockID)
		}()
	}
	wg.Wait()

	for _, err := range errs {
		if cErr := contextErr(ctx, err); cErr != nil {
			return nil, nil, cErr
		}
	}
	return results, errs, nil
}

func inspectWindowBlocks(
	ctx context.Context,
	client *RexClient,
	sessionID string,
	win WindowView,
	procCache map[string]BlockProcess,
) ([]BlockStatusEntry, error) {
	blks := terminalBlocks(win)
	if len(blks) == 0 {
		return nil, ctx.Err()
	}

	entries := make([]BlockStatusEntry, len(blks))
	errs := make([]error, len(blks))
	sem := make(chan struct{}, maxBlockProbeConcurrency)

	var wg sync.WaitGroup
	for idx, blk := range blks {
		cachedProc, hasCachedProc := procCache[blk.BlockID]
		wg.Add(1)
		go func(i int, blockID string, cached BlockProcess, hasCached bool) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()

			entry := BlockStatusEntry{BlockID: blockID}
			modes, mErr := client.GetBlockModes(ctx, sessionID, blockID)
			if mErr != nil {
				if cErr := contextErr(ctx, mErr); cErr != nil {
					errs[i] = cErr
					return
				}
			} else {
				entry.Screen = modes.Screen
			}

			proc := cached
			var pErr error
			if !hasCached {
				proc, pErr = client.GetBlockProcess(ctx, sessionID, blockID)
			}
			if pErr != nil {
				if cErr := contextErr(ctx, pErr); cErr != nil {
					errs[i] = cErr
					return
				}
			} else {
				if proc.Foreground != nil {
					entry.Foreground = proc.Foreground.Name
					entry.CWD = proc.Foreground.CWD
				} else if proc.Child != nil {
					entry.Foreground = proc.Child.Name
					entry.CWD = proc.Child.CWD
				}
			}
			entries[i] = entry
		}(idx, blk.BlockID, cachedProc, hasCachedProc)
	}
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	if cErr := ctx.Err(); cErr != nil {
		return nil, cErr
	}
	return entries, nil
}

func contextErr(ctx context.Context, err error) error {
	if cErr := ctx.Err(); cErr != nil {
		return cErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

func terminalBlocks(w WindowView) []BlockView {
	var blocks []BlockView
	for _, layer := range w.Layers {
		for _, blk := range layer.Blocks {
			if blk.BlockID == "" {
				continue
			}
			if blk.CreatorName == "" || blk.CreatorName == terminalCreatorName {
				blocks = append(blocks, blk)
			}
		}
	}
	return blocks
}

func terminalBlockIDs(w WindowView) []string {
	blocks := terminalBlocks(w)
	ids := make([]string, len(blocks))
	for i, blk := range blocks {
		ids[i] = blk.BlockID
	}
	return ids
}

func firstTerminalBlockID(w WindowView) string {
	blocks := terminalBlocks(w)
	if w.FocusedBlockID != "" {
		for _, blk := range blocks {
			if blk.BlockID == w.FocusedBlockID {
				return w.FocusedBlockID
			}
		}
	}
	if len(blocks) > 0 {
		return blocks[0].BlockID
	}
	return ""
}

func windowCWDs(w WindowView, procCache map[string]BlockProcess) []string {
	var cwds []string
	for _, blk := range terminalBlocks(w) {
		if proc, ok := procCache[blk.BlockID]; ok {
			cwds = append(cwds, processCWDs(proc)...)
		}
	}
	return cwds
}

func processCWDs(proc BlockProcess) []string {
	cwds := make([]string, 0, 2)
	if proc.Foreground != nil && proc.Foreground.CWD != "" {
		cwds = append(cwds, proc.Foreground.CWD)
	}
	if proc.Child != nil && proc.Child.CWD != "" {
		cwds = append(cwds, proc.Child.CWD)
	}
	return cwds
}

func pathWithinRoot(candidate, root string) bool {
	c := canonicalPath(candidate)
	r := canonicalPath(root)
	if c == r {
		return true
	}
	return strings.HasPrefix(c, r+string(filepath.Separator))
}

func busyForegroundProcess(proc BlockProcess, allowlist []string) (string, bool) {
	if proc.Foreground == nil {
		// Rex omits a foreground process it cannot read, so only a recorded exit proves the pane idle.
		if proc.Child == nil && proc.LastExit != nil {
			return "", false
		}
		return unknownForeground, true
	}
	if isIdleRootShell(proc) {
		return "", false
	}
	if isAllowedForeground(*proc.Foreground, allowlist) {
		return "", false
	}
	return foregroundLabel(*proc.Foreground), true
}

func isIdleRootShell(proc BlockProcess) bool {
	fg := *proc.Foreground
	if strings.TrimSpace(fg.Script) != "" {
		return false
	}
	isShell := isKnownShellName(baseProcName(fg.Name)) ||
		isKnownShellName(strings.ToLower(rawCleanArgv0Base(fg.Argv0))) ||
		isKnownShellName(baseProcName(fg.Path))
	if !isShell {
		return false
	}
	if proc.Child == nil {
		return false
	}
	if fg.PID == proc.Child.PID {
		return true
	}
	// Rex omits ancestors when the chain is too deep or has an exited member, so an empty list may hide a
	// nested shell.
	return isLoginProcess(*proc.Child) && len(proc.Ancestors) == 1 && proc.Ancestors[0].PID == proc.Child.PID
}

func isAllowedForeground(fg ProcEntry, allowlist []string) bool {
	if len(allowlist) == 0 {
		return false
	}
	candidates := [5]string{
		baseProcName(fg.Script),
		strings.ToLower(rawCleanArgv0Base(fg.Argv0)),
		baseProcName(fg.InvokedPath),
		baseProcName(fg.Name),
		baseProcName(fg.Path),
	}
	for _, rawAllowed := range allowlist {
		allowed := baseProcName(rawAllowed)
		if allowed == "" {
			continue
		}
		for _, cand := range candidates {
			if cand != "" && cand == allowed {
				return true
			}
		}
	}
	return false
}

func foregroundLabel(fg ProcEntry) string {
	if s := strings.TrimSpace(fg.Script); s != "" {
		if b := filepath.Base(s); b != "" && b != "." && b != "/" {
			return b
		}
	}
	if b := rawCleanArgv0Base(fg.Argv0); b != "" {
		return b
	}
	if n := strings.TrimSpace(fg.Name); n != "" {
		return n
	}
	return baseProcName(fg.Path)
}

func rawCleanArgv0Base(argv0 string) string {
	trimmed := strings.TrimSpace(argv0)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t:") {
		return ""
	}
	b := filepath.Base(trimmed)
	if b == "." || b == "/" {
		return ""
	}
	return strings.TrimLeft(b, "-")
}

func baseProcName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	b := filepath.Base(trimmed)
	if b == "." || b == "/" {
		return ""
	}
	b = strings.TrimLeft(b, "-")
	return strings.TrimSuffix(strings.ToLower(b), ".exe")
}

func isLoginProcess(p ProcEntry) bool {
	return baseProcName(p.Name) == "login" || baseProcName(p.Path) == "login"
}

func isKnownShellName(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "fish", "dash", "ash", "ksh", "mksh", "oksh", "pdksh",
		"csh", "tcsh", "nu", "nushell", "elvish", "xonsh", "yash", "osh", "oil",
		"pwsh", "powershell":
		return true
	default:
		return false
	}
}

// RunSelfTest executes an in-memory smoke check of Open + Safe Settle + LIFO teardown with zero external side effects.
func RunSelfTest() error {
	ctx := context.Background()
	r := &selfTestRunner{screen: "alternate", fgName: "nvim", fgPID: 102}
	openClient := &RexClient{Runner: r, Autostart: true}
	settleClient := &RexClient{Runner: r, Autostart: false}

	wt := WorktreeInfo{
		Root:             "/tmp/t3-rex-selftest/wt-1",
		ProjectName:      "selftest-repo",
		Branch:           "feat/self-test",
		WindowLabel:      "feat/self-test",
		IsLinkedWorktree: true,
	}

	openRes, err := Open(ctx, openClient, wt, OpenOptions{Layout: LayoutSingle})
	if err != nil {
		return fmt.Errorf("self-test open: %w", err)
	}
	if openRes.Action != "created_session" || openRes.SessionID == "" || openRes.WindowID == "" {
		return fmt.Errorf("self-test open unexpected result: %+v", openRes)
	}

	reopenRes, err := Open(ctx, openClient, wt, OpenOptions{Layout: LayoutSingle})
	if err != nil {
		return fmt.Errorf("self-test reopen: %w", err)
	}
	if reopenRes.Action != "focused_window" {
		return fmt.Errorf("self-test reopen action = %q, want focused_window", reopenRes.Action)
	}

	skipRes, err := Settle(ctx, settleClient, wt, SettleOptions{})
	if err != nil {
		return fmt.Errorf("self-test alternate-screen guard: %w", err)
	}
	if skipRes.Action != "skipped_alternate_screen" {
		return fmt.Errorf("self-test alternate-screen guard action = %q, want skipped_alternate_screen", skipRes.Action)
	}

	r.screen = "primary"
	r.fgName = "agy"
	r.fgPID = 102
	busyRes, err := Settle(ctx, settleClient, wt, SettleOptions{})
	if err != nil {
		return fmt.Errorf("self-test busy-foreground guard: %w", err)
	}
	if busyRes.Action != "skipped_busy_foreground" || busyRes.ProtectedForeground != "agy" {
		return fmt.Errorf("self-test busy-foreground guard = %+v, want skipped_busy_foreground agy", busyRes)
	}

	allowRes, err := Settle(ctx, settleClient, wt, SettleOptions{AllowForeground: []string{"agy"}, DryRun: true})
	if err != nil {
		return fmt.Errorf("self-test allow-foreground override: %w", err)
	}
	if allowRes.Action != "dry_run" {
		return fmt.Errorf("self-test allow-foreground action = %q, want dry_run", allowRes.Action)
	}

	r.fgName = "zsh"
	r.fgPID = 101
	closeRes, err := Settle(ctx, settleClient, wt, SettleOptions{})
	if err != nil {
		return fmt.Errorf("self-test settle: %w", err)
	}
	if closeRes.Action != "closed_window_and_session" {
		return fmt.Errorf("self-test settle action = %q, want closed_window_and_session", closeRes.Action)
	}
	if r.sessionOpen {
		return errors.New("self-test session not destroyed after closing last window")
	}
	return nil
}

type selfTestRunner struct {
	sessionOpen bool
	windowOpen  bool
	screen      string
	fgName      string
	fgPID       int
}

func (s *selfTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "rex" {
		return nil, fmt.Errorf("unexpected executable %q", name)
	}
	rest := args
	for len(rest) > 0 {
		switch rest[0] {
		case "--autostart=false":
			rest = rest[1:]
		case "-S", "-C", "--timeout":
			rest = rest[2:]
		default:
			goto handle
		}
	}
handle:
	switch rest[0] {
	case "ls":
		sessions := []SessionSummary{}
		if s.sessionOpen {
			sessions = append(sessions, SessionSummary{SessionID: "session:self", Label: "selftest-repo"})
		}
		return json.Marshal(map[string]any{"sessions": sessions})
	case "new":
		s.sessionOpen = true
		s.windowOpen = true
		return json.Marshal(map[string]any{
			"session_id": "session:self",
			"initial_windows": []map[string]any{
				{"window_id": "window:self", "block_ids": []string{"block:self"}, "revision": 1},
			},
		})
	case "session":
		wins := []WindowView{}
		if s.windowOpen {
			wins = append(wins, WindowView{
				WindowID:       "window:self",
				Label:          "feat/self-test",
				FocusedBlockID: "block:self",
				Layers: []LayerView{{
					LayerID: "layer:self",
					Kind:    "tiled",
					Blocks:  []BlockView{{BlockID: "block:self", CreatorName: terminalCreatorName}},
				}},
			})
		}
		return json.Marshal(SessionView{SessionID: "session:self", Label: "selftest-repo", Revision: 2, Windows: wins})
	case "window":
		if len(rest) >= 2 && rest[1] == "close" {
			s.windowOpen = false
		}
		return []byte("{}"), nil
	case "block":
		if len(rest) >= 2 && rest[1] == "ls" {
			if s.windowOpen {
				return []byte("block:self\n"), nil
			}
			return []byte(""), nil
		}
		if len(rest) > 0 && rest[len(rest)-1] == "process" {
			return json.Marshal(BlockProcess{
				Child: &ProcEntry{
					PID:  101,
					Name: "zsh",
					CWD:  "/tmp/t3-rex-selftest/wt-1",
				},
				Foreground: &ProcEntry{
					PID:  s.fgPID,
					Name: s.fgName,
					CWD:  "/tmp/t3-rex-selftest/wt-1",
				},
			})
		}
		return json.Marshal(BlockModes{Screen: s.screen})
	case "kill":
		s.sessionOpen = false
		return []byte(""), nil
	case "client":
		return []byte("client:self\n"), nil
	case "actions":
		return json.Marshal(map[string]any{
			"actions": []map[string]any{{"name": "session.select"}},
		})
	case "do":
		return []byte("null"), nil
	default:
		return nil, fmt.Errorf("unhandled self-test command: %v", rest)
	}
}
