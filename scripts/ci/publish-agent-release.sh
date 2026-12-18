#!/usr/bin/env bash
# scripts/ci/publish-agent-release.sh
#
# 校验已构建的 Agent 产物并发布到 GitHub Releases。
# 契约依据：docs/contracts/agent-install.md §5.1（AC-50）。
#
# 接口约定（已固定，供 .github/workflows/release.yml 调用）：
#   参数（优先级高于同名环境变量）：
#     --tag <tag>       必填（或设 RELEASE_TAG），匹配 ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$
#     --out-dir <dir>   选填（或设 RELEASE_OUT_DIR，默认 bin/release）
#     -h, --help        输出用法说明并正常退出
#
#   环境变量：
#     GH_TOKEN          发布阶段必填（GitHub Actions 传入 ${{ github.token }}，需 contents: write）
#     RELEASE_REPO      选填，owner/repo（默认读取 GitHub Actions 内置 $GITHUB_REPOSITORY）
#     RELEASE_TARGET    选填，目标提交 SHA（默认读取 GitHub Actions 内置 $GITHUB_SHA）
#     RELEASE_TAG       等同 --tag
#     RELEASE_OUT_DIR   等同 --out-dir（默认 bin/release）
#
#   输入与发布产物路径：
#     读取：
#       <out-dir>/nanako-agent-linux-amd64
#       <out-dir>/nanako-agent-linux-arm64
#       <out-dir>/checksums.txt
#     发布目标：
#       https://github.com/<owner>/<repo>/releases/tag/<tag>
#       下载地址：https://github.com/<owner>/<repo>/releases/download/<tag>/<filename>

set -euo pipefail

VERSION_REGEX='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

usage() {
  cat <<'EOF'
Usage: ./scripts/ci/publish-agent-release.sh --tag <vX.Y.Z> [--out-dir <dir>]

Options:
  --tag <tag>       Git release tag matching ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$
                    (falls back to $RELEASE_TAG)
  --out-dir <dir>   Directory containing built agent binaries and checksums.txt
                    (falls back to $RELEASE_OUT_DIR, default: bin/release)
  -h, --help        Show this help message and exit
EOF
}

TAG="${RELEASE_TAG:-}"
OUT_DIR="${RELEASE_OUT_DIR:-bin/release}"
REPO="${RELEASE_REPO:-${GITHUB_REPOSITORY:-}}"
TARGET_SHA="${RELEASE_TARGET:-${GITHUB_SHA:-}}"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --tag)
      if [ "$#" -lt 2 ]; then
        echo "error: --tag requires a value" >&2
        exit 2
      fi
      TAG="$2"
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

if [ -z "$TAG" ]; then
  echo "error: release tag is required (--tag or RELEASE_TAG)" >&2
  exit 2
fi

if [[ ! "$TAG" =~ $VERSION_REGEX ]]; then
  echo "error: invalid release tag '$TAG' (must match $VERSION_REGEX)" >&2
  exit 2
fi

if [ -z "$OUT_DIR" ]; then
  echo "error: --out-dir must not be empty" >&2
  exit 2
fi

# --- NNK-16 实现区（参数解析与版本标签校验已由 scripts/ci/scripts_test.go 守护，请保留上方接口） ---

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
VERSION_GO_FILE="${REPO_ROOT}/internal/version/version.go"
if [ ! -f "$VERSION_GO_FILE" ]; then
  echo "error: version source file '$VERSION_GO_FILE' not found" >&2
  exit 1
fi

SOURCE_VERSION="$(sed -nE 's/^[[:space:]]*(var|const)[[:space:]]+Version([[:space:]]+string)?[[:space:]]*=[[:space:]]*"([^"]+)".*$/\3/p' "$VERSION_GO_FILE" | head -n 1)"
if [ -z "$SOURCE_VERSION" ]; then
  echo "error: failed to parse Version from '$VERSION_GO_FILE'" >&2
  exit 1
fi

if [ "$TAG" != "$SOURCE_VERSION" ]; then
  echo "error: release tag '$TAG' does not match Version '$SOURCE_VERSION' in internal/version/version.go; update internal/version/version.go before pushing tag" >&2
  exit 1
fi

if [ -z "${GH_TOKEN:-}" ]; then
  echo "error: GH_TOKEN environment variable is required to publish a release" >&2
  exit 1
fi

if [ -z "$REPO" ]; then
  echo "error: repository is required (RELEASE_REPO or GITHUB_REPOSITORY)" >&2
  exit 1
fi
if [[ ! "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  echo "error: invalid repository format '$REPO' (expected owner/repo)" >&2
  exit 1
fi

if [ -n "$TARGET_SHA" ] && [[ ! "$TARGET_SHA" =~ ^[0-9a-fA-F]{40}$ ]]; then
  echo "error: invalid RELEASE_TARGET '$TARGET_SHA' (expected 40-char hex commit SHA)" >&2
  exit 1
fi

if ! command -v gh >/dev/null 2>&1; then
  echo "error: 'gh' CLI not found in PATH" >&2
  exit 1
fi

if [ ! -d "$OUT_DIR" ]; then
  echo "error: artifact directory '$OUT_DIR' does not exist" >&2
  exit 1
fi
ABS_OUT_DIR="$(cd "$OUT_DIR" && pwd)"

AMD64_BIN="${ABS_OUT_DIR}/nanako-agent-linux-amd64"
ARM64_BIN="${ABS_OUT_DIR}/nanako-agent-linux-arm64"
CHECKSUMS_FILE="${ABS_OUT_DIR}/checksums.txt"

for artifact in "$AMD64_BIN" "$ARM64_BIN" "$CHECKSUMS_FILE"; do
  if [ ! -s "$artifact" ]; then
    echo "error: required release artifact '$artifact' is missing or empty" >&2
    exit 1
  fi
done

# 校验 checksums.txt 行数与格式严格符合 agent-install.md §5.1，并在目录内做哈希自检
if ! awk '
  {
    if ($0 !~ /^[0-9a-fA-F]{64}  nanako-agent-linux-(amd64|arm64)$/) exit 1
    seen[$2]++
    total++
  }
  END {
    if (total != 2 || seen["nanako-agent-linux-amd64"] != 1 || seen["nanako-agent-linux-arm64"] != 1) exit 1
  }
' "$CHECKSUMS_FILE"; then
  echo "error: '$CHECKSUMS_FILE' format invalid (expected exact SHA256 entries for linux amd64 and arm64)" >&2
  exit 1
fi

(
  cd "$ABS_OUT_DIR"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c checksums.txt
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -c checksums.txt
  else
    echo "error: neither sha256sum nor shasum found in PATH" >&2
    exit 1
  fi
)

# 防止重跑替换已公开的 Release 产物（NNK-23 审查要求：Release 已存在时直接失败，不使用 --clobber 覆盖）
if gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then
  echo "error: GitHub Release '$TAG' already exists in '$REPO'; refusing to overwrite published release artifacts" >&2
  exit 1
fi

CREATE_ARGS=(
  "$TAG"
  "$AMD64_BIN"
  "$ARM64_BIN"
  "$CHECKSUMS_FILE"
  --repo "$REPO"
  --title "$TAG"
  --verify-tag
  --generate-notes
)

if [ -n "$TARGET_SHA" ]; then
  CREATE_ARGS+=(--target "$TARGET_SHA")
fi

if [[ "$TAG" == *-* ]]; then
  CREATE_ARGS+=(--prerelease)
fi

echo "Publishing GitHub Release ${TAG} to ${REPO}..."
gh release create "${CREATE_ARGS[@]}"
echo "Successfully published GitHub Release ${TAG} (${REPO})."
