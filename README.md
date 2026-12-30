# `t3-rex` — T3 Code ↔ Rex Server Worktree Lifecycle Kit

[![CI](https://github.com/vinhthang/t3-rex/actions/workflows/ci.yml/badge.svg)](https://github.com/vinhthang/t3-rex/actions/workflows/ci.yml)

Pure Go 1.24+ (`CGO_ENABLED=0`, zero external dependencies) bridge for Linux and macOS connecting **T3 Code (`t3`)** worktree threads with **Rex Server (`rex` 1.0.1, API rev 31)** on an always-on **Linux WireGuard hub**, with your Mac running as a thin `Rex.app` + T3 Desktop client.

## Architecture & Safety Guarantees

- **1 Rex Session per Project (`<repo>`) + 1 Rex Tab (`window`) per Worktree (`<branch>`):** Resolved via `git rev-parse --git-dir --git-common-dir --show-toplevel` so linked worktrees (`~/.t3/worktrees/<repo>/<branch>-<id>`) always group into `<repo>`'s session, detached-`HEAD` worktrees get deterministic `wt:<dir>:<short-sha>` labels, and distinct repositories sharing a basename (`org-a/api` vs `org-b/api`) automatically disambiguate (`<parent>/<repo>`, `<parent>/<repo>#<hash6>`).
- **Zero External State Database:** `t3-rex` inspects live `rex session inspect --json` and `com.superlogical.terminal.{modes,process}` snapshots (bounded 4-way concurrent probes), verifies pane CWD containment against stale branch labels, and falls back to matching pane `cwd` inside the worktree root after branch switches or renames. Tabs claimed by another checkout (`git worktree list`) by label or pane are skipped, while panes merely visiting an unrelated repository never split a project into two sessions. `open` reuses the existing tab after branch switches or when its shells leave every checkout.
- **Per-Repository Serialization:** Non-`--dry-run` `open` and `settle` acquire an advisory `flock` on `<git-common-dir>/t3-rex.lock` (bounded by `--timeout`), preventing a concurrent `settle` session kill from destroying a freshly opened tab. The lock serializes operations per repository on one host (not across hosts sharing `--server`) and targets Unix hosts (Linux and macOS).
- **Safe Settle (`runOnSettle`) & LIFO Cleanup:** Runs with `--autostart=false` (never starts a stopped local Rex server; `open --dry-run` also never autostarts). Skips main repository checkouts, any tab with a pane on the `alternate` screen (`nvim`, `vim`, `lazygit` via `com.superlogical.terminal.modes`, which never wakes idle shells), and any pane running an active primary-screen foreground process (`agy`, `claude`, `codex`, builds, nested subshells) or unreadable foreground (`unknown`), unless explicitly allowed via `--allow-foreground` / `T3_REX_ALLOW_FOREGROUND` or overridden with `--force`. Idle macOS `login` shells count as idle only when `ancestors` proves `login` is the direct parent, and kept-open exited panes (`last_exit` with no live child) settle cleanly. Even with `--force`, a tab closes only when an observed pane `cwd` sits inside the worktree root (otherwise reporting `not_found`). Idle tabs close via `rex window close`, and empty `0`-window sessions destroy via `rex kill` only when zero detached blocks remain (unless `--keep-empty-session` is set).

---

## 1. Build & Install

Requires Go 1.24+ on Linux or macOS (`flock`-based locking is Unix-only) and `rex` 1.0.1 (API rev 31) on `PATH` (or in `~/.local/bin`, `/opt/homebrew/bin`, `/usr/local/bin` when launched from stripped GUI/systemd environments).

```bash
# Run race-enabled tests and build local binary
go test -race ./...
go build -o ./bin/t3-rex ./cmd/t3-rex

# Or install directly via Go
go install github.com/vinhthang/t3-rex/cmd/t3-rex@latest

# Build stripped static cross-platform binaries + SHA256SUMS
./scripts/build-dist.sh
```

[scripts/build-dist.sh](scripts/build-dist.sh) produces stripped static binaries and checksums in `dist/`:
- `t3-rex-linux-amd64`
- `t3-rex-linux-arm64`
- `t3-rex-darwin-arm64`
- `SHA256SUMS`

---

## 2. Provision the Dedicated Linux WireGuard Hub

Copy the kit to your Linux hub (over Rex or SCP) and preview first with [hub/bootstrap-linux-hub.sh](hub/bootstrap-linux-hub.sh) (see [hub/service.env.example](hub/service.env.example)):

```bash
# From this repo root on your Mac (if Rex host 'hub' is already added — trailing './' merges cleanly):
rex cp -r ../t3-rex hub:./

# On Oracle Linux UEK hosts (where upstream t3 <PR #43571 fails with Exec format error):
# trim oversized Node SEA PT_NOTE p_filesz (4 MiB UEK limit) after extracting t3:
./dist/t3-rex-linux-arm64 patch-uek ~/.t3/runtime/versions/<ver>/t3

# On the Linux hub (preview first, then apply):
cd ~/t3-rex
./hub/bootstrap-linux-hub.sh --dry-run --wg-ip 10.10.0.5
./hub/bootstrap-linux-hub.sh --apply --wg-ip 10.10.0.5
# Optional flags: --port 3773 --install-dir ~/.local/bin (must be an absolute path)
```

Then run the one-time sudo hardening commands on the Linux hub:

```bash
sudo loginctl enable-linger "$(id -un)"
t3 service protect && t3 service restart
sudo t3 browser setup
```

> **WireGuard Isolation:** `~/.t3/service.env` (`0600`) sets `T3CODE_HOST=<hub-wg-ip>`, which overrides `T3CODE_LAN` so port `3773` listens strictly on your WireGuard interface and never on public `eth0`. Leave T3's `usageAccess` unset/off on Linux so T3's Linux-only `claudeResetCredits` path stays inactive.

---

## 3. Configure This Mac as a Thin Client

1. **Rex Client (`Rex.app`):**
   ```bash
   rex hosts add hub ssh://<hub-wg-ip>
   # If rex server is not installed on the Linux hub yet:
   rex server install --label hub ssh://<hub-wg-ip>
   ```
   Open `Rex.app`, connect to `hub`, and turn **ON** **Remote Control** in `Rex.app` preferences so `t3-rex open` can focus tabs automatically via `session.select`.
2. **T3 Desktop App:**
   - Open **Settings → Environments → Local environment → OFF** on this Mac (optional if you use the SSH tunnel on port `13773`).
   - **Option A — WireGuard direct:** Turn WireGuard ON and open `http://<hub-wg-ip>:3773/...` from `t3 pair` on the hub.
   - **Option B — Zero-WireGuard macOS LaunchAgent SSH tunnel:** Use [macos/t3-hub-tunnel.sh](macos/t3-hub-tunnel.sh) to install a persistent `launchd` port forward (`127.0.0.1:13773 -> <hub-wg-ip>:3773` over your SSH config host alias, auto-restarting on sleep/Wi-Fi changes):
     ```bash
     # Preview first (defaults: --ssh-host hub --remote-host 10.10.0.5 --remote-port 3773 --local-port 13773)
     ./macos/t3-hub-tunnel.sh install --dry-run --ssh-host hub --remote-host 10.10.0.5
     ./macos/t3-hub-tunnel.sh install --ssh-host hub --remote-host 10.10.0.5
     ./macos/t3-hub-tunnel.sh status
     # LIFO teardown:
     ./macos/t3-hub-tunnel.sh uninstall
     ```
     Then run `ssh hub '~/.local/bin/t3 pair'` and point T3 Desktop at `http://127.0.0.1:13773` (substituting `127.0.0.1:13773` for `<hub-wg-ip>:3773` in the pairing URL).

---

## 4. Wire Repositories (`t3.json`)

Copy [templates/t3.json](templates/t3.json) into any repository opened in T3 Code (or merge its `scripts` entries into an existing `t3.json`), then click **Import** on the repository scripts prompt in T3 Desktop so T3 trusts and runs them:

- **Open in Rex:** runs `t3-rex open` (single interactive shell pane at worktree root, switches `Rex.app` focus).
- **Open Split in Rex:** runs `T3_REX_LAYOUT=split t3-rex open` (`70/30` right split on initial creation).
- **Settle Rex Tab (`runOnSettle: true`):** runs `t3-rex settle` automatically when the T3 thread settles.

---

## 5. Worker Fleet Fan-Out (`rex -S <worker>`)

Because `bootstrap-linux-hub.sh` ensures `~/.agents/skills/rex/SKILL.md` (`rex skill setup`) is installed on the Linux hub, T3 agents running on the hub can target additional compute machines (`rex hosts add worker1 ssh://<worker-wg-ip>`) via `rex -S worker1 ...`, `rex cp`, and `rex forward` without installing T3 Code on worker boxes.

---

## CLI Reference

| Command | Behavior |
| :--- | :--- |
| `t3-rex open [--cwd DIR] [--layout single\|split] [--server HOST] [--no-client-focus] [--no-autostart] [--dry-run] [--json] [--timeout 15s]` | Idempotently creates or focuses `<project>` session → `<worktree>` tab and switches connected GUI clients (`--server` requires matching worktree paths on the target host; `--dry-run` never autostarts a stopped local Rex server). |
| `t3-rex settle [--cwd DIR] [--force] [--allow-foreground NAMES] [--keep-empty-session] [--server HOST] [--dry-run] [--json] [--timeout 15s]` | Closes the CWD-verified worktree tab if safe (linked worktree + no `alternate`-screen editor + no active or unreadable foreground process outside `--allow-foreground` / `T3_REX_ALLOW_FOREGROUND`) and kills empty `0`-window / `0`-block sessions. Never autostarts a stopped Rex server. |
| `t3-rex status [--cwd DIR] [--server HOST] [--json] [--timeout 15s]` | Read-only inspection of Git worktree resolution and matching Rex session/window/pane states (`--autostart=false`). |
| `t3-rex patch-uek <elf-path> [--json]` | Idempotently trims oversized ELF64 `PT_NOTE` `p_filesz` (`<= 4 MiB`, preserving `p_memsz`) via atomic symlink-safe inode replacement so Node SEA `t3` binaries execute on Oracle Linux UEK kernels (`pingdotgg/t3code` PR `#43571`). Accepts `--json` before or after `<elf-path>`. |
| `t3-rex --self-test` | In-memory verification of `open`, idempotent focus, `alternate`-screen & busy-foreground protection, allowlist override, and LIFO session teardown. |
| `t3-rex version` | Prints the `t3-rex` version (`-v`, `--version`). |

### Environment Variables

| Variable | Effect |
| :--- | :--- |
| `T3_REX_LAYOUT` | Default `--layout` for `open` (`single` or `split`). |
| `T3_REX_SERVER` | Default `--server` (`rex -S`) host label or address for `open`, `settle`, and `status`. |
| `T3_REX_ALLOW_FOREGROUND` | Default comma-separated process allowlist for `settle --allow-foreground`. |
| `T3_REX_WORKTREE` | Exported into newly created Rex terminal panes and splits with the canonical worktree root path. |

### Exit Codes & Timeouts

- `0`: Success or safe skip (`skipped_main_checkout`, `skipped_alternate_screen`, `skipped_busy_foreground`, `not_found`).
- `1`: Operational, lock-timeout, or Rex/Git RPC error (including pane probe failures and remote `--server` SSH errors).
- `2`: Invalid CLI subcommand, flag, or positional argument.

Subprocess execution honors `--timeout` (default `15s`) and bounds inherited pipe drain via `exec.Cmd.WaitDelay` (`1s`) so descendants holding output pipes never stall timeouts indefinitely.

---

## Repository Layout

- `cmd/t3-rex/` — CLI entrypoint, flag parsing, JSON formatting, and CLI integration tests
- `internal/bridge/` — Git worktree resolution, Rex 1.0.1 CLI RPC client, lifecycle/guard logic, advisory repo lock, UEK ELF64 patcher, and conformance tests
- `hub/` — Linux WireGuard hub installer ([bootstrap-linux-hub.sh](hub/bootstrap-linux-hub.sh)) and [service.env.example](hub/service.env.example)
- `macos/` — macOS `launchd` SSH tunnel manager ([t3-hub-tunnel.sh](macos/t3-hub-tunnel.sh))
- `scripts/` — Static cross-platform dist build script ([build-dist.sh](scripts/build-dist.sh))
- `templates/` — Drop-in [t3.json](templates/t3.json) hook manifest for T3 Code repositories
- `docs/specs/` — Baseline specifications and verification evidence ([INDEX.md](docs/specs/INDEX.md))
