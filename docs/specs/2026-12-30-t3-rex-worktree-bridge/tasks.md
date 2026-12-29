# Tasks: Baseline specification for t3-rex worktree lifecycle bridge and provisioning kit

Sources: [spec.md](./spec.md), [design.md](./design.md)

## Task 1: Bridge core

- [x] Complete the work and its applicable checks.
- Covers: REQ-001 / AC-001-1, AC-001-2; REQ-002 / AC-002-1, AC-002-2; REQ-003 / AC-003-1, AC-003-2
- Files: `internal/bridge/git.go`, `internal/bridge/rex.go`, `internal/bridge/lifecycle.go`, `internal/bridge/lifecycle_test.go`
- Dependencies: None
- Blocked by: None
- Work: Verify `ResolveWorktree`, `Open`, `Settle`, and invariants `INV-1`, `INV-2`, and `INV-3` with `go test -race -count=1 ./internal/bridge` (baseline codification of existing tested implementation; RED phase not applicable because code predates this specification).
- Completion evidence: Baseline codification of pre-existing tested code (RED phase not applicable); GREEN: `go test -race -count=1 ./...` passed (`43 passed in 2 packages`), recorded in [Run 1](./verification.md#run-1--2026-12-30).

## Task 2: UEK patcher

- [x] Complete the work and its applicable checks.
- Covers: REQ-005 / AC-005-1, AC-005-2
- Files: `internal/bridge/uek.go`, `internal/bridge/uek_test.go`
- Dependencies: None
- Blocked by: None
- Work: Verify `TrimElfNotesForUEK`, `PatchELFForUEK`, and invariant `INV-4` (atomic inode replacement, symlink preservation, idempotent re-run, invalid ELF rejection) with `go test -race -count=1 -run 'TestTrimElfNotesForUEK|TestPatchELFForUEK' ./internal/bridge` (baseline codification; RED phase not applicable).
- Completion evidence: Baseline codification of pre-existing tested code (RED phase not applicable); GREEN: UEK ELF64 trim and atomic symlink-replace tests passed under `-race`, recorded in [Run 1](./verification.md#run-1--2026-12-30).

## Task 3: CLI surface

- [x] Complete the work and its applicable checks.
- Covers: REQ-004 / AC-004-1, AC-004-2
- Files: `cmd/t3-rex/main.go`, `cmd/t3-rex/main_test.go`, `go.mod`
- Dependencies: Task 1, Task 2
- Blocked by: None
- Work: Verify CLI exit codes, JSON workflows, busy-foreground allowlist CLI handling, `go vet ./...`, and `go run ./cmd/t3-rex --self-test` against the `github.com/vinhthang/t3-rex` module (baseline codification; RED phase not applicable).
- Completion evidence: Baseline codification of pre-existing tested code (RED phase not applicable); GREEN: `go vet ./...`, `cmd/t3-rex` tests, and `go run ./cmd/t3-rex --self-test` passed, recorded in [Run 1](./verification.md#run-1--2026-12-30).

## Task 4: Ops and CI

- [x] Complete the work and its applicable checks.
- Covers: REQ-006 / AC-006-1, AC-006-2
- Files: `hub/bootstrap-linux-hub.sh`, `hub/service.env.example`, `macos/t3-hub-tunnel.sh`, `scripts/build-dist.sh`, `templates/t3.json`, `.github/workflows/ci.yml`, `README.md`, `.gitignore`
- Dependencies: Task 3
- Blocked by: None
- Work: Verify `bash -n` syntax on all shell scripts, fail-closed argument/OS boundary checks on `bootstrap-linux-hub.sh` and `t3-hub-tunnel.sh`, JSON validity of `templates/t3.json`, CI workflow commands in `.github/workflows/ci.yml`, and static binary generation via `./scripts/build-dist.sh` (baseline codification; RED phase not applicable).
- Completion evidence: Baseline codification of pre-existing scripts and newly added CI/template wiring (RED phase not applicable); GREEN: `bash -n`, `json.tool`, `./scripts/build-dist.sh`, and fail-closed boundary probes (`2/2/1/2`) passed, recorded in [Run 1](./verification.md#run-1--2026-12-30).

## Task 5: Settle safety

- [x] Complete the work and its applicable checks.
- Covers: REQ-003 / AC-003-1, AC-003-2; REQ-002 / AC-002-2
- Files: `internal/bridge/lifecycle.go`, `internal/bridge/lock.go` (new), `internal/bridge/git.go`, `internal/bridge/rex.go`, `internal/bridge/lifecycle_test.go`
- Dependencies: Task 1
- Blocked by: None
- Work: Case 1 fixes, each reproduced by a failing test first: (a) an unreadable `foreground` counts as busy; (b) a CWD-only match never selects a tab that another checkout of the repository claims by pane or label; (c) `Settle` ignores label matches without an observed CWD and surfaces probe errors; (d) `open` and `settle` are serialized per repository so `rex kill` cannot destroy a concurrently opened tab.
- Completion evidence: RED: `TestSettle_UnreadableForegroundIsProtected`, `TestCWDMatch_RejectsTabsClaimedByAnotherCheckout`, `TestSettle_RequiresObservedCWD`, `TestSettle_KillNeverDestroysConcurrentlyOpenedTab`, and `TestRepoLock_BoundedByContextAndSkippedOnDryRun` failed on the prior code; GREEN in [Run 2](./verification.md#run-2--2026-12-30).

## Task 6: Session ownership and deadlines

- [x] Complete the work and its applicable checks.
- Covers: REQ-002 / AC-002-1, AC-002-2; REQ-004 / AC-004-1, AC-004-2
- Files: `internal/bridge/lifecycle.go`, `internal/bridge/git.go`, `internal/bridge/lifecycle_test.go`, `cmd/t3-rex/main.go`, `cmd/t3-rex/main_test.go`
- Dependencies: Task 3, Task 5
- Blocked by: None
- Work: Case 1 fixes, each reproduced by a failing test first: (a) a pane visiting an unrelated repository no longer splits a project into a second session; (b) `ExecRunner` returns within its deadline when a descendant keeps the output pipes open; (c) `patch-uek <elf-path> --json` works in the documented argument order.
- Completion evidence: RED: `TestSessionOwnership_IgnoresUnrelatedReposButNotRivals`, `TestExecRunner_DeadlineBoundsInheritedPipes` (8.0 s for a 200 ms deadline), and the `patch-uek` argument-order cases failed on the prior code; GREEN in [Run 2](./verification.md#run-2--2026-12-30).

## Task 7: CI syntax gate

- [x] Complete the work and its applicable checks.
- Covers: REQ-006 / AC-006-1
- Files: `.github/workflows/ci.yml`, `README.md`
- Dependencies: Task 4, Task 6
- Blocked by: None
- Work: Run `bash -n` once per script; `bash -n a b c` parses only `a`, so CI and Run 1 never checked the second and third scripts.
- Completion evidence: RED: the old command exited `0` with a syntax error in the second script; GREEN: the new step exits `2` for a broken second or third script and `0` on the real tree, in [Run 2](./verification.md#run-2--2026-12-30).

## Task 8: Advisory findings

- [x] Complete the work and its applicable checks.
- Covers: REQ-002 / AC-002-1; REQ-003 / AC-003-2; REQ-006 / AC-006-1, AC-006-2
- Files: `internal/bridge/lifecycle.go`, `internal/bridge/lifecycle_test.go`, `cmd/t3-rex/main.go`, `cmd/t3-rex/main_test.go`, `hub/bootstrap-linux-hub.sh`, `macos/t3-hub-tunnel.sh`, `.github/workflows/ci.yml`
- Dependencies: Task 7
- Blocked by: None
- Work: Case 1 fixes for the review's P2 findings: (a) `open --dry-run` never autostarts Rex; (b) re-opening focuses the existing tab after a main-checkout branch switch or after its shell leaves the worktree; (c) a macOS shell counts as idle only when `ancestors` proves `login` is its direct parent; (d) both scripts reject zero-prefixed ports and `bootstrap-linux-hub.sh` rejects a relative `--install-dir`; (e) CI uses a supported Go release while `go.mod` keeps the 1.24 floor.
- Completion evidence: RED: `TestOpen_RefocusesTabAfterDrift`, `TestSettle_ShellIsIdleOnlyWhenProvenRoot`, `TestCLI_OpenDryRunNeverStartsServer`, and the port and install-dir probes failed on the prior code; GREEN in [Run 2](./verification.md#run-2--2026-12-30).

## Gate 2: traceability and readiness

| Requirement | AC | ADR or rationale | Design | Task | Planned verification | Status / reason |
| --- | --- | --- | --- | --- | --- | --- |
| REQ-001 | AC-001-1 | [ADR-001](./decisions.md#adr-001-stateless-live-rex-inspection-over-an-external-mapping-database) | [Components](./design.md#components) | [Task 1](#task-1-bridge-core) | [AC-001-1](./verification.md#ac-001-1-req-001) | PASS — Git topology unit tests mapped |
| REQ-001 | AC-001-2 | [ADR-001](./decisions.md#adr-001-stateless-live-rex-inspection-over-an-external-mapping-database) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 1](#task-1-bridge-core) | [AC-001-2](./verification.md#ac-001-2-req-001) | PASS — `ErrNotGitRepo` test mapped |
| REQ-002 | AC-002-1 | [ADR-001](./decisions.md#adr-001-stateless-live-rex-inspection-over-an-external-mapping-database) | [Interfaces](./design.md#interfaces-and-flow) | [Task 1](#task-1-bridge-core), [Task 6](#task-6-session-ownership-and-deadlines), [Task 8](#task-8-advisory-findings) | [AC-002-1](./verification.md#ac-002-1-req-002) | PASS — idempotent open/split/dry-run tests mapped |
| REQ-002 | AC-002-2 | [ADR-001](./decisions.md#adr-001-stateless-live-rex-inspection-over-an-external-mapping-database) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 1](#task-1-bridge-core), [Task 5](#task-5-settle-safety), [Task 6](#task-6-session-ownership-and-deadlines) | [AC-002-2](./verification.md#ac-002-2-req-002) | PASS — stale label, repo collision, client warning tests mapped |
| REQ-003 | AC-003-1 | [ADR-001](./decisions.md#adr-001-stateless-live-rex-inspection-over-an-external-mapping-database) | [Interfaces](./design.md#interfaces-and-flow) | [Task 1](#task-1-bridge-core), [Task 5](#task-5-settle-safety) | [AC-003-1](./verification.md#ac-003-1-req-003) | PASS — idle settle, rename survival, allowlist/force tests mapped |
| REQ-003 | AC-003-2 | [ADR-002](./decisions.md#adr-002-zero-dependency-pure-go-cli-wrapping-rex-subprocesses-behind-runner) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 1](#task-1-bridge-core), [Task 5](#task-5-settle-safety), [Task 8](#task-8-advisory-findings) | [AC-003-2](./verification.md#ac-003-2-req-003) | PASS — guard skips, detached blocks, SSH/cancel error tests mapped |
| REQ-004 | AC-004-1 | [ADR-002](./decisions.md#adr-002-zero-dependency-pure-go-cli-wrapping-rex-subprocesses-behind-runner) | [Components](./design.md#components) | [Task 3](#task-3-cli-surface), [Task 6](#task-6-session-ownership-and-deadlines) | [AC-004-1](./verification.md#ac-004-1-req-004) | PASS — status JSON, self-test, and fallback PATH tests mapped |
| REQ-004 | AC-004-2 | [ADR-002](./decisions.md#adr-002-zero-dependency-pure-go-cli-wrapping-rex-subprocesses-behind-runner) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 3](#task-3-cli-surface), [Task 6](#task-6-session-ownership-and-deadlines) | [AC-004-2](./verification.md#ac-004-2-req-004) | PASS — CLI exit code 2 tests mapped |
| REQ-005 | AC-005-1 | [Rationale](./decisions.md#architectural-rationale) | [Interfaces](./design.md#interfaces-and-flow) | [Task 2](#task-2-uek-patcher) | [AC-005-1](./verification.md#ac-005-1-req-005) | PASS — UEK trim, atomic inode, idempotency tests mapped |
| REQ-005 | AC-005-2 | [Rationale](./decisions.md#architectural-rationale) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 2](#task-2-uek-patcher) | [AC-005-2](./verification.md#ac-005-2-req-005) | PASS — invalid/oversized ELF rejection tests mapped |
| REQ-006 | AC-006-1 | [Rationale](./decisions.md#architectural-rationale) | [Components](./design.md#components) | [Task 4](#task-4-ops-and-ci), [Task 7](#task-7-ci-syntax-gate), [Task 8](#task-8-advisory-findings) | [AC-006-1](./verification.md#ac-006-1-req-006) | PASS — bash syntax, dist build, template, and CI checks mapped |
| REQ-006 | AC-006-2 | [Rationale](./decisions.md#architectural-rationale) | [Boundaries](./design.md#boundaries-and-recovery) | [Task 4](#task-4-ops-and-ci), [Task 8](#task-8-advisory-findings) | [AC-006-2](./verification.md#ac-006-2-req-006) | PASS — script fail-closed validation probes mapped |

- Backward scope check: PASS — all 8 tasks map directly to `REQ-001..REQ-006`; Tasks 1-4 have disjoint write-sets, and the Case 1 fix Tasks 5-8 are serialized by `Dependencies`.
- Reference and catalog consistency: PASS — all cross-file anchors, `INV-1..INV-7` links, and `docs/specs/INDEX.md` entries verified.
