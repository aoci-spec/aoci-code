#!/usr/bin/env bash
# Verified AOCI-CODE release installer for Linux and macOS.
#
# Downloads one signed-release platform archive and SHA256SUMS from
# https://github.com/aoci-spec/aoci-code/releases, verifies the archive's
# SHA-256 fail-closed before extraction (and optionally verifies the Cosign
# signature bundle on SHA256SUMS with --verify-cosign), then installs the
# single `aoci` binary atomically into the target directory.
set -euo pipefail

REPOSITORY="aoci-spec/aoci-code"
OIDC_ISSUER="https://token.actions.githubusercontent.com"
VERSION="${AOCI_VERSION:-}"
INSTALL_DIR="${AOCI_INSTALL_DIR:-${HOME}/.local/bin}"
BASE_URL="${AOCI_RELEASE_BASE_URL:-}"
VERIFY_COSIGN=0

usage() {
  cat <<'EOF'
Usage: install.sh [options]

Options:
  --version <vX.Y.Z>  Install a specific release tag (default: latest GitHub release)
  --dir <path>        Target directory for the aoci binary (default: ~/.local/bin)
  --verify-cosign     Also verify SHA256SUMS.sigstore.json with cosign before checksum check
  --base-url <url>    Override release asset base URL (for offline mirrors or testing)
  -h, --help          Show this help text

Environment overrides:
  AOCI_VERSION, AOCI_INSTALL_DIR, AOCI_RELEASE_BASE_URL
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || { echo "install.sh: --version requires an argument" >&2; exit 2; }
      VERSION="$2"
      shift 2
      ;;
    --dir)
      [ "$#" -ge 2 ] || { echo "install.sh: --dir requires an argument" >&2; exit 2; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --verify-cosign)
      VERIFY_COSIGN=1
      shift
      ;;
    --base-url)
      [ "$#" -ge 2 ] || { echo "install.sh: --base-url requires an argument" >&2; exit 2; }
      BASE_URL="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "install.sh: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

detect_os() {
  case "$(uname -s)" in
    Linux)  echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "install.sh: unsupported operating system: $(uname -s) (use scripts/install.ps1 on Windows)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)
      echo "install.sh: unsupported CPU architecture: $(uname -m)" >&2
      exit 1
      ;;
  esac
}

fetch_to() {
  local url="$1"
  local dest="$2"
  case "$url" in
    file://*)
      local src="${url#file://}"
      if [ ! -f "$src" ]; then
        echo "install.sh: local file not found: ${src}" >&2
        exit 1
      fi
      cp "$src" "$dest"
      return 0
      ;;
    https://*)
      ;;
    *)
      echo "install.sh: refusing unsupported URL scheme (only https:// and file:// are allowed): ${url}" >&2
      exit 1
      ;;
  esac
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 -o "$dest" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -q --https-only --secure-protocol=TLSv1_2 -O "$dest" "$url"
  else
    echo "install.sh: neither curl nor wget is installed" >&2
    exit 1
  fi
}

compute_sha256() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    echo "install.sh: neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

resolve_latest_tag() {
  local api_url="https://api.github.com/repos/${REPOSITORY}/releases/latest"
  local meta="${STAGE_DIR}/latest-release.json"
  fetch_to "$api_url" "$meta"
  local tag
  tag="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$meta" | head -n 1)"
  rm -f "$meta"
  if [ -z "$tag" ]; then
    echo "install.sh: could not determine latest release tag from ${api_url}" >&2
    exit 1
  fi
  echo "$tag"
}

OS="$(detect_os)"
ARCH="$(detect_arch)"

STAGE_DIR="$(mktemp -d)"
TMP_DEST=""
cleanup() {
  rm -rf "$STAGE_DIR"
  if [ -n "$TMP_DEST" ] && [ -e "$TMP_DEST" ]; then
    rm -f "$TMP_DEST"
  fi
}
trap cleanup EXIT

if [ -z "$VERSION" ]; then
  if [ -n "$BASE_URL" ]; then
    echo "install.sh: --version is required when --base-url is set" >&2
    exit 2
  fi
  VERSION="$(resolve_latest_tag)"
fi

case "$VERSION" in
  v*) TAG="$VERSION"; NUM_VERSION="${VERSION#v}" ;;
  *)  TAG="v${VERSION}"; NUM_VERSION="$VERSION" ;;
esac

if ! printf '%s' "$NUM_VERSION" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
  echo "install.sh: invalid release version: ${VERSION}" >&2
  exit 2
fi

ARCHIVE="aoci_${NUM_VERSION}_${OS}_${ARCH}.tar.gz"
if [ -n "$BASE_URL" ]; then
  case "$BASE_URL" in
    https://*|file://*)
      DOWNLOAD_BASE="${BASE_URL%/}"
      ;;
    *)
      echo "install.sh: --base-url must use https:// or file://: ${BASE_URL}" >&2
      exit 2
      ;;
  esac
else
  DOWNLOAD_BASE="https://github.com/${REPOSITORY}/releases/download/${TAG}"
fi

echo "Downloading ${ARCHIVE} and SHA256SUMS (${TAG})..."
fetch_to "${DOWNLOAD_BASE}/SHA256SUMS" "${STAGE_DIR}/SHA256SUMS"
fetch_to "${DOWNLOAD_BASE}/${ARCHIVE}" "${STAGE_DIR}/${ARCHIVE}"

if [ "$VERIFY_COSIGN" -eq 1 ]; then
  if ! command -v cosign >/dev/null 2>&1; then
    echo "install.sh: --verify-cosign requested, but cosign is not installed" >&2
    exit 1
  fi
  fetch_to "${DOWNLOAD_BASE}/SHA256SUMS.sigstore.json" "${STAGE_DIR}/SHA256SUMS.sigstore.json"
  CERT_IDENTITY="https://github.com/${REPOSITORY}/.github/workflows/release.yml@refs/tags/${TAG}"
  cosign verify-blob \
    --bundle "${STAGE_DIR}/SHA256SUMS.sigstore.json" \
    --certificate-identity "$CERT_IDENTITY" \
    --certificate-oidc-issuer "$OIDC_ISSUER" \
    "${STAGE_DIR}/SHA256SUMS"
fi

MATCH_COUNT="$(awk -v target="$ARCHIVE" '$2 == target { count++ } END { print count+0 }' "${STAGE_DIR}/SHA256SUMS")"
if [ "$MATCH_COUNT" -ne 1 ]; then
  echo "install.sh: expected exactly one SHA256SUMS entry for ${ARCHIVE}, found ${MATCH_COUNT}" >&2
  exit 1
fi
EXPECTED_SHA="$(awk -v target="$ARCHIVE" '$2 == target { print tolower($1) }' "${STAGE_DIR}/SHA256SUMS")"
ACTUAL_SHA="$(compute_sha256 "${STAGE_DIR}/${ARCHIVE}" | tr '[:upper:]' '[:lower:]')"
if [ -z "$EXPECTED_SHA" ] || [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
  echo "install.sh: SHA-256 mismatch for ${ARCHIVE}" >&2
  echo "  expected: ${EXPECTED_SHA}" >&2
  echo "  actual:   ${ACTUAL_SHA}" >&2
  exit 1
fi
echo "Verified SHA-256: ${ACTUAL_SHA}"

EXTRACT_DIR="${STAGE_DIR}/extract"
mkdir -p "$EXTRACT_DIR"
tar -xzf "${STAGE_DIR}/${ARCHIVE}" -C "$EXTRACT_DIR" aoci

EXTRACTED_BIN="${EXTRACT_DIR}/aoci"
if [ ! -f "$EXTRACTED_BIN" ] || [ -L "$EXTRACTED_BIN" ]; then
  echo "install.sh: archive ${ARCHIVE} did not yield a regular aoci binary" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
INSTALL_DIR="$(cd "$INSTALL_DIR" && pwd)"
INSTALLED_BIN="${INSTALL_DIR}/aoci"
if [ -d "$INSTALLED_BIN" ]; then
  echo "install.sh: destination path is a directory: ${INSTALLED_BIN}" >&2
  exit 1
fi
TMP_DEST="$(mktemp "${INSTALL_DIR}/.aoci.install.XXXXXX")"
cp "$EXTRACTED_BIN" "$TMP_DEST"
chmod 0755 "$TMP_DEST"
mv -f "$TMP_DEST" "$INSTALLED_BIN"
TMP_DEST=""

echo "Installed: ${INSTALLED_BIN}"
"$INSTALLED_BIN" --version
