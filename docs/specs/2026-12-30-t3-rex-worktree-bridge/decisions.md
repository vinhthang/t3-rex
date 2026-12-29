# Decisions: Baseline specification for t3-rex worktree lifecycle bridge and provisioning kit

Governing specification: [spec.md](./spec.md)

## Architectural rationale

- Governs: REQ-001, REQ-002, REQ-003, REQ-004, REQ-005, REQ-006

`t3-rex` bridges T3 Code worktrees and Rex Server across Linux WireGuard hubs and macOS clients with zero runtime dependencies (Go stdlib only, `CGO_ENABLED=0`, bash + POSIX utilities for host scripts). Two consequential architectural decisions govern the bridge's state model and RPC integration below; ELF64 `PT_NOTE` trimming (`REQ-005`) and preview-by-default host scripts (`REQ-006`) follow directly from Oracle UEK's 4 MiB `fs/binfmt_elf.c` limit and systemd/`launchd` operational constraints.

`open` and `settle` hold an advisory `flock` on `<git-common-dir>/t3-rex.lock` (`REQ-002`, `REQ-003`). Rex 1.0.1's `session.destroy` has no only-if-empty precondition, and AC-003-1 requires destroying empty sessions, so excluding a concurrent `open` is the only way to keep the emptiness check valid until `rex kill`. The file holds no data, so ADR-001's stateless model is unchanged. The lock does not span hosts that share a remote `--server`.

## ADR-001: Stateless live Rex inspection over an external mapping database

- Governs: REQ-001, REQ-002, REQ-003
- State: Accepted
- Context and constraints: T3 Code creates linked Git worktrees outside the main repository (`~/.t3/worktrees/...`), users may rename branches or switch checkouts inside a live Rex tab, and multiple repositories can share a basename (`org-a/api`, `org-b/api`).
- Viable options: Option A — Query live `rex ls`, `rex session inspect --json`, and `com.superlogical.terminal.{modes,process}` snapshots verified against `git rev-parse --git-common-dir` and CWD containment; Option B — Maintain a local SQLite or JSON registry mapping worktree paths to `(session_id, window_id)`.
- Decision: Option A (stateless live inspection with bounded 4-way concurrent block probing and per-call `procCache`).
- Costs and risks: Fallback scans on mid-thread branch renames invoke bounded `rex block call process` probes across tabs in the matching repository session. Mitigated by label-first verification, `procCache` reuse across lookup and settle guards, and `maxBlockProbeConcurrency = 4`.
- Rejected alternatives: Option B introduces stale-state drift whenever users manually close tabs, kill sessions, or restart `rex server`, plus file-locking complexity across concurrent T3 settle hooks.
- Inversion bound: If a single repository session routinely exceeds 50 concurrent worktree tabs such that renamed-branch fallback CWD sweeps exceed 1.5 seconds, a lightweight read-through cache validated against live `session_id`/`window_id` would win.
- Affected components: `internal/bridge/git.go`, `internal/bridge/lifecycle.go`, `internal/bridge/rex.go`.

## ADR-002: Zero-dependency pure Go CLI wrapping `rex` subprocesses behind `Runner`

- Governs: REQ-002, REQ-003, REQ-004, REQ-005, REQ-006
- State: Accepted
- Context and constraints: `t3-rex` deploys as a single stripped static binary on Linux (`amd64`/`arm64`) and macOS (`arm64`) alongside `rex` 1.0.1 (API rev 31), invoked from both interactive shells and stripped-`PATH` GUI/systemd environments.
- Viable options: Option A — Wrap `git` and `rex` CLI `--json` commands behind a 1-method `bridge.Runner` interface using Go stdlib only (`ExecRunner` with fallback `PATH` augmentation); Option B — Re-implement Rex's Unix socket / SSH transport and RPC framing directly in Go.
- Decision: Option A (`Runner` subprocess adapter with Go stdlib only).
- Costs and risks: Each RPC incurs a short subprocess spawn and relies on `rex` CLI JSON output stability. Mitigated by strict JSON decoding, explicit `--autostart=false` / `--timeout 2s` bounds, `ExecRunner` fallback bin discovery, and deterministic `fakeRexRunner` / `selfTestRunner` test doubles.
- Rejected alternatives: Option B couples `t3-rex` to undocumented internal Rex socket auth/framing and SSH multiplexing logic already handled by `rex -S`.
- Inversion bound: If `t3-rex` requires sub-10ms event streaming or persistent multiplexed subscriptions across more than 100 concurrent tabs where subprocess spawn latency dominates, a direct persistent Rex wire-protocol client would win.
- Affected components: `internal/bridge/git.go`, `internal/bridge/rex.go`, `cmd/t3-rex/main.go`, `go.mod`.

## Gate 1: normative review

| Check | Status | Evidence / required correction |
| --- | --- | --- |
| Codebase grounding | PASS | Inspected all 15 Go/script/template files in the repository root (`cmd/t3-rex/`, `internal/bridge/`, `hub/`, `macos/`, `scripts/`, `templates/`, `.github/workflows/ci.yml`). |
| Attributable intent and explicit scope | PASS | All 6 requirements trace directly to the user's promotion + spec request and baseline repository code; explicit `Non-goals` exclude external deps, state DBs, WireGuard management, and remote pushes. |
| Observable requirements and meaningful acceptance criteria | PASS | `REQ-001`..`REQ-006` use EARS `SHALL` statements with falsifiable success (`AC-NNN-1`) and boundary/failure (`AC-NNN-2`) criteria. |
| Assumptions and owner-deferred questions are explicit | PASS | Reversible module-path and local-default assumption recorded; zero `TODO` or `[PROVISIONAL]` placeholders. |
| Architectural rationale respects requirements | PASS | `ADR-001` and `ADR-002` declare viable options, risks, and inversion bounds governing `REQ-001`..`REQ-006`; constrained scope explained in `Architectural rationale`. |
| IDs, references, and revision route are consistent | PASS | Fresh baseline package `2026-12-30-t3-rex-worktree-bridge` (`REQ-001..REQ-006`, `ADR-001..ADR-002`) registered in `docs/specs/INDEX.md`. |
