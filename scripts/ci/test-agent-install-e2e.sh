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

if [ "$(uname -s)" != "Linux" ]; then
  echo "error: test-agent-install-e2e.sh requires a Linux host with systemd and root/sudo" >&2
  exit 1
fi

for cmd in go python3 curl systemctl; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "error: required command '$cmd' not found in PATH" >&2
    exit 1
  fi
done

if [ ! -d /run/systemd/system ]; then
  echo "error: running systemd (/run/systemd/system) not detected on host" >&2
  exit 1
fi

run_as_root() {
  if [ "$(id -u)" -eq 0 ]; then
    "$@"
  else
    sudo "$@"
  fi
}

run_as_nonroot() {
  if [ "$(id -u)" -ne 0 ]; then
    "$@"
  else
    su -s /bin/sh nobody -c 'exec "$@"' -- "$@"
  fi
}

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
rm -rf "$WORK_DIR"
mkdir -p "$WORK_DIR/releases" "$WORK_DIR/bin" "$WORK_DIR/data" "$WORK_DIR/logs"
ABS_WORK_DIR="$(cd "$WORK_DIR" && pwd)"

RELEASE_HTTP_PID=""
OAUTH_PID=""
PANEL_PID=""
KEY_FILE="${ABS_WORK_DIR}/agent_key.secret"
SESSION_FILE="${ABS_WORK_DIR}/admin_session.secret"

cleanup() {
  local exit_code=$?
  set +e

  if [ "$exit_code" -ne 0 ]; then
    echo "=== [E2E FAILURE DIAGNOSTICS (exit=${exit_code})] ===" >&2
    for logfile in "$ABS_WORK_DIR"/logs/*.log; do
      if [ -f "$logfile" ]; then
        echo "--- ${logfile} ---" >&2
        tail -n 80 "$logfile" >&2
      fi
    done
    if command -v journalctl >/dev/null 2>&1; then
      echo "--- journalctl -u nanako-agent.service ---" >&2
      run_as_root journalctl -u nanako-agent.service -n 80 --no-pager >&2
    fi
  fi

  rm -f "$KEY_FILE" "$SESSION_FILE"

  for pid in "$PANEL_PID" "$OAUTH_PID" "$RELEASE_HTTP_PID"; do
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
    fi
  done

  if run_as_root test -e /etc/systemd/system/nanako-agent.service || \
     run_as_root test -e /usr/local/bin/nanako-agent || \
     run_as_root test -e /etc/nanako-monitor; then
    run_as_root sh "$REPO_ROOT/scripts/uninstall.sh" >/dev/null 2>&1
  fi
}
trap cleanup EXIT

# 确保开始前宿主环境干净
if run_as_root test -e /etc/systemd/system/nanako-agent.service || \
   run_as_root test -e /usr/local/bin/nanako-agent || \
   run_as_root test -e /etc/nanako-monitor; then
  run_as_root sh "$REPO_ROOT/scripts/uninstall.sh" >/dev/null 2>&1
fi

echo "==> [1/6] Building agent release artifacts (${VERSION} & ${UPGRADE_VERSION})"
"$REPO_ROOT/scripts/ci/build-agent-release.sh" \
  --version "$VERSION" \
  --out-dir "${ABS_WORK_DIR}/releases/${VERSION}"

"$REPO_ROOT/scripts/ci/build-agent-release.sh" \
  --version "$UPGRADE_VERSION" \
  --out-dir "${ABS_WORK_DIR}/releases/${UPGRADE_VERSION}"

# 准备用于 AC-17 校验失败测试的篡改版本目录
BAD_VERSION="v9.9.9-badsum"
mkdir -p "${ABS_WORK_DIR}/releases/${BAD_VERSION}"
cp "${ABS_WORK_DIR}/releases/${VERSION}/nanako-agent-linux-amd64" "${ABS_WORK_DIR}/releases/${BAD_VERSION}/"
cp "${ABS_WORK_DIR}/releases/${VERSION}/nanako-agent-linux-arm64" "${ABS_WORK_DIR}/releases/${BAD_VERSION}/"
cat <<'EOF' > "${ABS_WORK_DIR}/releases/${BAD_VERSION}/checksums.txt"
0000000000000000000000000000000000000000000000000000000000000000  nanako-agent-linux-amd64
0000000000000000000000000000000000000000000000000000000000000000  nanako-agent-linux-arm64
EOF

python3 -m http.server "$RELEASE_PORT" \
  --bind 127.0.0.1 \
  --directory "${ABS_WORK_DIR}/releases" \
  >"${ABS_WORK_DIR}/logs/release-http.log" 2>&1 &
RELEASE_HTTP_PID=$!

echo "==> [2/6] Building and starting fakeoauth (:${OAUTH_PORT}) and nanako-server (:${PANEL_PORT})"
(
  cd "$REPO_ROOT"
  CGO_ENABLED=0 go build -tags testoauth -o "${ABS_WORK_DIR}/bin/fakeoauth" ./cmd/fakeoauth
  CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/Nanako1900/NanakoMonitor/internal/version.Version=${VERSION}" \
    -o "${ABS_WORK_DIR}/bin/nanako-server" ./cmd/nanako-server
)

PANEL_URL="http://127.0.0.1:${PANEL_PORT}"
RELEASE_URL="http://127.0.0.1:${RELEASE_PORT}"
OAUTH_URL="http://127.0.0.1:${OAUTH_PORT}"
TEST_CLIENT_ID="test_client_id_0000000000000000"
TEST_CLIENT_SECRET="test_secret_0000000000000000000000000000000="
TEST_ADMIN_SUB="0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f"

"${ABS_WORK_DIR}/bin/fakeoauth" \
  --addr "127.0.0.1:${OAUTH_PORT}" \
  --redirect-uris "${PANEL_URL}/auth/callback" \
  >"${ABS_WORK_DIR}/logs/fakeoauth.log" 2>&1 &
OAUTH_PID=$!

PUBLIC_URL="$PANEL_URL" \
PORT="$PANEL_PORT" \
DATA_DIR="${ABS_WORK_DIR}/data" \
NANAKO_TEST_MODE="true" \
NANAKO_OAUTH_BASE_URL="$OAUTH_URL" \
NANAKO_CLIENT_ID="$TEST_CLIENT_ID" \
NANAKO_CLIENT_SECRET="$TEST_CLIENT_SECRET" \
ADMIN_SUBS="$TEST_ADMIN_SUB" \
"${ABS_WORK_DIR}/bin/nanako-server" \
  >"${ABS_WORK_DIR}/logs/nanako-server.log" 2>&1 &
PANEL_PID=$!

wait_for_url() {
  local url="$1"
  local label="$2"
  local i
  for i in $(seq 1 30); do
    if curl -fsS --max-time 2 "$url" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  echo "error: timed out waiting for ${label} (${url})" >&2
  exit 1
}

wait_for_url "${RELEASE_URL}/${VERSION}/checksums.txt" "simulated release HTTP server"
wait_for_url "${PANEL_URL}/healthz" "nanako-server /healthz"

HEALTH_JSON="$(curl -fsS --max-time 2 "${PANEL_URL}/healthz")"
echo "Panel /healthz: ${HEALTH_JSON}"

# 完成 OAuth 3 步登录并新建机器（AC-10），将一次性 agent_key 写入 0600 临时文件，不打印到日志
SESSION_FILE="${ABS_WORK_DIR}/admin_session.secret"
(umask 077 && : > "$KEY_FILE" && : > "$SESSION_FILE")

MACHINE_ID="$(python3 - "$PANEL_URL" "$VERSION" "$KEY_FILE" "$SESSION_FILE" <<'PY'
import http.cookies
import json
import sys
import urllib.error
import urllib.request

panel_url, expected_ver, key_file, session_file = sys.argv[1:5]

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None

opener = urllib.request.build_opener(NoRedirect())

def request_raw(url, method="GET", headers=None, body=None):
    req = urllib.request.Request(url, data=body, headers=headers or {}, method=method)
    try:
        resp = opener.open(req, timeout=5)
        return resp.status, resp.headers, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read()

def extract_cookie(headers, cookie_name):
    for header_val in headers.get_all("Set-Cookie") or []:
        c = http.cookies.SimpleCookie()
        c.load(header_val)
        if cookie_name in c:
            return c[cookie_name].value
    return None

# 1. GET /auth/login -> 302 to fakeoauth /oauth/authorize + nanako_oauth cookie
st1, h1, _ = request_raw(f"{panel_url}/auth/login")
assert st1 == 302, f"expected 302 from /auth/login, got {st1}"
oauth_cookie = extract_cookie(h1, "nanako_oauth")
assert oauth_cookie, "missing nanako_oauth Set-Cookie"
auth_loc = h1.get("Location")
assert auth_loc, "missing Location on /auth/login"

# 2. GET fakeoauth /oauth/authorize -> 302 back to /auth/callback
st2, h2, body2 = request_raw(auth_loc)
assert st2 == 302, f"expected 302 from fakeoauth, got {st2}: {body2!r}"
cb_loc = h2.get("Location")
assert cb_loc, "missing Location on fakeoauth authorize"

# 3. GET /auth/callback with nanako_oauth cookie -> 302 + nanako_session cookie
st3, h3, body3 = request_raw(cb_loc, headers={"Cookie": f"nanako_oauth={oauth_cookie}"})
assert st3 == 302, f"expected 302 from /auth/callback, got {st3}: {body3!r}"
sess_cookie = extract_cookie(h3, "nanako_session")
assert sess_cookie, "missing nanako_session Set-Cookie"

with open(session_file, "w", encoding="utf-8") as f:
    f.write(sess_cookie)

# 4. POST /api/v1/admin/machines -> 201 Created
payload = json.dumps({"name": "Ubuntu-Runner-E2E", "is_public": True}).encode("utf-8")
st4, _, body4 = request_raw(
    f"{panel_url}/api/v1/admin/machines",
    method="POST",
    headers={
        "Cookie": f"nanako_session={sess_cookie}",
        "Origin": panel_url,
        "Content-Type": "application/json",
    },
    body=payload,
)
assert st4 == 201, f"expected 201 creating machine, got {st4}: {body4!r}"
created = json.loads(body4.decode("utf-8"))
agent_key = created["agent_key"]
machine_id = created["machine"]["id"]
install_cmd = created["install_command"]

expected_cmd = (
    f"curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/{expected_ver}/scripts/install.sh"
    f" | sh -s -- --server {panel_url} --key {agent_key} --version {expected_ver}"
)
assert install_cmd == expected_cmd, f"unexpected install_command format"

with open(key_file, "w", encoding="utf-8") as f:
    f.write(agent_key)

print(machine_id)
PY
)"

AGENT_KEY="$(cat "$KEY_FILE")"
if [ -z "$MACHINE_ID" ] || [ -z "$AGENT_KEY" ]; then
  echo "error: failed to create test machine or obtain agent key" >&2
  exit 1
fi
echo "Created test machine id=${MACHINE_ID}"

assert_system_untouched() {
  local context="$1"
  for p in /usr/local/bin/nanako-agent /etc/nanako-monitor /etc/systemd/system/nanako-agent.service; do
    if run_as_root test -e "$p"; then
      echo "error: ${context} left unexpected path '${p}' on system" >&2
      exit 1
    fi
  done
  if systemctl is-active --quiet nanako-agent.service 2>/dev/null; then
    echo "error: ${context} unexpectedly started nanako-agent.service" >&2
    exit 1
  fi
}

echo "==> [3/6] Verifying safety guards before installation (AC-18, AC-45, AC-17)"

# 3a. 非 root 执行 install.sh 必须中文报错退出（AC-18）
set +e
ERR_OUT="$(run_as_nonroot sh "$REPO_ROOT/scripts/install.sh" \
  --server "$PANEL_URL" --key "$AGENT_KEY" --version "$VERSION" \
  --release-base-url "$RELEASE_URL" --insecure-http 2>&1 >/dev/null)"
RC=$?
set -e
if [ "$RC" -eq 0 ] || [[ "$ERR_OUT" != *"错误:请使用 root 用户执行安装命令。"* ]]; then
  echo "error: non-root install.sh check failed (rc=${RC}, stderr=${ERR_OUT})" >&2
  exit 1
fi
assert_system_untouched "non-root install.sh"

# 3b. 非 root 执行 uninstall.sh 必须中文报错退出（AC-18 / AC-19）
set +e
ERR_OUT="$(run_as_nonroot sh "$REPO_ROOT/scripts/uninstall.sh" 2>&1 >/dev/null)"
RC=$?
set -e
if [ "$RC" -eq 0 ] || [[ "$ERR_OUT" != *"错误:请使用 root 用户执行卸载命令。"* ]]; then
  echo "error: non-root uninstall.sh check failed (rc=${RC}, stderr=${ERR_OUT})" >&2
  exit 1
fi

# 3c. 未传 --insecure-http 时必须拒绝 http:// 面板地址与下载地址（AC-45）
set +e
ERR_OUT="$(run_as_root sh "$REPO_ROOT/scripts/install.sh" \
  --server "$PANEL_URL" --key "$AGENT_KEY" --version "$VERSION" 2>&1 >/dev/null)"
RC=$?
set -e
if [ "$RC" -eq 0 ] || [[ "$ERR_OUT" != *"错误:面板地址必须使用 https://(本地测试请显式添加 --insecure-http)。"* ]]; then
  echo "error: HTTP server URL rejection check failed (rc=${RC}, stderr=${ERR_OUT})" >&2
  exit 1
fi
assert_system_untouched "HTTP --server rejection"

set +e
ERR_OUT="$(run_as_root sh "$REPO_ROOT/scripts/install.sh" \
  --server "https://monitor.example.com" --key "$AGENT_KEY" --version "$VERSION" \
  --release-base-url "$RELEASE_URL" 2>&1 >/dev/null)"
RC=$?
set -e
if [ "$RC" -eq 0 ] || [[ "$ERR_OUT" != *"错误:下载地址必须使用 https://(本地测试请显式添加 --insecure-http)。"* ]]; then
  echo "error: HTTP release-base-url rejection check failed (rc=${RC}, stderr=${ERR_OUT})" >&2
  exit 1
fi
assert_system_untouched "HTTP --release-base-url rejection"

# 3d. SHA256 校验不一致时必须报错退出 1 且不写入任何系统文件或启动服务（AC-17）
set +e
ERR_OUT="$(run_as_root sh "$REPO_ROOT/scripts/install.sh" \
  --server "$PANEL_URL" --key "$AGENT_KEY" --version "$BAD_VERSION" \
  --release-base-url "$RELEASE_URL" --insecure-http 2>&1 >/dev/null)"
RC=$?
set -e
if [ "$RC" -ne 1 ] || [[ "$ERR_OUT" != *"错误:二进制文件 SHA256 校验失败,已中止安装。"* ]]; then
  echo "error: corrupted SHA256 check failed (expected rc=1, got rc=${RC}, stderr=${ERR_OUT})" >&2
  exit 1
fi
assert_system_untouched "SHA256 mismatch abort"

echo "==> [4/6] Installing agent (${VERSION}) via POSIX sh pipeline and verifying online metrics (AC-11)"
run_as_root sh -s -- \
  --server "$PANEL_URL" \
  --key "$AGENT_KEY" \
  --version "$VERSION" \
  --release-base-url "$RELEASE_URL" \
  --insecure-http < "$REPO_ROOT/scripts/install.sh"

check_perm() {
  local path="$1"
  local expected="$2"
  local actual
  actual="$(run_as_root stat -c '%a %U:%G' "$path")"
  if [ "$actual" != "$expected" ]; then
    echo "error: permission/owner mismatch on '${path}': got '${actual}', want '${expected}'" >&2
    exit 1
  fi
}

check_perm /usr/local/bin/nanako-agent "755 root:root"
check_perm /etc/nanako-monitor "700 root:root"
check_perm /etc/nanako-monitor/agent.env "600 root:root"
check_perm /etc/systemd/system/nanako-agent.service "644 root:root"

run_as_root grep -qx "NANAKO_SERVER_URL=${PANEL_URL}" /etc/nanako-monitor/agent.env
run_as_root grep -qx "NANAKO_INSECURE_HTTP=true" /etc/nanako-monitor/agent.env

INSTALLED_VER="$(/usr/local/bin/nanako-agent --version)"
if [ "$INSTALLED_VER" != "$VERSION" ]; then
  echo "error: installed agent --version = '${INSTALLED_VER}', want '${VERSION}'" >&2
  exit 1
fi

if [ "$(systemctl is-enabled nanako-agent.service)" != "enabled" ]; then
  echo "error: nanako-agent.service is not enabled" >&2
  exit 1
fi
if [ "$(systemctl is-active nanako-agent.service)" != "active" ]; then
  echo "error: nanako-agent.service is not active" >&2
  exit 1
fi

poll_machine_state() {
  local want_online="$1"
  local want_version="$2"
  local timeout_sec="$3"
  python3 - "$PANEL_URL" "$SESSION_FILE" "$MACHINE_ID" "$want_online" "$want_version" "$timeout_sec" <<'PY'
import json
import sys
import time
import urllib.request

panel_url, session_file, machine_id, want_online_raw, want_ver, timeout_raw = sys.argv[1:7]
want_online = want_online_raw == "true"
timeout_sec = float(timeout_raw)
sess_cookie = open(session_file, "r", encoding="utf-8").read().strip()

deadline = time.monotonic() + timeout_sec
last_admin = None
last_public = None

while time.monotonic() < deadline:
    req_admin = urllib.request.Request(
        f"{panel_url}/api/v1/admin/machines",
        headers={"Cookie": f"nanako_session={sess_cookie}"},
    )
    with urllib.request.urlopen(req_admin, timeout=5) as r:
        admin_data = json.loads(r.read().decode("utf-8"))

    req_pub = urllib.request.Request(f"{panel_url}/api/v1/public/machines")
    with urllib.request.urlopen(req_pub, timeout=5) as r:
        pub_data = json.loads(r.read().decode("utf-8"))

    admin_list = admin_data.get("machines") or []
    pub_list = pub_data.get("machines") or []
    if len(admin_list) != 1 or len(pub_list) != 1:
        raise SystemExit(f"expected exactly 1 machine, got admin={len(admin_list)} public={len(pub_list)}")

    am = admin_list[0]
    pm = pub_list[0]
    last_admin, last_public = am, pm

    if am["id"] != machine_id or pm["id"] != machine_id:
        raise SystemExit(f"unexpected machine id: admin={am['id']} public={pm['id']} want={machine_id}")

    if want_online:
        if (
            am["online"] is True
            and pm["online"] is True
            and am.get("agent_version") == want_ver
            and am.get("system_info") is not None
            and am.get("latest_metrics") is not None
            and pm.get("latest_metrics") is not None
        ):
            print(
                f"Verified machine {machine_id} ONLINE (version={am.get('agent_version')}, "
                f"cpu_cores={am['system_info'].get('cpu_cores')}, "
                f"mem_total={am['latest_metrics'].get('mem_total_bytes')})"
            )
            sys.exit(0)
    else:
        if am["online"] is False and pm["online"] is False and am.get("last_seen_at") is not None:
            print(
                f"Verified machine {machine_id} OFFLINE and preserved "
                f"(agent_version={am.get('agent_version')}, last_seen_at={am.get('last_seen_at')})"
            )
            sys.exit(0)

    time.sleep(1.0)

raise SystemExit(
    f"timed out after {timeout_sec}s waiting for online={want_online} version={want_ver!r}; "
    f"last_admin={last_admin!r} last_public={last_public!r}"
)
PY
}

poll_machine_state "true" "$VERSION" "45"

# 借用已安装并在线的真实 Agent 验证 Ping 探测(AC-33、AC-35、AC-36)
run_as_root env CI="${CI:-}" "$REPO_ROOT/scripts/ci/test-agent-ping-netem.sh" \
  --panel-url "$PANEL_URL" --session-file "$SESSION_FILE" --machine-id "$MACHINE_ID"

echo "==> [5/6] In-place key-less upgrade & idempotent reinstall (${VERSION} -> ${UPGRADE_VERSION}, AC-16)"
run_as_root sh -s -- \
  --version "$UPGRADE_VERSION" \
  --release-base-url "$RELEASE_URL" \
  --insecure-http < "$REPO_ROOT/scripts/install.sh"

INSTALLED_VER="$(/usr/local/bin/nanako-agent --version)"
if [ "$INSTALLED_VER" != "$UPGRADE_VERSION" ]; then
  echo "error: upgraded agent --version = '${INSTALLED_VER}', want '${UPGRADE_VERSION}'" >&2
  exit 1
fi
poll_machine_state "true" "$UPGRADE_VERSION" "45"

# 再次携带完整 --server / --key 参数重装同一版本，确认结果幂等且不会新增机器（AC-16）
run_as_root sh -s -- \
  --server "${PANEL_URL}/" \
  --key "$AGENT_KEY" \
  --version "$UPGRADE_VERSION" \
  --release-base-url "${RELEASE_URL}/" \
  --insecure-http < "$REPO_ROOT/scripts/install.sh"

poll_machine_state "true" "$UPGRADE_VERSION" "45"

echo "==> [6/6] Uninstalling agent via POSIX sh pipeline and verifying cleanup + offline transition (AC-19)"
run_as_root sh < "$REPO_ROOT/scripts/uninstall.sh"

for p in /usr/local/bin/nanako-agent /etc/nanako-monitor /etc/systemd/system/nanako-agent.service; do
  if run_as_root test -e "$p"; then
    echo "error: uninstall.sh did not remove '${p}'" >&2
    exit 1
  fi
done

if systemctl is-active --quiet nanako-agent.service 2>/dev/null; then
  echo "error: nanako-agent.service is still active after uninstall.sh" >&2
  exit 1
fi

# 面板在断开 30 秒后将机器标为离线，但保留机器记录（AC-19、AC-25）
poll_machine_state "false" "$UPGRADE_VERSION" "50"

rm -f "$SESSION_FILE" "$KEY_FILE"
echo "==> Agent Install E2E PASSED (AC-11, AC-16, AC-17, AC-18, AC-19, AC-33, AC-35, AC-36, AC-45)"
