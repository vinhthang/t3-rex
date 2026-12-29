#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KIT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

MODE="dry-run"
WG_IP=""
T3_PORT="3773"
INSTALL_DIR="${HOME}/.local/bin"
T3_HOME="${T3CODE_HOME:-${HOME}/.t3}"

usage() {
  cat <<'EOF'
Usage: bootstrap-linux-hub.sh [--dry-run | --apply] --wg-ip <WIREGUARD_IP> [--port 3773] [--install-dir ~/.local/bin]

Preview-by-default installer for co-locating t3code.service, rex server, and t3-rex
on a dedicated Linux WireGuard hub (zero Python/Node/jq dependencies).

Options:
  --dry-run             Preview every check and planned change without modifying the host (default)
  --apply               Install t3-rex, write ~/.t3/service.env (0600), and start/restart services
  --wg-ip IP            Required WireGuard IPv4 address on this hub (sets T3CODE_HOST=<IP>)
  --port PORT           TCP port for t3code.service (default: 3773)
  --install-dir DIR     Destination for the static t3-rex binary (default: ~/.local/bin)
  -h, --help            Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run)
      MODE="dry-run"
      shift
      ;;
    --apply)
      MODE="apply"
      shift
      ;;
    --wg-ip)
      WG_IP="${2:-}"
      shift 2
      ;;
    --port)
      T3_PORT="${2:-}"
      shift 2
      ;;
    --install-dir)
      INSTALL_DIR="${2:-}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "[bootstrap] unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "${WG_IP}" ]]; then
  echo "[bootstrap] error: --wg-ip <WIREGUARD_IP> is required" >&2
  usage >&2
  exit 2
fi

valid_ipv4() {
  local ip="$1"
  if ! [[ "${ip}" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then
    return 1
  fi
  local -a octets=()
  IFS='.' read -r -a octets <<<"${ip}"
  local oct=""
  for oct in "${octets[@]}"; do
    if (( 10#${oct} < 0 || 10#${oct} > 255 )); then
      return 1
    fi
  done
  return 0
}

if ! valid_ipv4 "${WG_IP}"; then
  echo "[bootstrap] error: invalid IPv4 address for --wg-ip: ${WG_IP}" >&2
  exit 2
fi

# A leading zero would make bash arithmetic parse the port as octal.
if ! [[ "${T3_PORT}" =~ ^[1-9][0-9]{0,4}$ ]] || (( T3_PORT > 65535 )); then
  echo "[bootstrap] error: invalid TCP port: ${T3_PORT}" >&2
  exit 2
fi

if [[ "${INSTALL_DIR}" != /* ]]; then
  echo "[bootstrap] error: --install-dir must be an absolute path: ${INSTALL_DIR}" >&2
  exit 2
fi

if [[ "$(id -u)" -eq 0 ]]; then
  echo "[bootstrap] error: never run T3 Code or Rex setup as root; run as your normal login user" >&2
  exit 1
fi

OS_NAME="$(uname -s)"
ARCH_RAW="$(uname -m)"
case "${ARCH_RAW}" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "[bootstrap] error: unsupported architecture: ${ARCH_RAW}" >&2
    exit 1
    ;;
esac

if [[ "${MODE}" == "apply" && "${OS_NAME}" != "Linux" ]]; then
  echo "[bootstrap] error: --apply targets a Linux systemd hub (detected ${OS_NAME}); use --dry-run to preview elsewhere" >&2
  exit 1
fi

PREBUILT_BIN="${KIT_ROOT}/dist/t3-rex-linux-${ARCH}"
SERVICE_ENV="${T3_HOME}/service.env"
SETTINGS_JSON="${T3_HOME}/userdata/settings.json"

echo "[bootstrap] mode=${MODE} host_os=${OS_NAME} arch=${ARCH} wg_ip=${WG_IP} port=${T3_PORT}"

# 1. Dependency & interface preflight
for bin in git rex t3; do
  if command -v "${bin}" >/dev/null 2>&1; then
    echo "[preflight] ok: ${bin} -> $(command -v "${bin}")"
  else
    if [[ "${MODE}" == "apply" ]]; then
      echo "[preflight] missing required binary: ${bin}" >&2
      exit 1
    else
      echo "[preflight] warn (dry-run): ${bin} not found on PATH"
    fi
  fi
done

if [[ "${OS_NAME}" == "Linux" ]] && command -v ip >/dev/null 2>&1; then
  ip_addrs="$(ip -o -4 addr show)"
  if grep -Fq " ${WG_IP}/" <<<"${ip_addrs}"; then
    echo "[preflight] ok: ${WG_IP} is assigned to a local interface"
  else
    echo "[preflight] error: ${WG_IP} is not assigned to any local IPv4 interface on this host" >&2
    if [[ "${MODE}" == "apply" ]]; then
      exit 1
    fi
  fi
else
  echo "[preflight] note: skipping Linux 'ip -o -4 addr' check on ${OS_NAME}"
fi

# 2. Check systemd user linger on Linux
if [[ "${OS_NAME}" == "Linux" ]] && command -v loginctl >/dev/null 2>&1; then
  linger_val="$(loginctl show-user "$(id -un)" --property=Linger --value 2>/dev/null || echo "unknown")"
  if [[ "${linger_val}" == "yes" ]]; then
    echo "[preflight] ok: systemd linger enabled for $(id -un)"
  else
    echo "[preflight] warn: systemd linger is '${linger_val}'. Run: sudo loginctl enable-linger \"\$(id -un)\""
  fi
fi

# 3. Audit Linux usageAccess safety (keeps Linux claudeResetCredits path inactive)
if [[ -f "${SETTINGS_JSON}" ]]; then
  if grep -Eq '"usageAccess"[[:space:]]*:[[:space:]]*"allowed"' "${SETTINGS_JSON}"; then
    echo "[preflight] WARNING: ${SETTINGS_JSON} has usageAccess=allowed; unset/disable it on Linux to avoid spoofed claude-cli reset-credit headers"
  else
    echo "[preflight] ok: usageAccess not enabled in ${SETTINGS_JSON}"
  fi
fi

# 4. Select binary source
if [[ -x "${PREBUILT_BIN}" ]]; then
  echo "[install] binary source: prebuilt ${PREBUILT_BIN}"
elif command -v go >/dev/null 2>&1; then
  echo "[install] binary source: will compile from ${KIT_ROOT}/cmd/t3-rex via go build"
else
  echo "[install] error: neither ${PREBUILT_BIN} nor 'go' compiler found; run scripts/build-dist.sh first" >&2
  if [[ "${MODE}" == "apply" ]]; then
    exit 1
  fi
fi

if [[ "${MODE}" == "dry-run" ]]; then
  echo "[dry-run] would install t3-rex -> ${INSTALL_DIR}/t3-rex (0755) and run --self-test"
  echo "[dry-run] would merge T3CODE_HOST=${WG_IP}, T3CODE_PORT=${T3_PORT}, DO_NOT_TRACK=1 into ${SERVICE_ENV} (0600)"
  echo "[dry-run] would write ~/.config/systemd/user/t3code.service.d/path.conf adding ${INSTALL_DIR} to systemd PATH"
  echo "[dry-run] would ensure 'rex skill setup', 'rex server start', and 't3 service install' / 't3 service restart'"
  echo "[dry-run] complete (no host files modified). Re-run with --apply on the Linux hub."
  exit 0
fi

# --- Apply Phase (Linux Hub Only) ---
mkdir -p "${INSTALL_DIR}" "${T3_HOME}"

if [[ -x "${PREBUILT_BIN}" ]]; then
  install -m 0755 "${PREBUILT_BIN}" "${INSTALL_DIR}/t3-rex"
else
  (
    cd "${KIT_ROOT}"
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${INSTALL_DIR}/t3-rex" ./cmd/t3-rex
  )
  chmod 0755 "${INSTALL_DIR}/t3-rex"
fi

"${INSTALL_DIR}/t3-rex" --self-test

# Atomically merge managed keys into ~/.t3/service.env preserving unrelated keys
tmp_env="$(mktemp "${T3_HOME}/service.env.tmp.XXXXXX")"
trap 'rm -f "${tmp_env}"' EXIT
if [[ -f "${SERVICE_ENV}" ]]; then
  set +e
  grep -Ev '^(T3CODE_HOST|T3CODE_PORT|T3CODE_LAN|DO_NOT_TRACK)=' "${SERVICE_ENV}" > "${tmp_env}"
  grep_rc=$?
  set -e
  if (( grep_rc > 1 )); then
    echo "[apply] error: failed reading ${SERVICE_ENV} (grep exit ${grep_rc})" >&2
    exit 1
  fi
fi
{
  echo "T3CODE_HOST=${WG_IP}"
  echo "T3CODE_PORT=${T3_PORT}"
  echo "DO_NOT_TRACK=1"
} >> "${tmp_env}"
chmod 0600 "${tmp_env}"
mv "${tmp_env}" "${SERVICE_ENV}"
trap - EXIT
echo "[apply] updated ${SERVICE_ENV} (0600)"

if [[ ! -f "${HOME}/.agents/skills/rex/SKILL.md" ]]; then
  rex skill setup
fi

if rex server status --autostart=false >/dev/null 2>&1; then
  echo "[apply] ok: rex server already running (leaving untouched)"
else
  rex server start
fi

# Ensure systemd user unit PATH prepends INSTALL_DIR while preserving existing systemd/login PATH entries
build_systemd_path() {
  local systemd_path=""
  local env_dump=""
  local line=""
  if command -v systemctl >/dev/null 2>&1; then
    if env_dump="$(systemctl --user show-environment 2>/dev/null)"; then
      while IFS= read -r line; do
        if [[ "${line}" == PATH=* ]]; then
          systemd_path="${line#PATH=}"
          break
        fi
      done <<<"${env_dump}"
    fi
  fi

  local combined="${INSTALL_DIR}:${systemd_path}:${PATH:-}:/usr/local/go/bin:/usr/local/bin:/usr/local/sbin:/usr/bin:/usr/sbin:/bin:/sbin"
  local -a raw_entries=()
  IFS=':' read -r -a raw_entries <<<"${combined}"

  local merged=""
  local entry=""
  for entry in "${raw_entries[@]}"; do
    [[ -z "${entry}" || "${entry}" != /* ]] && continue
    entry="${entry//%/%%}"
    case ":${merged}:" in
      *":${entry}:"*) ;;
      *)
        if [[ -z "${merged}" ]]; then
          merged="${entry}"
        else
          merged="${merged}:${entry}"
        fi
        ;;
    esac
  done
  printf '%s\n' "${merged}"
}

DROPIN_DIR="${HOME}/.config/systemd/user/t3code.service.d"
mkdir -p "${DROPIN_DIR}"
MERGED_PATH="$(build_systemd_path)"
tmp_dropin="$(mktemp "${DROPIN_DIR}/.path.conf.tmp.XXXXXX")"
trap 'rm -f "${tmp_dropin}"' EXIT
cat > "${tmp_dropin}" <<EOF
[Service]
Environment="PATH=${MERGED_PATH}"
EOF
chmod 0644 "${tmp_dropin}"
mv "${tmp_dropin}" "${DROPIN_DIR}/path.conf"
trap - EXIT
systemctl --user daemon-reload
echo "[apply] updated ${DROPIN_DIR}/path.conf"

if systemctl --user cat t3code.service >/dev/null 2>&1; then
  t3 service restart
else
  t3 service install
fi

echo "[apply] done. Next manual hardening steps on this Linux hub:"
echo "  1. Ensure linger is enabled:  sudo loginctl enable-linger \"\$(id -un)\""
echo "  2. Enable OOM protection:     t3 service protect && t3 service restart"
echo "  3. Headless browser sandbox:  sudo t3 browser setup"
echo "  4. Pair thin clients:         t3 pair   (open http://${WG_IP}:${T3_PORT}/... in T3 Desktop on Mac)"
