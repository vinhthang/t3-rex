#!/usr/bin/env bash
set -euo pipefail

ACTION=""
DRY_RUN="false"
LOCAL_PORT="13773"
REMOTE_HOST="10.10.0.5"
REMOTE_PORT="3773"
SSH_HOST="hub"
LABEL="local.t3-rex.hub-tunnel"

usage() {
  cat <<'EOF'
Usage: t3-hub-tunnel.sh <install|uninstall|status> [options]

Manage a macOS launchd user LaunchAgent that maintains a persistent SSH local
port-forward (127.0.0.1:<local-port> -> <remote-host>:<remote-port> via <ssh-host>)
so T3 Desktop can reach a private T3 Code hub without WireGuard or an open shell tab.

Commands:
  install                 Write plist, validate with plutil, load LaunchAgent, verify HTTP 200
  uninstall               Boot out LaunchAgent and remove plist (LIFO teardown)
  status                  Show launchd job state, local TCP listener, and live HTTP check

Options:
  --dry-run               Preview generated plist and planned launchctl actions (no host writes)
  --local-port PORT       Local loopback port on this Mac (default: 13773; avoids local T3 on 3773)
  --remote-host HOST      Remote bind address on the SSH target (default: 10.10.0.5)
  --remote-port PORT      Remote T3 Code port on the SSH target (default: 3773)
  --ssh-host ALIAS        SSH config host alias (default: hub)
  --label LABEL           launchd job label (default: local.t3-rex.hub-tunnel)
  -h, --help              Show this help message
EOF
}

if [[ $# -eq 0 ]]; then
  usage >&2
  exit 2
fi

case "$1" in
  install|uninstall|status)
    ACTION="$1"
    shift
    ;;
  -h|--help)
    usage
    exit 0
    ;;
  *)
    echo "[t3-tunnel] unknown command: $1" >&2
    usage >&2
    exit 2
    ;;
esac

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      DRY_RUN="true"
      shift
      ;;
    --local-port)
      LOCAL_PORT="${2:-}"
      shift 2
      ;;
    --remote-host)
      REMOTE_HOST="${2:-}"
      shift 2
      ;;
    --remote-port)
      REMOTE_PORT="${2:-}"
      shift 2
      ;;
    --ssh-host)
      SSH_HOST="${2:-}"
      shift 2
      ;;
    --label)
      LABEL="${2:-}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "[t3-tunnel] unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

validate_port() {
  local name="$1"
  local val="$2"
  # A leading zero would make bash arithmetic parse the port as octal.
  if ! [[ "${val}" =~ ^[1-9][0-9]{0,4}$ ]] || (( val > 65535 )); then
    echo "[t3-tunnel] error: invalid ${name}: ${val}" >&2
    exit 2
  fi
}

validate_port "--local-port" "${LOCAL_PORT}"
validate_port "--remote-port" "${REMOTE_PORT}"

if ! [[ "${LABEL}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "[t3-tunnel] error: invalid --label: ${LABEL}" >&2
  exit 2
fi

if ! [[ "${SSH_HOST}" =~ ^[A-Za-z0-9._@-]+$ ]]; then
  echo "[t3-tunnel] error: invalid --ssh-host: ${SSH_HOST}" >&2
  exit 2
fi

if ! [[ "${REMOTE_HOST}" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  echo "[t3-tunnel] error: invalid --remote-host: ${REMOTE_HOST}" >&2
  exit 2
fi

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "[t3-tunnel] error: launchd LaunchAgent requires macOS (detected $(uname -s))" >&2
  exit 1
fi

if [[ "$(id -u)" -eq 0 ]]; then
  echo "[t3-tunnel] error: run as your normal login user, not root" >&2
  exit 1
fi

UID_NUM="$(id -u)"
DOMAIN="gui/${UID_NUM}"
SERVICE_TARGET="${DOMAIN}/${LABEL}"
LAUNCH_AGENTS_DIR="${HOME}/Library/LaunchAgents"
LOGS_DIR="${HOME}/Library/Logs"
PLIST_PATH="${LAUNCH_AGENTS_DIR}/${LABEL}.plist"
LOG_PATH="${LOGS_DIR}/${LABEL}.log"
FORWARD_SPEC="127.0.0.1:${LOCAL_PORT}:${REMOTE_HOST}:${REMOTE_PORT}"

render_plist() {
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>${LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/bin/ssh</string>
    <string>-N</string>
    <string>-T</string>
    <string>-o</string>
    <string>BatchMode=yes</string>
    <string>-o</string>
    <string>ControlMaster=no</string>
    <string>-o</string>
    <string>ControlPath=none</string>
    <string>-o</string>
    <string>ExitOnForwardFailure=yes</string>
    <string>-o</string>
    <string>ServerAliveInterval=15</string>
    <string>-o</string>
    <string>ServerAliveCountMax=3</string>
    <string>-o</string>
    <string>TCPKeepAlive=yes</string>
    <string>-o</string>
    <string>ConnectTimeout=10</string>
    <string>-L</string>
    <string>${FORWARD_SPEC}</string>
    <string>${SSH_HOST}</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>5</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>${LOG_PATH}</string>
  <key>StandardErrorPath</key>
  <string>${LOG_PATH}</string>
</dict>
</plist>
EOF
}

is_loaded() {
  launchctl print "${SERVICE_TARGET}" >/dev/null 2>&1
}

check_listener() {
  set +e
  local out
  out="$(lsof -nP -iTCP:"${LOCAL_PORT}" -sTCP:LISTEN 2>&1)"
  local rc=$?
  set -e
  if (( rc == 0 )); then
    printf '%s\n' "${out}"
    return 0
  fi
  return 1
}

case "${ACTION}" in
  status)
    echo "[t3-tunnel] label=${LABEL} forward=${FORWARD_SPEC} ssh_host=${SSH_HOST}"
    echo "[t3-tunnel] plist=${PLIST_PATH} ($( [[ -f "${PLIST_PATH}" ]] && echo "present" || echo "absent" ))"
    if is_loaded; then
      echo "[t3-tunnel] launchd: LOADED (${SERVICE_TARGET})"
      if print_out="$(launchctl print "${SERVICE_TARGET}" 2>/dev/null)"; then
        if summary_out="$(grep -E '^[[:space:]]*(state|pid|last exit code|runs) =' <<<"${print_out}")"; then
          printf '%s\n' "${summary_out}"
        fi
      fi
    else
      echo "[t3-tunnel] launchd: NOT LOADED (${SERVICE_TARGET})"
    fi
    if listener_out="$(check_listener)"; then
      echo "[t3-tunnel] listener on 127.0.0.1:${LOCAL_PORT}:"
      printf '%s\n' "${listener_out}"
    else
      echo "[t3-tunnel] listener on 127.0.0.1:${LOCAL_PORT}: NONE"
    fi
    set +e
    http_code="$(curl -sS -m 3 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${LOCAL_PORT}/" 2>&1)"
    curl_rc=$?
    set -e
    if (( curl_rc == 0 )); then
      echo "[t3-tunnel] http probe: HTTP ${http_code} at http://127.0.0.1:${LOCAL_PORT}/"
    else
      echo "[t3-tunnel] http probe: FAILED (rc=${curl_rc}: ${http_code})"
      exit 1
    fi
    ;;

  uninstall)
    if [[ "${DRY_RUN}" == "true" ]]; then
      echo "[dry-run] would bootout ${SERVICE_TARGET} (if loaded)"
      echo "[dry-run] would remove ${PLIST_PATH} (if present)"
      exit 0
    fi
    if is_loaded; then
      launchctl bootout "${SERVICE_TARGET}"
      echo "[t3-tunnel] unloaded ${SERVICE_TARGET}"
    else
      echo "[t3-tunnel] ${SERVICE_TARGET} was not loaded"
    fi
    if [[ -f "${PLIST_PATH}" ]]; then
      rm -f "${PLIST_PATH}"
      echo "[t3-tunnel] removed ${PLIST_PATH}"
    else
      echo "[t3-tunnel] ${PLIST_PATH} was not present"
    fi
    echo "[t3-tunnel] uninstall complete (log preserved at ${LOG_PATH})"
    ;;

  install)
    # Preflight clean-env SSH auth (matches launchd environment without SSH_AUTH_SOCK)
    echo "[t3-tunnel] preflight: testing clean-env SSH to ${SSH_HOST}..."
    env -i HOME="${HOME}" USER="${USER}" PATH="/usr/bin:/bin" \
      /usr/bin/ssh -o BatchMode=yes -o ControlMaster=no -o ControlPath=none -o ConnectTimeout=8 \
      "${SSH_HOST}" 'true'
    echo "[t3-tunnel] preflight: clean-env SSH ok"

    if [[ "${DRY_RUN}" == "true" ]]; then
      if listener_out="$(check_listener)"; then
        echo "[dry-run] WARNING: local port ${LOCAL_PORT} is currently in use:"
        printf '%s\n' "${listener_out}"
      else
        echo "[dry-run] ok: local port ${LOCAL_PORT} is free"
      fi
      tmp_plist="$(mktemp "${TMPDIR:-/tmp}/${LABEL}.XXXXXX")"
      trap 'rm -f "${tmp_plist}"' EXIT
      render_plist > "${tmp_plist}"
      plutil -lint "${tmp_plist}"
      echo "[dry-run] would write ${PLIST_PATH} (0644) and bootstrap ${SERVICE_TARGET}"
      echo "[dry-run] generated plist:"
      cat "${tmp_plist}"
      rm -f "${tmp_plist}"
      trap - EXIT
      exit 0
    fi

    # Boot out any existing instance of THIS label before checking local port conflict
    if is_loaded; then
      launchctl bootout "${SERVICE_TARGET}"
      sleep 0.5
    fi

    if listener_out="$(check_listener)"; then
      echo "[t3-tunnel] error: local port ${LOCAL_PORT} is already held by another process:" >&2
      printf '%s\n' "${listener_out}" >&2
      echo "[t3-tunnel] pick a free --local-port (e.g. 13773) or stop the conflicting listener first." >&2
      exit 1
    fi

    mkdir -p "${LAUNCH_AGENTS_DIR}" "${LOGS_DIR}"
    tmp_plist="$(mktemp "${LAUNCH_AGENTS_DIR}/.${LABEL}.tmp.XXXXXX")"
    trap 'rm -f "${tmp_plist}"' EXIT
    render_plist > "${tmp_plist}"
    plutil -lint "${tmp_plist}"
    chmod 0644 "${tmp_plist}"
    mv "${tmp_plist}" "${PLIST_PATH}"
    trap - EXIT
    echo "[t3-tunnel] wrote ${PLIST_PATH} (0644)"

    launchctl bootstrap "${DOMAIN}" "${PLIST_PATH}"
    echo "[t3-tunnel] bootstrapped ${SERVICE_TARGET}"

    # Bounded readiness wait (up to 15s)
    ready="false"
    for _ in $(seq 1 30); do
      set +e
      http_code="$(curl -sS -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${LOCAL_PORT}/" 2>/dev/null)"
      curl_rc=$?
      set -e
      if (( curl_rc == 0 )) && [[ "${http_code}" =~ ^[23][0-9][0-9]$ ]]; then
        ready="true"
        break
      fi
      sleep 0.5
    done

    if [[ "${ready}" != "true" ]]; then
      echo "[t3-tunnel] error: tunnel did not return HTTP 2xx/3xx on http://127.0.0.1:${LOCAL_PORT}/ within 15s" >&2
      if [[ -f "${LOG_PATH}" ]]; then
        echo "[t3-tunnel] recent log (${LOG_PATH}):" >&2
        tail -n 20 "${LOG_PATH}" >&2
      fi
      exit 1
    fi

    echo "[t3-tunnel] READY: http://127.0.0.1:${LOCAL_PORT}/ -> ${SSH_HOST} (${REMOTE_HOST}:${REMOTE_PORT}) [HTTP ${http_code}]"
    echo "[t3-tunnel] logs: ${LOG_PATH}"
    ;;
esac
