#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KIT_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${KIT_ROOT}/dist"

mkdir -p "${DIST_DIR}"

TARGETS=(
  "linux amd64"
  "linux arm64"
  "darwin arm64"
)

for target in "${TARGETS[@]}"; do
  read -r goos goarch <<<"${target}"
  out="${DIST_DIR}/t3-rex-${goos}-${goarch}"
  echo "[build-dist] compiling ${goos}/${goarch} -> ${out}"
  (
    cd "${KIT_ROOT}"
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" \
      go build -trimpath -ldflags="-s -w" -o "${out}" ./cmd/t3-rex
  )
  chmod 0755 "${out}"
done

(
  cd "${DIST_DIR}"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum t3-rex-* > SHA256SUMS
  else
    shasum -a 256 t3-rex-* > SHA256SUMS
  fi
)

echo "[build-dist] built artifacts:"
ls -lh "${DIST_DIR}"/t3-rex-* "${DIST_DIR}/SHA256SUMS"
