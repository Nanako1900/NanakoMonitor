#!/bin/sh
# scripts/uninstall.sh
#
# NanakoMonitor Agent 一键卸载脚本（严格兼容 POSIX sh，支持 curl ... | sh）。
# 契约依据：docs/contracts/agent-install.md §4（AC-19）。

main() {
  set -eu

  usage() {
    cat <<'EOF'
用法:
  uninstall.sh

说明:
  以 root 权限停止并禁用 nanako-agent.service，删除 systemd 服务单元、
  /usr/local/bin/nanako-agent 二进制及 /etc/nanako-monitor/ 配置目录。
EOF
  }

  while [ "$#" -gt 0 ]; do
    case "$1" in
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

  BIN_PATH="${ROOT_PREFIX}/usr/local/bin/nanako-agent"
  CONFIG_DIR="${ROOT_PREFIX}/etc/nanako-monitor"
  UNIT_PATH="${ROOT_PREFIX}/etc/systemd/system/nanako-agent.service"
  SYSTEMD_RUN_DIR="${ROOT_PREFIX}/run/systemd/system"

  # 1. 检查 root 权限
  if [ "$(id -u)" != "0" ]; then
    echo "错误:请使用 root 用户执行卸载命令。" >&2
    exit 1
  fi

  # 2. 若 nanako-agent.service 存在，停止并禁用服务
  HAS_SYSTEMCTL="false"
  if command -v systemctl >/dev/null 2>&1 && [ -d "$SYSTEMD_RUN_DIR" ]; then
    HAS_SYSTEMCTL="true"
  fi

  if [ "$HAS_SYSTEMCTL" = "true" ]; then
    if [ -f "$UNIT_PATH" ] || systemctl list-unit-files nanako-agent.service 2>/dev/null | grep -q '^nanako-agent\.service'; then
      systemctl stop nanako-agent.service >/dev/null 2>&1 || true
      systemctl disable nanako-agent.service >/dev/null 2>&1 || true
    fi
  fi

  # 3. 删除单元文件并执行 daemon-reload
  rm -f "$UNIT_PATH"
  if [ "$HAS_SYSTEMCTL" = "true" ]; then
    systemctl daemon-reload
    systemctl reset-failed nanako-agent.service >/dev/null 2>&1 || true
  fi

  # 4. 删除二进制与配置目录（含 agent.env）
  rm -f "$BIN_PATH"
  if [ -n "$CONFIG_DIR" ] && [ "$CONFIG_DIR" != "/" ]; then
    rm -rf "$CONFIG_DIR"
  fi

  # 5. 输出完成提示
  echo "NanakoMonitor Agent 已卸载，服务、二进制与配置文件均已删除。"
}

main "$@"
