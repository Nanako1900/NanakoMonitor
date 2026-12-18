#!/bin/sh
# scripts/install.sh
#
# NanakoMonitor Agent 一键安装与原地升级脚本（严格兼容 POSIX sh，支持 curl ... | sh -s -- ...）。
# 契约依据：docs/contracts/agent-install.md §1–§3（AC-11、AC-16、AC-17、AC-18、AC-45）。

main() {
  set -eu
  umask 077

  DEFAULT_RELEASE_BASE_URL="https://github.com/Nanako1900/NanakoMonitor/releases/download"

  usage() {
    cat <<'EOF'
用法:
  install.sh --server <https://panel.example.com> --key <agent_key> --version <vX.Y.Z>
  install.sh --version <vX.Y.Z>   (已安装机器原地升级，复用 /etc/nanako-monitor/agent.env)

参数:
  --server <url>             面板根地址（首次安装必填；升级时若 agent.env 已存在可省略）
  --key <agent_key>          机器独立的 Agent Key（首次安装必填；升级时若 agent.env 已存在可省略）
  --version <tag>            必填，与面板一致的版本标签（如 v0.1.0）
  --insecure-http            仅本地/CI 测试使用：允许 http:// 面板地址与下载地址
  --release-base-url <url>   仅本地/CI 测试使用：自定义 Release 下载根地址
  -h, --help                 显示本帮助信息并退出
EOF
  }

  SERVER_URL=""
  AGENT_KEY=""
  VERSION=""
  INSECURE_HTTP="false"
  RELEASE_BASE_URL="$DEFAULT_RELEASE_BASE_URL"

  while [ "$#" -gt 0 ]; do
    case "$1" in
      --server)
        if [ "$#" -lt 2 ]; then
          echo "错误:参数 --server 缺少取值。" >&2
          exit 2
        fi
        SERVER_URL="$2"
        shift 2
        ;;
      --key)
        if [ "$#" -lt 2 ]; then
          echo "错误:参数 --key 缺少取值。" >&2
          exit 2
        fi
        AGENT_KEY="$2"
        shift 2
        ;;
      --version)
        if [ "$#" -lt 2 ]; then
          echo "错误:参数 --version 缺少取值。" >&2
          exit 2
        fi
        VERSION="$2"
        shift 2
        ;;
      --insecure-http)
        INSECURE_HTTP="true"
        shift 1
        ;;
      --release-base-url)
        if [ "$#" -lt 2 ]; then
          echo "错误:参数 --release-base-url 缺少取值。" >&2
          exit 2
        fi
        RELEASE_BASE_URL="$2"
        shift 2
        ;;
      -h|--help)
        usage
        exit 0
        ;;
      *)
        echo "错误:未知参数 $1。" >&2
        usage >&2
        exit 2
        ;;
    esac
  done

  # 仅用于本地无 root 单元测试重定向目标根目录
  ROOT_PREFIX="${NANAKO_INSTALL_ROOT:-}"
  if [ -n "$ROOT_PREFIX" ]; then
    case "$ROOT_PREFIX" in
      *..*|*[[:space:]]*)
        echo "错误:NANAKO_INSTALL_ROOT 包含非法路径字符。" >&2
        exit 2
        ;;
      /*)
        while [ "${ROOT_PREFIX%/}" != "$ROOT_PREFIX" ]; do
          ROOT_PREFIX="${ROOT_PREFIX%/}"
        done
        ;;
      *)
        echo "错误:NANAKO_INSTALL_ROOT 必须为绝对路径。" >&2
        exit 2
        ;;
    esac
  fi

  BIN_DIR="${ROOT_PREFIX}/usr/local/bin"
  BIN_PATH="${BIN_DIR}/nanako-agent"
  CONFIG_DIR="${ROOT_PREFIX}/etc/nanako-monitor"
  ENV_FILE="${CONFIG_DIR}/agent.env"
  SYSTEMD_UNIT_DIR="${ROOT_PREFIX}/etc/systemd/system"
  UNIT_PATH="${SYSTEMD_UNIT_DIR}/nanako-agent.service"
  SYSTEMD_RUN_DIR="${ROOT_PREFIX}/run/systemd/system"

  # --- §2.2 环境前置检查（在改动任何系统文件前依次检查，AC-18） ---

  # 1. 操作系统检查
  OS_NAME="$(uname -s 2>/dev/null || echo unknown)"
  if [ "$OS_NAME" != "Linux" ]; then
    echo "错误:仅支持 Linux 系统(当前为 ${OS_NAME})。" >&2
    exit 1
  fi

  # 2. root 权限检查
  if [ "$(id -u)" != "0" ]; then
    echo "错误:请使用 root 用户执行安装命令。" >&2
    exit 1
  fi

  # 3. CPU 架构检查
  RAW_ARCH="$(uname -m 2>/dev/null || echo unknown)"
  case "$RAW_ARCH" in
    x86_64)
      ARCH="amd64"
      ;;
    aarch64|arm64)
      ARCH="arm64"
      ;;
    *)
      echo "错误:仅支持 amd64 或 arm64 架构(当前为 ${RAW_ARCH})。" >&2
      exit 1
      ;;
  esac

  # 4. systemd 运行环境检查
  if ! command -v systemctl >/dev/null 2>&1 || [ ! -d "$SYSTEMD_RUN_DIR" ]; then
    echo "错误:未检测到正在运行的 systemd,当前版本仅支持使用 systemd 的 Linux 发行版。" >&2
    exit 1
  fi

  # --- 参数校验与原地升级配置回退（§2.1） ---

  if [ -z "$VERSION" ]; then
    echo "错误:缺少必填参数 --version。" >&2
    exit 2
  fi

  case "$VERSION" in
    *[!0-9A-Za-z.v-]*)
      echo "错误:版本号格式不合法(${VERSION}),必须匹配 ^v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?$。" >&2
      exit 2
      ;;
  esac
  if ! LC_ALL=C printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
    echo "错误:版本号格式不合法(${VERSION}),必须匹配 ^v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?$。" >&2
    exit 2
  fi

  # 安全读取已存在的 agent.env（绝不 source / eval，防止命令注入）
  read_env_file_var() {
    awk -v key="$2" -v sq="'" '
      {
        line = $0
        sub(/\r$/, "", line)
        sub(/^[[:space:]]+/, "", line)
        if (line == "" || substr(line, 1, 1) == "#") next
        if (substr(line, 1, 7) == "export ") {
          line = substr(line, 8)
          sub(/^[[:space:]]+/, "", line)
        }
        eq = index(line, "=")
        if (eq == 0) next
        k = substr(line, 1, eq - 1)
        sub(/[[:space:]]+$/, "", k)
        if (k != key) next
        v = substr(line, eq + 1)
        sub(/^[[:space:]]+/, "", v)
        sub(/[[:space:]]+$/, "", v)
        if (length(v) >= 2) {
          first = substr(v, 1, 1)
          last = substr(v, length(v), 1)
          if ((first == "\"" && last == "\"") || (first == sq && last == sq)) {
            v = substr(v, 2, length(v) - 2)
          }
        }
        val = v
      }
      END { printf "%s", val }
    ' "$1"
  }

  if [ -z "$SERVER_URL" ] && [ -f "$ENV_FILE" ]; then
    SERVER_URL="$(read_env_file_var "$ENV_FILE" "NANAKO_SERVER_URL")"
  fi
  if [ -z "$AGENT_KEY" ] && [ -f "$ENV_FILE" ]; then
    AGENT_KEY="$(read_env_file_var "$ENV_FILE" "NANAKO_AGENT_KEY")"
  fi

  if [ -z "$SERVER_URL" ]; then
    echo "错误:首次安装必须提供 --server 参数。" >&2
    exit 2
  fi
  if [ -z "$AGENT_KEY" ]; then
    echo "错误:首次安装必须提供 --key 参数。" >&2
    exit 2
  fi

  # 自动去掉 URL 末尾的 /
  while [ "${SERVER_URL%/}" != "$SERVER_URL" ]; do
    SERVER_URL="${SERVER_URL%/}"
  done
  while [ "${RELEASE_BASE_URL%/}" != "$RELEASE_BASE_URL" ]; do
    RELEASE_BASE_URL="${RELEASE_BASE_URL%/}"
  done

  NL='
'
  has_unsafe_chars() {
    case "$1" in
      ""|*"$NL"*|*\"*|*\'*|*\\*)
        return 0
        ;;
    esac
    if LC_ALL=C printf '%s\n' "$1" | grep -q '[^!-~]'; then
      return 0
    fi
    return 1
  }

  if has_unsafe_chars "$SERVER_URL"; then
    echo "错误:面板地址包含空白或非法字符。" >&2
    exit 2
  fi
  case "$SERVER_URL" in
    *\?*|*#*|*@*)
      echo "错误:面板地址不能包含查询参数、片段或凭据信息。" >&2
      exit 2
      ;;
  esac

  if has_unsafe_chars "$RELEASE_BASE_URL"; then
    echo "错误:下载地址包含空白或非法字符。" >&2
    exit 2
  fi
  case "$RELEASE_BASE_URL" in
    *\?*|*#*|*@*)
      echo "错误:下载地址不能包含查询参数、片段或凭据信息。" >&2
      exit 2
      ;;
  esac

  # 校验 key 不含控制字符、空白或引号（绝不在错误信息中回显 key 明文，AC-46）
  if has_unsafe_chars "$AGENT_KEY"; then
    echo "错误:Agent Key 包含空白或非法控制字符。" >&2
    exit 2
  fi

  # 5. HTTPS 地址强制检查（AC-45）
  if [ "$INSECURE_HTTP" != "true" ]; then
    case "$SERVER_URL" in
      https://?*)
        ;;
      *)
        echo "错误:面板地址必须使用 https://(本地测试请显式添加 --insecure-http)。" >&2
        exit 1
        ;;
    esac
    case "$RELEASE_BASE_URL" in
      https://?*)
        ;;
      *)
        echo "错误:下载地址必须使用 https://(本地测试请显式添加 --insecure-http)。" >&2
        exit 1
        ;;
    esac
    CURL_PROTO="=https"
  else
    case "$SERVER_URL" in
      https://?*|http://?*)
        ;;
      *)
        echo "错误:面板地址必须以 https:// 或 http:// 开头。" >&2
        exit 2
        ;;
    esac
    case "$RELEASE_BASE_URL" in
      https://?*|http://?*)
        ;;
      *)
        echo "错误:下载地址必须以 https:// 或 http:// 开头。" >&2
        exit 2
        ;;
    esac
    CURL_PROTO="=http,https"
  fi

  # 6. 下载与校验工具检查
  if ! command -v curl >/dev/null 2>&1; then
    echo "错误:未找到 curl 命令,请先安装 curl 后再试。" >&2
    exit 1
  fi
  if ! command -v sha256sum >/dev/null 2>&1; then
    echo "错误:未找到 sha256sum 命令,请先安装 coreutils(sha256sum)后再试。" >&2
    exit 1
  fi

  # --- §2.3 SHA256 下载校验与原子安装流程（AC-11、AC-16、AC-17） ---

  TMP_DIR=""
  STAGE_BIN=""
  STAGE_ENV=""
  STAGE_UNIT=""

  cleanup() {
    if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
      rm -rf "$TMP_DIR"
    fi
    if [ -n "$STAGE_BIN" ] && [ -e "$STAGE_BIN" ]; then
      rm -f "$STAGE_BIN"
    fi
    if [ -n "$STAGE_ENV" ] && [ -e "$STAGE_ENV" ]; then
      rm -f "$STAGE_ENV"
    fi
    if [ -n "$STAGE_UNIT" ] && [ -e "$STAGE_UNIT" ]; then
      rm -f "$STAGE_UNIT"
    fi
  }
  trap cleanup EXIT
  trap 'exit 130' INT TERM HUP

  TMP_DIR="$(mktemp -d)"
  BIN_NAME="nanako-agent-linux-${ARCH}"
  BIN_URL="${RELEASE_BASE_URL}/${VERSION}/${BIN_NAME}"
  CHECKSUMS_URL="${RELEASE_BASE_URL}/${VERSION}/checksums.txt"

  if ! curl -fsSL --proto "$CURL_PROTO" --proto-redir "$CURL_PROTO" \
    --connect-timeout 15 --max-time 300 --retry 2 \
    -o "${TMP_DIR}/${BIN_NAME}" "$BIN_URL"; then
    echo "错误:下载 Agent 二进制失败(${BIN_URL})。" >&2
    exit 1
  fi

  if ! curl -fsSL --proto "$CURL_PROTO" --proto-redir "$CURL_PROTO" \
    --connect-timeout 15 --max-time 60 --retry 2 \
    -o "${TMP_DIR}/checksums.txt" "$CHECKSUMS_URL"; then
    echo "错误:下载校验文件失败(${CHECKSUMS_URL})。" >&2
    exit 1
  fi

  EXPECTED_HASH="$(awk -v target="$BIN_NAME" '
    {
      sub(/\r$/, "", $0)
      if ($2 == target || $2 == ("*" target)) {
        count++
        hash = $1
      }
    }
    END {
      if (count == 1) printf "%s", hash
    }
  ' "${TMP_DIR}/checksums.txt")"

  if [ -z "$EXPECTED_HASH" ] || ! LC_ALL=C printf '%s\n' "$EXPECTED_HASH" | grep -Eq '^[0-9a-fA-F]{64}$'; then
    echo "错误:二进制文件 SHA256 校验失败,已中止安装。" >&2
    exit 1
  fi

  printf '%s  %s\n' "$EXPECTED_HASH" "$BIN_NAME" > "${TMP_DIR}/expected.sha256"
  if ! (cd "$TMP_DIR" && sha256sum -c expected.sha256 >/dev/null 2>&1); then
    echo "错误:二进制文件 SHA256 校验失败,已中止安装。" >&2
    exit 1
  fi

  # 校验通过后执行原子安装：
  # 1. 同目录临时文件原子替换 /usr/local/bin/nanako-agent（0755，root:root），避免升级运行中进程报 Text file busy
  mkdir -p "$BIN_DIR"
  STAGE_BIN="$(mktemp "${BIN_DIR}/.nanako-agent.tmp.XXXXXX")"
  cp "${TMP_DIR}/${BIN_NAME}" "$STAGE_BIN"
  chown root:root "$STAGE_BIN"
  chmod 0755 "$STAGE_BIN"
  mv -f "$STAGE_BIN" "$BIN_PATH"
  STAGE_BIN=""

  # 2. 创建 /etc/nanako-monitor（0700）并原子写入 agent.env（0600，root:root）
  mkdir -p -m 0700 "$CONFIG_DIR"
  chown root:root "$CONFIG_DIR"
  chmod 0700 "$CONFIG_DIR"

  STAGE_ENV="$(mktemp "${CONFIG_DIR}/.agent.env.tmp.XXXXXX")"
  chown root:root "$STAGE_ENV"
  chmod 0600 "$STAGE_ENV"
  printf 'NANAKO_SERVER_URL=%s\nNANAKO_AGENT_KEY=%s\nNANAKO_INSECURE_HTTP=%s\n' \
    "$SERVER_URL" "$AGENT_KEY" "$INSECURE_HTTP" > "$STAGE_ENV"
  mv -f "$STAGE_ENV" "$ENV_FILE"
  STAGE_ENV=""

  # 3. 原子写入 /etc/systemd/system/nanako-agent.service（0644，root:root）
  mkdir -p "$SYSTEMD_UNIT_DIR"
  STAGE_UNIT="$(mktemp "${SYSTEMD_UNIT_DIR}/.nanako-agent.service.tmp.XXXXXX")"
  cat <<'EOF' > "$STAGE_UNIT"
[Unit]
Description=NanakoMonitor Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
EnvironmentFile=/etc/nanako-monitor/agent.env
ExecStart=/usr/local/bin/nanako-agent
Restart=always
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
# 使用 read-only 而非 true:既禁止 Agent 写入 /home 与 /root,又保留独立 /home 分区在挂载命名空间内可见,确保 statfs 统计与 df -B1 一致(AC-22、AC-24)
ProtectHome=read-only

[Install]
WantedBy=multi-user.target
EOF
  chown root:root "$STAGE_UNIT"
  chmod 0644 "$STAGE_UNIT"
  mv -f "$STAGE_UNIT" "$UNIT_PATH"
  STAGE_UNIT=""

  # 4. 重载 systemd 配置、开启开机自启并（重）启动服务
  systemctl daemon-reload
  systemctl enable nanako-agent.service
  systemctl restart nanako-agent.service

  echo "NanakoMonitor Agent (${VERSION}) 安装并启动完成。"
}

main "$@"
