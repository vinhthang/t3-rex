package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const terminalCreatorName = "com.superlogical.terminal"

// RexClient wraps Rex 1.0.1 (API revision 31) CLI RPC commands.
type RexClient struct {
	Runner    Runner
	Server    string // optional -S <host>
	Autostart bool
}

// SessionSummary matches items returned by `rex ls --short=false --json`.
type SessionSummary struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

// SessionView matches `rex session inspect <sid> --json` (API rev 31 session.view).
type SessionView struct {
	SessionID      string       `json:"session_id"`
	Label          string       `json:"label"`
	ActiveWindowID string       `json:"active_window_id,omitempty"`
	Revision       int64        `json:"revision"`
	Windows        []WindowView `json:"windows"`
}

// WindowView describes one tab in SessionView.
type WindowView struct {
	WindowID       string      `json:"window_id"`
	Label          string      `json:"label"`
	FocusedBlockID string      `json:"focused_block_id,omitempty"`
	Layers         []LayerView `json:"layers"`
}

// LayerView describes a tiled or floating layer inside a window.
type LayerView struct {
	LayerID string      `json:"layer_id"`
	Kind    string      `json:"kind"`
	Blocks  []BlockView `json:"blocks"`
}

// BlockView describes one block inside a window layer.
type BlockView struct {
	BlockID     string `json:"block_id"`
	CreatorName string `json:"creator_name"`
	Flavor      string `json:"flavor"`
	Label       string `json:"label"`
}

// CreateSessionResult captures IDs returned by `rex new ... --json`.
type CreateSessionResult struct {
	SessionID      string
	WindowID       string
	PrimaryBlockID string
}

// CreateWindowResult captures IDs returned by `rex window new ... --json`.
type CreateWindowResult struct {
	WindowID       string
	PrimaryBlockID string
}

// BlockModes matches `rex block call -s <sid> -b <bid> modes`.
type BlockModes struct {
	Screen string `json:"screen"`
}

// ProcEntry matches `child`, `foreground`, and `ancestors` objects in `com.superlogical.terminal.process`.
type ProcEntry struct {
	PID         int    `json:"pid"`
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	InvokedPath string `json:"invoked_path,omitempty"`
	Argv0       string `json:"argv0,omitempty"`
	Script      string `json:"script,omitempty"`
	CWD         string `json:"cwd,omitempty"`
}

// BlockProcess matches `rex block call -s <sid> -b <bid> process`.
type BlockProcess struct {
	Child      *ProcEntry  `json:"child,omitempty"`
	Foreground *ProcEntry  `json:"foreground,omitempty"`
	Ancestors  []ProcEntry `json:"ancestors,omitempty"`
	LastExit   *ProcExit   `json:"last_exit,omitempty"`
}

// ProcExit is set once the terminal's program has exited, as in a pane kept open afterwards.
type ProcExit struct {
	ExitCode int `json:"exit_code"`
}

func (c *RexClient) run(ctx context.Context, extraGlobal []string, cmdArgs ...string) ([]byte, error) {
	args := make([]string, 0, len(extraGlobal)+len(cmdArgs)+4)
	if !c.Autostart {
		args = append(args, "--autostart=false")
	}
	if c.Server != "" {
		args = append(args, "-S", c.Server)
	}
	args = append(args, extraGlobal...)
	args = append(args, cmdArgs...)
	return c.Runner.Run(ctx, "rex", args...)
}

// ListSessions enumerates all sessions on the target Rex server.
func (c *RexClient) ListSessions(ctx context.Context) ([]SessionSummary, error) {
	out, err := c.run(ctx, nil, "ls", "--short=false", "--json")
	if err != nil {
		return nil, fmt.Errorf("rex ls: %w", err)
	}
	var resp struct {
		Sessions []SessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("decode rex ls response: %w", err)
	}
	return resp.Sessions, nil
}

// InspectSession fetches a full session.view snapshot including windows and blocks.
func (c *RexClient) InspectSession(ctx context.Context, sessionID string) (SessionView, error) {
	out, err := c.run(ctx, nil, "session", "inspect", sessionID, "--json")
	if err != nil {
		return SessionView{}, fmt.Errorf("rex session inspect %s: %w", sessionID, err)
	}
	var view SessionView
	if err := json.Unmarshal(out, &view); err != nil {
		return SessionView{}, fmt.Errorf("decode session inspect response: %w", err)
	}
	return view, nil
}

// CreateSession atomically creates a project session with its first labeled worktree window.
func (c *RexClient) CreateSession(ctx context.Context, projectLabel, cwd, windowLabel string) (CreateSessionResult, error) {
	out, err := c.run(ctx, nil,
		"new", projectLabel,
		"-c", cwd,
		"--window", windowLabel,
		"--env", "T3_REX_WORKTREE="+cwd,
		"--json",
	)
	if err != nil {
		return CreateSessionResult{}, fmt.Errorf("rex new %s: %w", projectLabel, err)
	}
	var resp struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return CreateSessionResult{}, fmt.Errorf("decode rex new response: %w", err)
	}
	if resp.SessionID == "" {
		return CreateSessionResult{}, fmt.Errorf("rex new returned empty session_id")
	}
	res := CreateSessionResult{SessionID: resp.SessionID}
	if len(resp.InitialWindows) > 0 {
		res.WindowID = resp.InitialWindows[0].WindowID
		if len(resp.InitialWindows[0].BlockIDs) > 0 {
			res.PrimaryBlockID = resp.InitialWindows[0].BlockIDs[0]
		}
	}
	return res, nil
}

// CreateWindow creates a new worktree tab inside an existing project session.
func (c *RexClient) CreateWindow(ctx context.Context, sessionID, windowLabel, cwd string) (CreateWindowResult, error) {
	out, err := c.run(ctx, nil,
		"window", "new",
		"-s", sessionID,
		windowLabel,
		"-c", cwd,
		"--env", "T3_REX_WORKTREE="+cwd,
		"--json",
	)
	if err != nil {
		return CreateWindowResult{}, fmt.Errorf("rex window new %s: %w", windowLabel, err)
	}
	var resp struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return CreateWindowResult{}, fmt.Errorf("decode rex window new response: %w", err)
	}
	if resp.WindowID == "" {
		return CreateWindowResult{}, fmt.Errorf("rex window new returned empty window_id")
	}
	res := CreateWindowResult{WindowID: resp.WindowID}
	if len(resp.BlockIDs) > 0 {
		res.PrimaryBlockID = resp.BlockIDs[0]
	}
	return res, nil
}

// FocusWindow activates an existing window inside sessionID.
func (c *RexClient) FocusWindow(ctx context.Context, sessionID, windowID string) error {
	if _, err := c.run(ctx, nil, "window", "focus", "-s", sessionID, windowID); err != nil {
		return fmt.Errorf("rex window focus %s: %w", windowID, err)
	}
	return nil
}

// SplitRight creates a 30% right-hand interactive shell split beside anchorBlockID without stealing focus.
func (c *RexClient) SplitRight(ctx context.Context, sessionID, anchorBlockID, cwd string) (string, error) {
	out, err := c.run(ctx, nil,
		"split",
		"-s", sessionID,
		"-b", anchorBlockID,
		"--split=right",
		"--ratio", "30",
		"-c", cwd,
		"--env", "T3_REX_WORKTREE="+cwd,
		"--focus=false",
		"--json",
	)
	if err != nil {
		return "", fmt.Errorf("rex split beside %s: %w", anchorBlockID, err)
	}
	var resp struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("decode rex split response: %w", err)
	}
	if len(resp.BlockIDs) == 0 {
		return "", fmt.Errorf("rex split returned empty block_ids")
	}
	return resp.BlockIDs[0], nil
}

// GetBlockModes queries Ghostty terminal modes (including primary vs alternate screen) without waking idle panes.
func (c *RexClient) GetBlockModes(ctx context.Context, sessionID, blockID string) (BlockModes, error) {
	out, err := c.run(ctx, nil, "block", "call", "-s", sessionID, "-b", blockID, "modes")
	if err != nil {
		return BlockModes{}, fmt.Errorf("rex block call modes %s: %w", blockID, err)
	}
	var modes BlockModes
	if err := json.Unmarshal(out, &modes); err != nil {
		return BlockModes{}, fmt.Errorf("decode block modes response: %w", err)
	}
	return modes, nil
}

// GetBlockProcess inspects the foreground and child processes running in a terminal block.
func (c *RexClient) GetBlockProcess(ctx context.Context, sessionID, blockID string) (BlockProcess, error) {
	out, err := c.run(ctx, nil, "block", "call", "-s", sessionID, "-b", blockID, "process")
	if err != nil {
		return BlockProcess{}, fmt.Errorf("rex block call process %s: %w", blockID, err)
	}
	var proc BlockProcess
	if err := json.Unmarshal(out, &proc); err != nil {
		return BlockProcess{}, fmt.Errorf("decode block process response: %w", err)
	}
	return proc, nil
}

// CloseWindow closes a window and every block inside it.
func (c *RexClient) CloseWindow(ctx context.Context, sessionID, windowID string) error {
	if _, err := c.run(ctx, nil, "window", "close", "-s", sessionID, windowID); err != nil {
		return fmt.Errorf("rex window close %s: %w", windowID, err)
	}
	return nil
}

// KillSession destroys an empty session after its final worktree window closes.
func (c *RexClient) KillSession(ctx context.Context, sessionID string) error {
	if _, err := c.run(ctx, nil, "kill", sessionID); err != nil {
		return fmt.Errorf("rex kill %s: %w", sessionID, err)
	}
	return nil
}

// ListSessionBlockIDs lists every block ID in sessionID, including detached blocks outside windows.
func (c *RexClient) ListSessionBlockIDs(ctx context.Context, sessionID string) ([]string, error) {
	out, err := c.run(ctx, nil, "block", "ls", "-s", sessionID, "-q", "--short=false")
	if err != nil {
		return nil, fmt.Errorf("rex block ls %s: %w", sessionID, err)
	}
	return splitNonEmptyLines(string(out)), nil
}

// ListGUIClients lists connected non-CLI GUI clients (`Rex.app`, web clients) by full client ID.
func (c *RexClient) ListGUIClients(ctx context.Context) ([]string, error) {
	out, err := c.run(ctx, nil, "client", "ls", "-q", "--short=false")
	if err != nil {
		return nil, fmt.Errorf("rex client ls: %w", err)
	}
	return splitNonEmptyLines(string(out)), nil
}

// ClientSupportsAction checks whether clientID advertises actionName before calling `rex -C <cid> do`.
func (c *RexClient) ClientSupportsAction(ctx context.Context, clientID, actionName string) (bool, error) {
	out, err := c.run(ctx, []string{"--timeout", "2s", "-C", clientID}, "actions", "--json")
	if err != nil {
		return false, fmt.Errorf("rex -C %s actions: %w", clientID, err)
	}
	var resp struct {
		Actions []struct {
			Name string `json:"name"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, fmt.Errorf("decode client actions response: %w", err)
	}
	for _, a := range resp.Actions {
		if a.Name == actionName {
			return true, nil
		}
	}
	return false, nil
}

// SelectClientSession asks a connected GUI client to switch to sessionID and windowID.
func (c *RexClient) SelectClientSession(ctx context.Context, clientID, sessionID, windowID string) error {
	args := []string{"do", "session.select", "session_id=" + sessionID}
	if windowID != "" {
		args = append(args, "window_id="+windowID)
	}
	if _, err := c.run(ctx, []string{"--timeout", "2s", "-C", clientID}, args...); err != nil {
		return fmt.Errorf("rex -C %s do session.select: %w", clientID, err)
	}
	return nil
}

func (c *RexClient) isServerUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, exec.ErrNotFound) {
		return false
	}
	lower := strings.ToLower(err.Error())
	isLocalUnix := c.Server == "" || strings.HasPrefix(c.Server, "unix://")
	if !isLocalUnix {
		if strings.Contains(lower, "ssh:") ||
			strings.Contains(lower, "connection refused") ||
			strings.Contains(lower, "no such file or directory") ||
			strings.Contains(lower, "permission denied") ||
			strings.Contains(lower, "could not resolve") ||
			strings.Contains(lower, "timed out") {
			return false
		}
	}
	if strings.Contains(lower, "no rex server") ||
		strings.Contains(lower, "rex server is not running") ||
		strings.Contains(lower, "server is not running") {
		return true
	}
	if isLocalUnix && (strings.Contains(lower, "dial unix") || strings.Contains(lower, "server.sock")) {
		return strings.Contains(lower, "connection refused") || strings.Contains(lower, "no such file or directory")
	}
	return false
}

func isRexResourceNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "session_not_found") ||
		strings.Contains(lower, "window_not_found") ||
		strings.Contains(lower, "block_not_found") ||
		strings.Contains(lower, "not_found:") ||
		strings.Contains(lower, "no such session") ||
		strings.Contains(lower, "no such window")
}
