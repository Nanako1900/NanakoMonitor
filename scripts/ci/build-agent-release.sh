#!/usr/bin/env bash
# scripts/ci/build-agent-release.sh
#
# 构建 Agent 发布产物（linux/amd64、linux/arm64 静态二进制与 SHA256 校验文件）。
# 契约依据：docs/contracts/agent-install.md §2.1、§5.1（AC-50）。
#
# 接口约定（已固定，供 .github/workflows/release.yml 与端到端脚本调用）：
#   参数（优先级高于同名环境变量）：
#     --version <tag>   必填（或设 RELEASE_VERSION），匹配 ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$
#     --out-dir <dir>   选填（或设 RELEASE_OUT_DIR，默认 bin/release）
#     -h, --help        输出用法说明并正常退出
#
#   环境变量：
#     RELEASE_VERSION   等同 --version
#     RELEASE_OUT_DIR   等同 --out-dir（默认 bin/release）
#
#   产物路径（NNK-16 实现后在 <out-dir>/ 下生成）：
#     <out-dir>/nanako-agent-linux-amd64
#     <out-dir>/nanako-agent-linux-arm64
#     <out-dir>/checksums.txt   （标准 sha256sum 格式：<64位十六进制哈希>  <裸文件名>）

set -euo pipefail

VERSION_REGEX='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

usage() {
  cat <<'EOF'
Usage: ./scripts/ci/build-agent-release.sh --version <vX.Y.Z> [--out-dir <dir>]

Options:
  --version <tag>   Release version tag matching ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$
                    (falls back to $RELEASE_VERSION)
  --out-dir <dir>   Output directory for binaries and checksums.txt
                    (falls back to $RELEASE_OUT_DIR, default: bin/release)
  -h, --help        Show this help message and exit
EOF
}

VERSION="${RELEASE_VERSION:-}"
OUT_DIR="${RELEASE_OUT_DIR:-bin/release}"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      if [ "$#" -lt 2 ]; then
        echo "error: --version requires a value" >&2
        exit 2
      fi
      VERSION="$2"
      shift 2
      ;;
    --out-dir)
      if [ "$#" -lt 2 ]; then
        echo "error: --out-dir requires a value" >&2
        exit 2
      fi
      OUT_DIR="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -z "$VERSION" ]; then
  echo "error: release version is required (--version or RELEASE_VERSION)" >&2
  exit 2
fi

if [[ ! "$VERSION" =~ $VERSION_REGEX ]]; then
  echo "error: invalid release version '$VERSION' (must match $VERSION_REGEX)" >&2
  exit 2
fi

if [ -z "$OUT_DIR" ]; then
  echo "error: --out-dir must not be empty" >&2
  exit 2
fi

# --- NNK-16 实现区（参数解析与版本标签校验已由 scripts/ci/scripts_test.go 守护，请保留上方接口） ---

if ! command -v go >/dev/null 2>&1; then
  echo "error: 'go' command not found in PATH" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
mkdir -p "$OUT_DIR"
ABS_OUT_DIR="$(cd "$OUT_DIR" && pwd)"

LDFLAGS="-s -w -X github.com/Nanako1900/NanakoMonitor/internal/version.Version=${VERSION}"

for ARCH in amd64 arm64; do
  BIN_FILE="${ABS_OUT_DIR}/nanako-agent-linux-${ARCH}"
  echo "Building nanako-agent (${VERSION}) for linux/${ARCH} -> ${BIN_FILE}"
  (
    cd "$REPO_ROOT"
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build \
      -trimpath \
      -ldflags="$LDFLAGS" \
      -o "$BIN_FILE" \
      ./cmd/nanako-agent
  )
  chmod 0755 "$BIN_FILE"
  if [ ! -s "$BIN_FILE" ]; then
    echo "error: built binary '${BIN_FILE}' is missing or empty" >&2
    exit 1
  fi
done

(
  cd "$ABS_OUT_DIR"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum nanako-agent-linux-amd64 nanako-agent-linux-arm64 > checksums.txt
    sha256sum -c checksums.txt
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 nanako-agent-linux-amd64 nanako-agent-linux-arm64 > checksums.txt
    shasum -a 256 -c checksums.txt
  else
    echo "error: neither sha256sum nor shasum found in PATH" >&2
    exit 1
  fi
)

echo "Agent release artifacts ready in ${ABS_OUT_DIR} (version=${VERSION})"
