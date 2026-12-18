#!/usr/bin/env bash
# scripts/ci/test-agent-install-e2e.sh
#
# 在 Ubuntu GitHub Actions runner（具备 systemd 与免密 sudo root）上执行
# Agent 安装、原地重装/升级、校验失败保护与卸载端到端验证。
# 契约依据：docs/contracts/agent-install.md §2–§4（AC-11、AC-16、AC-17、AC-18、AC-19、AC-45）。
#
# 接口约定（已固定，供 .github/workflows/agent-install-e2e.yml 调用）：
#   参数（优先级高于同名环境变量）：
#     --version <tag>          初始安装版本标签（默认 $E2E_VERSION 或 v0.0.0-e2e）
#     --upgrade-version <tag>  原地重装/升级版本标签（默认 $E2E_UPGRADE_VERSION 或 v0.0.1-e2e）
#     --work-dir <dir>         工作与产物根目录（默认 $E2E_WORK_DIR 或 bin/e2e）
#     --panel-port <port>      本地面板监听端口（默认 $E2E_PANEL_PORT 或 18080）
#     --release-port <port>    本地模拟 Release 静态 HTTP 服务端口（默认 $E2E_RELEASE_PORT 或 18081）
#     --oauth-port <port>      本地假 OAuth 服务端口（默认 $E2E_OAUTH_PORT 或 18082）
#     -h, --help               输出用法说明并正常退出
#
#   环境变量：
#     E2E_VERSION              等同 --version（默认 v0.0.0-e2e）
#     E2E_UPGRADE_VERSION      等同 --upgrade-version（默认 v0.0.1-e2e）
#     E2E_WORK_DIR             等同 --work-dir（默认 bin/e2e）
#     E2E_PANEL_PORT           等同 --panel-port（默认 18080）
#     E2E_RELEASE_PORT         等同 --release-port（默认 18081）
#     E2E_OAUTH_PORT           等同 --oauth-port（默认 18082）
#
#   本地构建产物与系统路径：
#     <work-dir>/releases/<version>/nanako-agent-linux-{amd64,arm64}
#     <work-dir>/releases/<version>/checksums.txt
#     <work-dir>/releases/<upgrade-version>/nanako-agent-linux-{amd64,arm64}
#     <work-dir>/releases/<upgrade-version>/checksums.txt
#     <work-dir>/bin/nanako-server、fakeoauth
#     <work-dir>/data/monitor.db
#     <work-dir>/logs/
#     系统安装路径（由 sudo sh ./scripts/install.sh 写入、sudo sh ./scripts/uninstall.sh 清理）：
#       /usr/local/bin/nanako-agent
#       /etc/nanako-monitor/agent.env
#       /etc/systemd/system/nanako-agent.service

set -euo pipefail

VERSION_REGEX='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

usage() {
  cat <<'EOF'
Usage: ./scripts/ci/test-agent-install-e2e.sh [options]

Options:
  --version <tag>          Initial agent version tag (default: $E2E_VERSION or v0.0.0-e2e)
  --upgrade-version <tag>  Upgrade agent version tag (default: $E2E_UPGRADE_VERSION or v0.0.1-e2e)
  --work-dir <dir>         Working directory for local release HTTP root, panel DB, and logs
                           (default: $E2E_WORK_DIR or bin/e2e)
  --panel-port <port>      Local TCP port for nanako-server (default: $E2E_PANEL_PORT or 18080)
  --release-port <port>    Local TCP port for simulated release HTTP server
                           (default: $E2E_RELEASE_PORT or 18081)
  --oauth-port <port>      Local TCP port for fakeoauth server (default: $E2E_OAUTH_PORT or 18082)
  -h, --help               Show this help message and exit
EOF
}

validate_port() {
  local name="$1"
  local value="$2"
  if [[ ! "$value" =~ ^[0-9]+$ ]] || [ "$value" -lt 1 ] || [ "$value" -gt 65535 ]; then
    echo "error: $name must be an integer between 1 and 65535 (got '$value')" >&2
    exit 2
  fi
}

VERSION="${E2E_VERSION:-v0.0.0-e2e}"
UPGRADE_VERSION="${E2E_UPGRADE_VERSION:-v0.0.1-e2e}"
WORK_DIR="${E2E_WORK_DIR:-bin/e2e}"
PANEL_PORT="${E2E_PANEL_PORT:-18080}"
RELEASE_PORT="${E2E_RELEASE_PORT:-18081}"
OAUTH_PORT="${E2E_OAUTH_PORT:-18082}"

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
    --upgrade-version)
      if [ "$#" -lt 2 ]; then
        echo "error: --upgrade-version requires a value" >&2
        exit 2
      fi
      UPGRADE_VERSION="$2"
      shift 2
      ;;
    --work-dir)
      if [ "$#" -lt 2 ]; then
        echo "error: --work-dir requires a value" >&2
        exit 2
      fi
      WORK_DIR="$2"
      shift 2
      ;;
    --panel-port)
      if [ "$#" -lt 2 ]; then
        echo "error: --panel-port requires a value" >&2
        exit 2
      fi
      PANEL_PORT="$2"
      shift 2
      ;;
    --release-port)
      if [ "$#" -lt 2 ]; then
        echo "error: --release-port requires a value" >&2
        exit 2
      fi
      RELEASE_PORT="$2"
      shift 2
      ;;
    --oauth-port)
      if [ "$#" -lt 2 ]; then
        echo "error: --oauth-port requires a value" >&2
        exit 2
      fi
      OAUTH_PORT="$2"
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

if [[ ! "$VERSION" =~ $VERSION_REGEX ]]; then
  echo "error: invalid --version '$VERSION' (must match $VERSION_REGEX)" >&2
  exit 2
fi

if [[ ! "$UPGRADE_VERSION" =~ $VERSION_REGEX ]]; then
  echo "error: invalid --upgrade-version '$UPGRADE_VERSION' (must match $VERSION_REGEX)" >&2
  exit 2
fi

if [ -z "$WORK_DIR" ]; then
  echo "error: --work-dir must not be empty" >&2
  exit 2
fi

validate_port "--panel-port" "$PANEL_PORT"
validate_port "--release-port" "$RELEASE_PORT"
validate_port "--oauth-port" "$OAUTH_PORT"

# --- NNK-16 实现区（参数解析与校验已由 scripts/ci/scripts_test.go 守护，请保留上方接口） ---
# NNK-16 需在此实现（注册 EXIT trap 确保后台进程与 systemd 服务清理干净）：
#   1. 调用 ./scripts/ci/build-agent-release.sh 构建 "$WORK_DIR/releases/$VERSION" 与
#      "$WORK_DIR/releases/$UPGRADE_VERSION" 本地产物，并在 127.0.0.1:$RELEASE_PORT 启动本地静态 HTTP 服务。
#   2. 编译并启动本地假 OAuth（127.0.0.1:$OAUTH_PORT，-tags testoauth）与面板 nanako-server
#      （127.0.0.1:$PANEL_PORT，NANAKO_TEST_MODE=true，DATA_DIR="$WORK_DIR/data"），登录后台新建机器获取 key。
#   3. 验证失败保护分支：非 root 执行报错（AC-18）、未传 --insecure-http 时拒绝 http://（AC-45）、
#      篡改 SHA256 时中止安装且不写入系统文件（AC-17）。
#   4. 使用 sudo sh ./scripts/install.sh \
#        --server "http://127.0.0.1:${PANEL_PORT}" \
#        --key "${AGENT_KEY}" \
#        --version "${VERSION}" \
#        --release-base-url "http://127.0.0.1:${RELEASE_PORT}" \
#        --insecure-http
#      验证 systemd 服务启动、文件权限合规且面板显示机器在线并上报指标（AC-11）。
#   5. 使用 --version "${UPGRADE_VERSION}" 原地重装/升级，验证仍为同一台机器且版本更新（AC-16）。
#   6. 使用 sudo sh ./scripts/uninstall.sh 验证服务、二进制与配置目录全部删除，面板机器变为离线但未删除（AC-19）。
echo "[placeholder] test-agent-install-e2e.sh: 由 NNK-16 实现（version=${VERSION}, upgrade_version=${UPGRADE_VERSION}, work_dir=${WORK_DIR}, panel_port=${PANEL_PORT}, release_port=${RELEASE_PORT}, oauth_port=${OAUTH_PORT}）"
