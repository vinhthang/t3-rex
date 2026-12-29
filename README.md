# `t3-rex` — T3 Code ↔ Rex Server Worktree Lifecycle Kit

Pure Go 1.24+ (`CGO_ENABLED=0`, zero external dependencies) bridge connecting **T3 Code (`t3`)** worktree threads with **Rex Server (`rex` 1.0.1, API rev 31)** on an always-on **Linux WireGuard hub**, with your Mac running as a thin `Rex.app` + T3 Desktop client.

## Architecture Summary

- **1 Rex Session per Project (`<repo>`) + 1 Rex Tab (`window`) per Worktree (`<branch>`):** Resolved via `git rev-parse --git-common-dir` so T3 linked worktrees (`~/.t3/worktrees/<repo>/<branch>-<id>`) always group into `<repo>`'s session, while distinct repositories sharing a basename (`org-a/api` vs `org-b/api`) automatically disambiguate.
- **Zero External State Database:** `t3-rex` queries live `rex session inspect --json` snapshots, verifies window CWD containment against stale branch labels, and falls back to matching `com.superlogical.terminal.process` `cwd` inside the worktree root after branch switches or renames, skipping tabs that another checkout of the repository claims by label or pane. `open` and `settle` take an advisory lock on `<git-common-dir>/t3-rex.lock`; it serializes them per repository on one host, not across hosts sharing a `--server`.
- **Safe Settle (`runOnSettle`):** Skips main repository checkouts, any tab with a pane on the `alternate` screen (`nvim`, `vim`, `lazygit` via `com.superlogical.terminal.modes`, which never wakes idle shells), and any tab running an active primary-screen foreground process (`agy`, `claude`, `codex`, builds, subshells) unless explicitly allowed via `--allow-foreground` / `T3_REX_ALLOW_FOREGROUND` or overridden with `--force`. A pane whose foreground process Rex cannot read is reported as `unknown` and protected too. Even with `--force`, a tab is closed only when a pane's `cwd` is inside the worktree, so a tab whose shells have all left it reports `not_found`. Closes idle worktree tabs via `rex window close`, then destroys empty `0`-window sessions via `rex kill` when no detached blocks remain.

---

## 1. Build & Install

```bash
# Run tests and build local binary
go test -race ./...
go build -o ./bin/t3-rex ./cmd/t3-rex

# Or install directly via Go
go install github.com/vinhthang/t3-rex/cmd/t3-rex@latest

# Build stripped static cross-platform binaries
./scripts/build-dist.sh
```

`./scripts/build-dist.sh` produces stripped static binaries in `dist/`:
- `t3-rex-linux-amd64`
- `t3-rex-linux-arm64`
- `t3-rex-darwin-arm64`

---

## 2. Provision the Dedicated Linux WireGuard Hub

Copy the kit to your Linux hub (over Rex or SCP) and preview first:

```bash
# From this repo root on your Mac (if Rex host 'hub' is already added — note trailing './' merges cleanly):
rex cp -r ../t3-rex hub:./

# On Oracle Linux UEK hosts (where upstream t3 <PR #43571 fails with Exec format error):
# trim oversized Node SEA PT_NOTE p_filesz (4 MiB UEK limit) after extracting t3:
./dist/t3-rex-linux-arm64 patch-uek ~/.t3/runtime/versions/<ver>/t3

# On the Linux hub:
cd ~/t3-rex
./hub/bootstrap-linux-hub.sh --dry-run --wg-ip 10.10.0.5
./hub/bootstrap-linux-hub.sh --apply --wg-ip 10.10.0.5
```

Then run the one-time sudo hardening commands on the Linux hub:

```bash
sudo loginctl enable-linger "$(id -un)"
t3 service protect && t3 service restart
sudo t3 browser setup
```

> **WireGuard Isolation:** `~/.t3/service.env` sets `T3CODE_HOST=<hub-wg-ip>`, which overrides `T3CODE_LAN` so port `3773` listens strictly on your WireGuard interface and never on public `eth0`. Leave T3's `usageAccess` unset/off on Linux so T3's Linux-only `claudeResetCredits` path stays inactive.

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
   - **Option B — Zero-WireGuard macOS LaunchAgent SSH tunnel:** Install the persistent `launchd` port forward (`127.0.0.1:13773 -> <hub-wg-ip>:3773` over your existing SSH `ProxyJump`, auto-restarting on sleep/Wi-Fi changes):
     ```bash
     ./macos/t3-hub-tunnel.sh install
     ./macos/t3-hub-tunnel.sh status
     # LIFO teardown:
     ./macos/t3-hub-tunnel.sh uninstall
     ```
     Then run `ssh hub '~/.local/bin/t3 pair'` and point T3 Desktop at `http://127.0.0.1:13773` (substituting `127.0.0.1:13773` for `10.10.0.5:3773` in the pairing URL).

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

## CLI Reference & Exit Codes

| Command | Behavior |
| :--- | :--- |
| `t3-rex open [--cwd DIR] [--layout single\|split] [--server HOST] [--no-client-focus] [--dry-run] [--json]` | Idempotently creates or focuses `<project>` session → `<worktree>` tab and switches connected GUI clients (`--server` requires matching worktree paths on target host). |
| `t3-rex settle [--cwd DIR] [--force] [--allow-foreground NAMES] [--keep-empty-session] [--server HOST] [--dry-run] [--json]` | Closes worktree tab if safe (linked worktree + no `alternate`-screen editor + no active foreground process outside `--allow-foreground` / `T3_REX_ALLOW_FOREGROUND`) and kills `0`-window sessions. Never autostarts a stopped Rex server. |
| `t3-rex status [--cwd DIR] [--server HOST] [--json]` | Read-only inspection of Git worktree resolution and matching Rex session/window/pane states (`--autostart=false`). |
| `t3-rex patch-uek <elf-path> [--json]` | Idempotently trims oversized ELF64 `PT_NOTE` `p_filesz` (`<= 4 MiB`, preserving `p_memsz`) so Node SEA `t3` binaries execute on Oracle Linux UEK kernels (`pingdotgg/t3code` PR `#43571`). |
| `t3-rex --self-test` | In-memory verification of `open`, idempotent focus, `alternate`-screen & busy-foreground protection, allowlist override, and LIFO session teardown. |

Exit codes: `0` success or safe skip (`skipped_main_checkout`, `skipped_alternate_screen`, `skipped_busy_foreground`, `not_found`), `1` operational/RPC error, `2` invalid CLI usage/flags.
