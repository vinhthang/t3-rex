# Verification: Baseline specification for t3-rex worktree lifecycle bridge and provisioning kit

Governing specification: [spec.md](./spec.md)

## Planned checks

### AC-001-1 (REQ-001)

- Method: Run `go test -race -count=1 -run TestResolveWorktree_GitTopology ./internal/bridge` covering main checkout, nested subdirectories, external linked worktrees, and detached-HEAD worktrees.
- Expected outcome: All subtests pass with expected `ProjectName`, canonical `Root`, `IsLinkedWorktree`, and deterministic `WindowLabel`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-001-2 (REQ-001)

- Method: Run `go test -race -count=1 -run TestResolveWorktree_GitTopology/non-git ./internal/bridge` against a temporary non-Git directory.
- Expected outcome: `ResolveWorktree` returns an error matching `errors.Is(err, bridge.ErrNotGitRepo)`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-002-1 (REQ-002)

- Method: Run `go test -race -count=1 -run TestOpen_IdempotentLifecycle ./internal/bridge` validating cold session creation, warm split tab creation, idempotent refocus without extra splits, and read-only `--dry-run`. Also run `TestOpen_RefocusesTabAfterDrift` and `TestSessionOwnership_IgnoresUnrelatedReposButNotRivals` in `./internal/bridge`, and `TestCLI_OpenDryRunNeverStartsServer` in `./cmd/t3-rex`.
- Expected outcome: All assertions pass with zero race detections and zero mutating RPCs on `--dry-run`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-002-2 (REQ-002)

- Method: Run `go test -race -count=1 -run 'TestWindowIdentity_StaleLabelAndRepoCollision|TestOpen_WarnsWhenSplitHasNoPrimaryBlockID|TestOpen_IdempotentLifecycle' ./internal/bridge` verifying `INV-1` (stale label isolation), `INV-2` (distinct-repo basename isolation), and non-fatal client/split warnings. Also run `TestCWDMatch_RejectsTabsClaimedByAnotherCheckout` and `TestSessionOwnership_IgnoresUnrelatedReposButNotRivals`.
- Expected outcome: Distinct worktree roots and same-basename repositories never collide; client refusal and missing split block ID emit warnings while returning exit `0`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-003-1 (REQ-003)

- Method: Run `go test -race -count=1 -run 'TestSettle_SafeGuardsAndLIFOCleanup|TestSettle_ForegroundBusyGuard|TestCLI_SettleBusyForegroundAndAllowlist' ./...` verifying `INV-1` (renamed-branch CWD settle), `INV-3` (empty-session kill after final tab), idle macOS `login` shell settle, `--allow-foreground`, and `--force`. Also run `TestSettle_KillNeverDestroysConcurrentlyOpenedTab` and `TestRepoLock_BoundedByContextAndSkippedOnDryRun` verifying `INV-7`.
- Expected outcome: Idle linked tabs close cleanly, empty sessions destroy via `rex kill`, and overrides permit closure as configured.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-003-2 (REQ-003)

- Method: Run `go test -race -count=1 -run 'TestSettle_SafeGuardsAndLIFOCleanup|TestSettle_ForegroundBusyGuard|TestResilience_DuplicateSessions_Errors_AndDetachedBlocks' ./internal/bridge` verifying `INV-3` (main checkout, `alternate` screen, busy foreground, detached blocks, local server down `not_found`, remote SSH error propagation, and context cancellation). Also run `TestSettle_RequiresObservedCWD` and `TestCWDMatch_RejectsTabsClaimedByAnotherCheckout` verifying `INV-5`, and `TestSettle_UnreadableForegroundIsProtected` and `TestSettle_ShellIsIdleOnlyWhenProvenRoot` verifying `INV-6`.
- Expected outcome: Protected tabs remain open with `skipped_*` actions; detached blocks preserve 0-window sessions; remote SSH and cancellation errors return non-nil errors.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-004-1 (REQ-004)

- Method: Run `go test -race -count=1 -run 'TestCLI_JSONWorkflowsAndPatchUEK|TestRunSelfTest|TestExecRunner_FallbackPathResolution' ./...`, `go vet ./...`, and `go run ./cmd/t3-rex --self-test`. Also run `TestExecRunner_DeadlineBoundsInheritedPipes`; `TestCLI_JSONWorkflowsAndPatchUEK` covers `patch-uek <elf-path> --json`.
- Expected outcome: `status --json`, embedded `--self-test`, and stripped-`PATH` `~/.local/bin` fallback resolution all pass with exit code `0`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-004-2 (REQ-004)

- Method: Run `go test -race -count=1 -run TestCLI_ExitCodesAndSelfTest ./cmd/t3-rex` testing missing args, unknown subcommands, invalid `--layout`, and unexpected positional arguments.
- Expected outcome: Each invalid invocation writes diagnostics to `stderr` and returns exit code `2`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-005-1 (REQ-005)

- Method: Run `go test -race -count=1 -run 'TestTrimElfNotesForUEK|TestPatchELFForUEK_AtomicReplaceAndSymlink' ./internal/bridge` verifying `INV-4` (4 MiB `p_filesz` trim, preserved `p_memsz` and mode `0755`, symlink retention, fresh inode rename, untouched open FD, and idempotent no-op second pass).
- Expected outcome: All subtests pass with zero inode churn on the second pass.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-005-2 (REQ-005)

- Method: Run `go test -race -count=1 -run 'TestTrimElfNotesForUEK/(rejects_non-ELF64|rejects_note_starting_over_4_MiB)' ./internal/bridge`.
- Expected outcome: Non-ELF64 inputs and notes starting above 4 MiB return errors without modifying files.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-006-1 (REQ-006)

- Method: Run `bash -n` once per script in `hub/`, `macos/`, and `scripts/` (one invocation parses only its first file), validate `templates/t3.json` via `python3 -m json.tool`, inspect `.github/workflows/ci.yml`, and execute `./scripts/build-dist.sh`.
- Expected outcome: Zero bash syntax errors, valid `templates/t3.json`, complete CI job steps, and executable static binaries + `SHA256SUMS` under gitignored `dist/`.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

### AC-006-2 (REQ-006)

- Method: Execute non-mutating fail-closed boundary probes: `./hub/bootstrap-linux-hub.sh` (missing `--wg-ip`, expected exit `2`), `./hub/bootstrap-linux-hub.sh --wg-ip 999.1.1.1` (invalid IPv4, expected exit `2`), `./hub/bootstrap-linux-hub.sh --apply --wg-ip 10.10.0.5` on macOS (non-Linux guard, expected exit `1`), and `./macos/t3-hub-tunnel.sh install --local-port 99999` (invalid port, expected exit `2`). Also probe zero-prefixed and out-of-range ports on both scripts and a relative `--install-dir` (expected exit `2`), and boundary ports `1` and `65535` (expected exit `0`).
- Expected outcome: Every boundary probe exits with its expected non-zero code without creating or modifying host files.
- Execution: [Run 1](#run-1--2026-12-30), [Run 2](#run-2--2026-12-30)

## Execution evidence

### Run 1 — 2026-12-30

- Checked: REQ-001..REQ-006 / AC-001-1, AC-001-2, AC-002-1, AC-002-2, AC-003-1, AC-003-2, AC-004-1, AC-004-2, AC-005-1, AC-005-2, AC-006-1, AC-006-2 (`macOS arm64, Go 1.27.5`)
- Command: `go vet ./... && go test -race -count=1 ./... && go run ./cmd/t3-rex --self-test && bash -n hub/bootstrap-linux-hub.sh macos/t3-hub-tunnel.sh scripts/build-dist.sh && python3 -m json.tool templates/t3.json >/dev/null && ./scripts/build-dist.sh && (set +e; ./hub/bootstrap-linux-hub.sh >/dev/null 2>&1; rc1=$?; ./hub/bootstrap-linux-hub.sh --wg-ip 999.1.1.1 >/dev/null 2>&1; rc2=$?; ./hub/bootstrap-linux-hub.sh --apply --wg-ip 10.10.0.5 >/dev/null 2>&1; rc3=$?; ./macos/t3-hub-tunnel.sh install --local-port 99999 >/dev/null 2>&1; rc4=$?; echo "boundary_exit_codes: missing_wg=$rc1 invalid_ip=$rc2 non_linux_apply=$rc3 invalid_port=$rc4"; test "$rc1" -eq 2 -a "$rc2" -eq 2 -a "$rc3" -eq 1 -a "$rc4" -eq 2)` (exit code: `0`)
- Output excerpt:
  ```text
  Go test: 43 passed in 2 packages
  t3-rex self-test: PASS (open -> idempotent focus -> alternate-screen & busy-foreground guards -> LIFO settle)
  [build-dist] compiling linux/amd64 -> <repo>/dist/t3-rex-linux-amd64
  [build-dist] compiling linux/arm64 -> <repo>/dist/t3-rex-linux-arm64
  [build-dist] compiling darwin/arm64 -> <repo>/dist/t3-rex-darwin-arm64
  boundary_exit_codes: missing_wg=2 invalid_ip=2 non_linux_apply=1 invalid_port=2
  ```
- Result: AC-001-1, AC-001-2, AC-002-1, AC-002-2, AC-003-1, AC-003-2, AC-004-1, AC-004-2, AC-005-1, AC-005-2, AC-006-1, AC-006-2 `PASS` — all 43 Go race tests, vet, embedded self-test, bash syntax, JSON template check, cross-platform static builds, and script fail-closed boundary probes passed; live Linux hub `--apply` and macOS `launchd` tunnel deployment remain for real-world `Verified` confirmation.

### Run 2 — 2026-12-30

- Checked: REQ-001..REQ-006 / AC-001-1, AC-001-2, AC-002-1, AC-002-2, AC-003-1, AC-003-2, AC-004-1, AC-004-2, AC-005-1, AC-005-2, AC-006-1, AC-006-2 after Tasks 5-8 (`linux/amd64` containers, Go 1.24 and 1.27.5; scripts on macOS arm64). Correction to Run 1: its `bash -n a b c` parsed only `hub/bootstrap-linux-hub.sh`, so this run is the first evidence for the other two scripts.
- Command: `go vet ./...`, `go test -race -count=1 -v ./...` (1.24), `go test -race -count=5 ./...` (1.27.5), `go run ./cmd/t3-rex --self-test`, `golangci-lint run ./...`, `shellcheck` and per-file `bash -n` on all scripts, `python3 -m json.tool templates/t3.json`, `./scripts/build-dist.sh` in a scratch copy with `go build` routed to the remote Go 1.27.5 builder, and 19 argument probes against both host scripts (exit code: `0` for each check; every probe returned its expected code)
- Output excerpt:
  ```text
  race 1.24: pass=86 fail=0 skip=0
  race 1.27.5 x5: ok cmd/t3-rex, ok internal/bridge
  t3-rex self-test: PASS (open -> idempotent focus -> alternate-screen & busy-foreground guards -> LIFO settle)
  golangci-lint: 0 issues.
  t3-rex-darwin-arm64: OK / t3-rex-linux-amd64: OK / t3-rex-linux-arm64: OK
  mutation check: unmutated control passed, 15 of 15 mutants of the changed guards killed
  ```
- Result: AC-001-1, AC-001-2, AC-002-1, AC-002-2, AC-003-1, AC-003-2, AC-004-1, AC-004-2, AC-005-1, AC-005-2, AC-006-1, AC-006-2 `PASS`. A macOS build also ran `status` and `open --dry-run` against a live Rex 1.0.1 server without changing it. Mutating `open` and `settle` against a live server, hub `--apply`, and the `launchd` tunnel remain for real-world confirmation.

## Real-world observations

No real-world confirmation has been recorded.
