# Baseline specification for t3-rex worktree lifecycle bridge and provisioning kit

- Feature ID: 2026-12-30-t3-rex-worktree-bridge
- Type: new feature
- Status: In-Testing
- First entered In-Testing: 2026-12-30
- Related specifications: None

## Problem and source intent

User request (2026-12-30): "promote the t3 rex into a project in my github folder" followed by "it should have specs in the new repository, right? you can init the first commit, but no push code".

This baseline specification codifies the observable contracts of the promoted standalone `github.com/vinhthang/t3-rex` repository: a pure Go 1.24+ (`CGO_ENABLED=0`) bridge connecting T3 Code (`t3`) worktree threads to Rex Server (`rex` 1.0.1, API rev 31), an Oracle Linux UEK ELF64 `PT_NOTE` patcher for Node SEA `t3` binaries, and host provisioning/CI scripts.

## Repository grounding

- Go CLI entrypoint and flag/exit-code contract: `cmd/t3-rex/main.go`, tested in `cmd/t3-rex/main_test.go`.
- Git worktree resolution and subprocess path fallback: `internal/bridge/git.go`.
- Rex 1.0.1 CLI JSON-RPC wrapper: `internal/bridge/rex.go`.
- Worktree session/tab lifecycle (`Open`, `Settle`, `Status`, `RunSelfTest`) and foreground/TUI guards: `internal/bridge/lifecycle.go`, tested in `internal/bridge/lifecycle_test.go`.
- Oracle Linux UEK ELF64 `PT_NOTE` trimmer (`TrimElfNotesForUEK`, `PatchELFForUEK`): `internal/bridge/uek.go`, tested in `internal/bridge/uek_test.go`.
- Provisioning, packaging, repository wiring, and CI: `hub/bootstrap-linux-hub.sh`, `hub/service.env.example`, `macos/t3-hub-tunnel.sh`, `scripts/build-dist.sh`, `templates/t3.json`, `.github/workflows/ci.yml`, `README.md`, `go.mod` (`module github.com/vinhthang/t3-rex`, `go 1.24`, zero external dependencies).

## Non-goals

- Adding external Go module dependencies (`go.sum`) or CGO bindings.
- Persisting a local SQLite/JSON state database for Rex session or window mappings.
- Managing WireGuard kernel interfaces, SSH keys, or remote T3 Code repository checkouts automatically.
- Pushing commits or publishing releases to GitHub automatically.

## Requirements

### REQ-001: Git worktree topology and repository identity resolution

- Source intent: Baseline codification of `internal/bridge/git.go::ResolveWorktree`, `CandidateSessionLabels`, and `ResolveCommonDir` for the promoted `t3-rex` repository.
- Statement: WHEN `t3-rex` resolves a Git repository or linked worktree from `--cwd` (defaulting to `.`), THE bridge SHALL derive canonical project identity via `git rev-parse --git-dir --git-common-dir --show-toplevel`, classify linked worktrees (`gitDir != commonDir`) separately from main checkouts, assign a deterministic `WindowLabel` (branch name, or `wt:<dir>:<short-sha>` / `wt:<dir>` on detached `HEAD`), and produce collision-safe `CandidateSessionLabels` (`<repo>`, `<parent>/<repo>`, `<parent>/<repo>#<hash6>`).
- AC-001-1 — Success: Main checkouts, nested subdirectories, external linked worktrees, and detached-HEAD worktrees resolve to the shared repository `ProjectName`, canonical `Root`, accurate `IsLinkedWorktree`, and deterministic `WindowLabel`.
- AC-001-2 — Boundary/failure: IF `--cwd` is not inside a Git repository, THEN `ResolveWorktree` SHALL return an error matching `ErrNotGitRepo` without invoking any Rex commands.

### REQ-002: Idempotent worktree tab open, layout split, and GUI client focus

- Source intent: Baseline codification of `internal/bridge/lifecycle.go::Open`, `ParseLayout`, `internal/bridge/rex.go`, and `cmd/t3-rex/main.go::runOpen`.
- Statement: WHEN `t3-rex open` runs for a resolved worktree, THE bridge SHALL idempotently create or reuse the repository's Rex session and worktree tab (verifying terminal block CWD containment against stale branch labels and cross-repository basename collisions), create a 30% right split (`--layout split` / `T3_REX_LAYOUT=split`) only on initial tab creation, and switch connected GUI clients that advertise `session.select` unless `--no-client-focus` is set.
- AC-002-1 — Success: Cold open creates the session and initial tab (`created_session`), warm open on a new worktree adds a tab (`created_window`, plus a right split when `split` is requested), re-opening an existing tab focuses it (`focused_window`) without duplicate windows or splits, and `--dry-run` performs zero mutating Rex RPCs.
- AC-002-2 — Boundary/failure: IF a window with a matching label belongs to a different worktree root or a distinct repository shares the same basename, THEN `Open` SHALL avoid collision by creating a distinct window or disambiguated session; IF a GUI client lacks or refuses `session.select`, or `rex new` omits primary block IDs on split, THEN `Open` SHALL succeed with a non-fatal warning.

### REQ-003: Safe worktree settle guards and LIFO session teardown

- Source intent: Baseline codification of `internal/bridge/lifecycle.go::Settle`, `ParseProcessAllowlist`, and `cmd/t3-rex/main.go::runSettle`.
- Statement: WHEN `t3-rex settle` runs for a worktree, THE bridge SHALL query Rex with `--autostart=false`, locate the tab by verified CWD containment (surviving mid-thread branch renames and duplicate cold-start session labels), skip closing main checkouts, `alternate`-screen TUI panes, or active primary-screen foreground processes outside `--allow-foreground` / `T3_REX_ALLOW_FOREGROUND` unless `--force` is set, and destroy the session via `rex kill` only when zero windows and zero detached blocks remain (unless `--keep-empty-session` is set).
- AC-003-1 — Success: Idle linked worktree tabs (including idle macOS `login` shells and renamed branches matched by pane `cwd`) close cleanly (`closed_window`), destroy empty sessions with no detached blocks (`closed_window_and_session`, tolerating concurrent kill races), and honor `--allow-foreground` and `--force` overrides.
- AC-003-2 — Boundary/failure: IF the target is a main checkout, has an `alternate`-screen pane, or runs a non-allowlisted foreground process (including subshells or secondary split panes), THEN `Settle` SHALL preserve the tab and exit `0` with `skipped_main_checkout`, `skipped_alternate_screen`, or `skipped_busy_foreground`; IF a local Rex server is stopped, THEN `Settle` SHALL return `not_found` without autostarting, whereas remote `--server` SSH errors and context cancellations SHALL return non-zero errors.

### REQ-004: Read-only status inspection, embedded self-test, and CLI contract

- Source intent: Baseline codification of `internal/bridge/lifecycle.go::Status`, `RunSelfTest`, `internal/bridge/git.go::ExecRunner`, and `cmd/t3-rex/main.go`.
- Statement: THE `t3-rex` CLI SHALL provide read-only `status` inspection (`--autostart=false`), an in-memory `--self-test` verification mode, structured `--json` output across subcommands, fallback executable `PATH` resolution (`~/.local/bin`, `/opt/homebrew/bin`, `/usr/local/bin`) for stripped GUI/systemd environments, and deterministic exit codes (`0` success or safe skip, `1` operational/RPC error, `2` invalid usage/flags).
- AC-004-1 — Success: `t3-rex status --json` emits `Worktree`, `ServerRunning`, matched session/window IDs, and per-pane `Blocks` details; `t3-rex --self-test` verifies `open -> focus -> guards -> LIFO settle` in memory and exits `0`; `ExecRunner` resolves binaries under `~/.local/bin` when `PATH` omits user directories.
- AC-004-2 — Boundary/failure: IF unknown subcommands, invalid `--layout` values, or unexpected positional arguments are passed, THEN `t3-rex` SHALL write usage diagnostics to `stderr` and exit `2` without mutating state.

### REQ-005: Oracle Linux UEK ELF64 `PT_NOTE` trimmer

- Source intent: Baseline codification of `internal/bridge/uek.go::TrimElfNotesForUEK`, `PatchELFForUEK`, and `cmd/t3-rex/main.go::runPatchUEK` addressing Oracle Linux UEK's 4 MiB `MAX_FILE_NOTE_SIZE` limit for Node SEA `t3` binaries.
- Statement: WHEN `t3-rex patch-uek <elf-path>` inspects a little-endian ELF64 binary containing a `PT_NOTE` program header with `p_filesz > 4 MiB` (`UEKMaxNoteFileSize`), THE patcher SHALL trim `p_filesz` to the whole aligned ELF notes fitting within 4 MiB while preserving `p_memsz`, resolve symlinks to the underlying regular file, and atomically replace it via a synced sibling temporary inode with preserved permissions.
- AC-005-1 — Success: Oversized `PT_NOTE` headers are trimmed while preserving `p_memsz`, file mode (`0755`), symlink indirection, and open file descriptors via fresh inode rename; re-running `patch-uek` on an already-compliant binary is an idempotent no-op with zero inode churn.
- AC-005-2 — Boundary/failure: IF the input is not a valid little-endian ELF64 regular file, has an out-of-bounds program header table, or starts with a note larger than 4 MiB, THEN `patch-uek` SHALL exit `1` without replacing the target file.

### REQ-006: Hub bootstrap, macOS tunnel, static dist builder, T3 template, and CI

- Source intent: Baseline codification of `hub/bootstrap-linux-hub.sh`, `hub/service.env.example`, `macos/t3-hub-tunnel.sh`, `scripts/build-dist.sh`, `templates/t3.json`, and `.github/workflows/ci.yml` in the standalone repository.
- Statement: THE repository SHALL provide preview-by-default Linux hub provisioning (`bootstrap-linux-hub.sh` writing `0600` `~/.t3/service.env` bound to a validated WireGuard IPv4), a macOS `launchd` SSH tunnel manager (`t3-hub-tunnel.sh` supporting `install`, `uninstall`, `status`, and `--dry-run` with `plutil` validation), a `CGO_ENABLED=0` cross-platform dist build script (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `SHA256SUMS`), a `templates/t3.json` hook manifest, and GitHub Actions CI.
- AC-006-1 — Success: All shell scripts pass `bash -n` syntax validation, `./scripts/build-dist.sh` builds all three static binaries and `SHA256SUMS` into gitignored `dist/`, `templates/t3.json` wires `Open in Rex`, `Open Split in Rex`, and `runOnSettle: true` `Settle Rex Tab`, and `.github/workflows/ci.yml` runs `go vet`, `go test -race`, `--self-test`, `bash -n`, and `./scripts/build-dist.sh`.
- AC-006-2 — Boundary/failure: IF `bootstrap-linux-hub.sh` receives missing/invalid `--wg-ip` or `--port`, runs as root, or runs `--apply` on a non-Linux OS (or IF `t3-hub-tunnel.sh` receives invalid ports, labels, or commands), THEN the script SHALL fail closed with a non-zero exit code without mutating host files.

## Assumptions and owner-deferred questions

- Reversible assumption: Module path is `github.com/vinhthang/t3-rex` based on the authenticated `gh` account (`vinhthang`) and user selection; generic example defaults (`hub`, `10.10.0.5`) in `macos/t3-hub-tunnel.sh` and `hub/service.env.example` are overridable via CLI flags.

## Approvals and lifecycle history

- 2026-12-30 (`Planning -> In-Progress`): Authorized by user request ("it should have specs in the new repository, right? you can init the first commit, but no push code") covering `REQ-001..REQ-006` baseline verification after Gate 1 and Gate 2 passed.
- 2026-12-30 (`In-Progress -> In-Testing`): Tasks 1–4 and [Run 1](./verification.md#run-1--2026-12-30) passed (`43 passed in 2 packages`, `--self-test`, `bash -n`, `build-dist.sh`, and fail-closed boundary probes); awaiting live Linux hub and macOS thin-client confirmation for `Verified`.
- 2026-12-30 (`In-Testing -> In-Progress`): Case 1 reopening authorized by user request ("Fix the P1s") after a code review reproduced eight implementation defects against `REQ-002`..`REQ-006`; `REQ`/`AC` bodies are unchanged. The user then extended the authorization to the review's P2 findings ("then fix the p2 issues"). Work is tracked in [Tasks 5-8](./tasks.md#task-5-settle-safety).
- 2026-12-30 (`In-Progress -> In-Testing`): Tasks 5-8 and [Run 2](./verification.md#run-2--2026-12-30) passed. `REQ`/`AC` bodies are unchanged. Live hub and macOS confirmation is still required for `Verified`.
