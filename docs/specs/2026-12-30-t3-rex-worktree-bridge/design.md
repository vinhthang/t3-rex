# Design: Baseline specification for t3-rex worktree lifecycle bridge and provisioning kit

Sources: [spec.md](./spec.md), [decisions.md](./decisions.md)

## Components

| Requirement / AC | Path and symbol | Responsibility / change |
| --- | --- | --- |
| REQ-001 / AC-001-1, AC-001-2 | `internal/bridge/git.go::ResolveWorktree`, `internal/bridge/git.go::CandidateSessionLabels`, `internal/bridge/git.go::ResolveCommonDir` | Resolve canonical worktree coordinates via `git rev-parse`, distinguish linked worktrees, and emit deterministic tab and candidate session labels. |
| REQ-002 / AC-002-1, AC-002-2 | `internal/bridge/lifecycle.go::Open`, `internal/bridge/rex.go::RexClient`, `internal/bridge/lifecycle_test.go` | Idempotently create or focus project session and worktree tab, apply 70/30 right split on creation, and focus capable GUI clients. |
| REQ-003 / AC-003-1, AC-003-2 | `internal/bridge/lifecycle.go::Settle`, `internal/bridge/lifecycle.go::ParseProcessAllowlist`, `internal/bridge/lifecycle_test.go` | Enforce zero-autostart CWD-verified tab matching, main/TUI/foreground guards, and LIFO empty-session cleanup. |
| REQ-004 / AC-004-1, AC-004-2 | `cmd/t3-rex/main.go::runWithRunner`, `cmd/t3-rex/main_test.go`, `internal/bridge/lifecycle.go::Status`, `internal/bridge/lifecycle.go::RunSelfTest`, `internal/bridge/git.go::ExecRunner`, `go.mod` | Provide `status`, `--self-test`, `--json`, fallback `PATH` resolution, and deterministic CLI exit codes (`0`/`1`/`2`). |
| REQ-005 / AC-005-1, AC-005-2 | `internal/bridge/uek.go::TrimElfNotesForUEK`, `internal/bridge/uek.go::PatchELFForUEK`, `internal/bridge/uek_test.go` | Trim oversized ELF64 `PT_NOTE` `p_filesz` (`<= 4 MiB`) preserving `p_memsz` via atomic symlink-safe inode replacement. |
| REQ-006 / AC-006-1, AC-006-2 | `hub/bootstrap-linux-hub.sh`, `hub/service.env.example`, `macos/t3-hub-tunnel.sh`, `scripts/build-dist.sh`, `templates/t3.json`, `.github/workflows/ci.yml`, `README.md`, `.gitignore` | Provision Linux WireGuard hub and macOS launchd tunnel safely, cross-compile static binaries, wire T3 hooks, and automate CI. |

## Interfaces and flow

- Subprocess seam: `bridge.Runner.Run(ctx, name, args...) ([]byte, error)` implemented by `ExecRunner` (augmented fallback `PATH`) in production and `fakeRexRunner` / `stubCLIRunner` / `selfTestRunner` in tests.
- Rex RPC client: `bridge.RexClient` wraps `rex` 1.0.1 (`ls`, `new`, `session inspect`, `window new/focus/close`, `split`, `block ls/call modes|process`, `kill`, `client ls`, `-C actions`, `-C do session.select`) with `--autostart=false` on read/settle paths and `--timeout 2s` on client probes.
- Concurrency bound: `fetchBlockProcesses` and `inspectWindowBlocks` bound parallel `rex block call` fan-out via a semaphore of size `maxBlockProbeConcurrency = 4` and propagate `ctx.Err()` immediately.

### Stateful lifecycle invariants

- INV-1: Worktree root containment (`pathWithinRoot(cwd, wt.Root)`) governs tab matching; a stale branch label belonging to another worktree root never matches for `Open` focus or `Settle` closure.
- INV-2: Distinct repositories sharing a basename (`org-a/api` vs `org-b/api`) never share a Rex session when local `git rev-parse --git-common-dir` proves distinct canonical `CommonDir` paths.
- INV-3: `status` and `settle` run with `--autostart=false` and never boot a stopped local Rex server; without `--force`, `Settle` checks main-checkout, `alternate`-screen, and busy-foreground guards before `CloseWindow`, and invokes `KillSession` only when `len(after.Windows) == 0` and `len(ListSessionBlockIDs) == 0`.
- INV-4: `PatchELFForUEK` resolves symlinks and swaps a synced sibling temporary inode (`Chmod` + `Sync` + `Close` + `Rename`) rather than mutating executables in place, and re-running on an already-compliant binary is a zero-churn no-op.
- INV-5: `Settle` closes a tab only when an observed pane CWD is inside `wt.Root`; `--force` does not waive this. A match by CWD alone is rejected when another checkout from `git worktree list` owns the tab's label or contains one of its panes. A pane probe error is returned unless a verified tab was found.
- INV-6: A pane counts as idle only on positive evidence: a root shell in the foreground (under `login`, proven by `ancestors`), or a recorded `last_exit` with no live child. An unreadable foreground is reported as `unknown` and protected.
- INV-7: For one repository on one host, `open` and `settle` (without `--dry-run`) never interleave; both hold `lockRepo` from the first Rex call through the last create or kill, bounded by `--timeout`.

### State × Event transition matrix

| Current state | Event | Next state | Observable effect |
| --- | --- | --- | --- |
| `NoSession` | `open` (`!dryRun`) | `Session+Tab` | `CreateSession` (`created_session`), optional `SplitRight`, best-effort client focus |
| `SessionWithoutTab` | `open` (`!dryRun`) | `Session+NewTab` | `CreateWindow` (`created_window`), optional `SplitRight`, best-effort client focus |
| `SessionWithTab` | `open` (duplicate / re-open) | `SessionWithTab` | `FocusWindow` (`focused_window`), zero extra splits, best-effort client focus |
| `Any` | `open --dry-run` | `Unchanged` | Read-only inspection only (`dry_run`), zero mutating RPCs |
| `SessionWithTab` | `settle` (main checkout / `alternate` / busy fg, `!force`) | `SessionWithTab` | `skipped_main_checkout` / `skipped_alternate_screen` / `skipped_busy_foreground`, exit `0` |
| `SessionWithTab` | `settle` (idle or `--force`, sibling tabs or detached blocks exist) | `SessionWithoutTab` | `CloseWindow` (`closed_window`), session preserved |
| `SessionWithLastTab` | `settle` (idle or `--force`, 0 detached blocks) | `NoSession` | `CloseWindow` then `KillSession` (`closed_window_and_session`; concurrent `session_not_found` treated as idempotent success) |
| `Any` | `open` while `settle` holds the repository lock (or the reverse) | Decided after the first finishes | The second waits, then acts on fresh state; exit `1` if `--timeout` expires first |
| `SessionWithTab` | `open` after a branch switch, or after its shells left every checkout | `SessionWithTab` | `FocusWindow` on the existing tab |
| `SessionWithTab` | `settle` with a label match but no pane inside `wt.Root` | `SessionWithTab` | `not_found`, tab kept |
| `Any` | process crash while holding the lock | `Unchanged` | The kernel releases the `flock`; the next command re-inspects live state |
| `StoppedLocalServer` | `open --dry-run` | `StoppedLocalServer` | `dry_run` with a warning, zero autostart |
| `StoppedLocalServer` | `settle` / `status` | `StoppedLocalServer` | `not_found` / `ServerRunning=false`, exit `0`, zero autostart |

## Boundaries and recovery

- Non-Git directories fail fast with `ErrNotGitRepo` before any Rex invocation (`REQ-001`).
- Duplicate session labels from concurrent cold starts are scanned across all matching candidate sessions (`REQ-002`, `REQ-003`).
- Remote `--server` SSH failures and `context.Canceled` / `context.DeadlineExceeded` propagate as non-zero errors rather than masquerading as `not_found` (`REQ-003`).
- Invalid CLI subcommands, `--layout` values, or unexpected positional arguments exit `2` with usage diagnostics on `stderr` (`REQ-004`).
- Non-ELF64 inputs, truncated program header tables, or leading notes `> 4 MiB` abort `PatchELFForUEK` before writing or renaming temp files, cleaning up partial temp files on error (`REQ-005`).
- `bootstrap-linux-hub.sh` defaults to `--dry-run`, rejects root execution, invalid IPv4/ports, or non-Linux `--apply`, and writes `~/.t3/service.env` (`0600`) and systemd drop-in atomically via `mktemp` + `mv`; `t3-hub-tunnel.sh` validates ports/labels/SSH aliases and runs `plutil -lint` before `launchctl bootstrap` (`REQ-006`).
- A session is rejected as foreign only when a pane sits in a different repository that would itself use the session's label; a pane visiting an unrelated repository is not evidence (`REQ-002`).
- `ExecRunner` sets `WaitDelay`, so a descendant holding the output pipes delays a return by at most one second past the deadline (`REQ-004`).

## Dependencies and unresolved design work

None.
