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
# NNK-16 需在此实现：
#   1. 检查 GH_TOKEN 与 REPO 非空，检查 "$OUT_DIR" 下存在 nanako-agent-linux-amd64、
#      nanako-agent-linux-arm64、checksums.txt，并在 "$OUT_DIR" 内执行 sha256sum -c checksums.txt。
#   2. 使用 runner 内置的 gh CLI 发布（幂等支持重跑）：
#      - 若 gh release view "$TAG" --repo "$REPO" 已存在：
#          gh release upload "$TAG" <3个文件> --clobber --repo "$REPO"
#      - 否则：
#          带连字符的预发布标签（如 v0.1.0-rc.1）附加 --prerelease，调用
#          gh release create "$TAG" <3个文件> --verify-tag --generate-notes --repo "$REPO"
echo "[placeholder] publish-agent-release.sh: 由 NNK-16 实现（tag=${TAG}, out_dir=${OUT_DIR}, repo=${REPO:-<unset>}, target=${TARGET_SHA:-<unset>}）"
