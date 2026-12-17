# Agent 安装卸载、文件布局与构建发布契约

本文规定安装脚本 `scripts/install.sh`、卸载脚本 `scripts/uninstall.sh`、被监控机器上的文件布局、systemd 服务单元,以及 GitHub Releases / Docker 发布约定(对应 `AC-10`、`AC-11`、`AC-16`、`AC-17`、`AC-18`、`AC-19`、`AC-45`、`AC-47`、`AC-50`、`AC-51`、`AC-52`)。

---

## 1. 后台生成的安装命令与卸载命令格式(`AC-10`、`AC-16`、`AC-19`)

- **新建机器 / 重新生成 key 时的标准安装命令**(注意不带 `sudo`,改由脚本自身检查 root 权限):
  ```bash
  curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/install.sh | sh -s -- --server https://monitor.example.com --key nm_8xK2pL9vQ4nR7tY1wA6sD3fG5hJ0cV8bN2mK4xQ7E9r --version v0.1.0
  ```
- **已安装机器的原地升级命令**(无需再次暴露明文 key,复用本机已存在的 `/etc/nanako-monitor/agent.env`):
  ```bash
  curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.2.0/scripts/install.sh | sh -s -- --version v0.2.0
  ```
  *(同时支持传入完整 `--server ... --key ... --version ...` 重装或升级,结果幂等指向同一台机器,`AC-16`。)*
- **标准卸载命令(`AC-19`)**:
  ```bash
  curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/main/scripts/uninstall.sh | sh
  ```

---

## 2. 安装脚本 `scripts/install.sh` 参数与校验流程

### 2.1 CLI 参数定义

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `--server <url>` | 首次安装必填;升级时若 `/etc/nanako-monitor/agent.env` 已存在可省略 | 已装配置中的值 | 面板根地址(如 `https://monitor.example.com`,脚本自动去掉末尾 `/`)。 |
| `--key <agent_key>` | 首次安装必填;升级时若 `/etc/nanako-monitor/agent.env` 已存在可省略 | 已装配置中的值 | 该机器独立的 Agent Key。 |
| `--version <tag>` | 是 | — | 与面板版本一致的标签(如 `v0.1.0`),必须匹配 `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`。 |
| `--insecure-http` | 否 | 关闭 | **仅本地/CI 测试使用**。未传该参数时,若 `--server` 以 `http://` 开头,脚本立即中文报错退出(`AC-45`)。 |
| `--release-base-url <url>` | 否 | `https://github.com/Nanako1900/NanakoMonitor/releases/download` | **仅本地/CI 测试使用**。允许在 `AC-17` 等自动化测试中指向本地模拟 Release 静态服务。 |

### 2.2 环境前置检查与中文错误提示(`AC-18`)
脚本在改动系统任何文件前依次检查以下条件,任一不满足即向 `stderr` 输出对应中文提示并以非 0 状态码退出:

1. **操作系统**:`uname -s` 必须为 `Linux` → 否则输出:`错误:仅支持 Linux 系统(当前为 <os>)。`
2. **root 权限**:`id -u` 必须为 `0` → 否则输出:`错误:请使用 root 用户执行安装命令。`
3. **CPU 架构**:`uname -m` 映射(`x86_64 -> amd64`,`aarch64 / arm64 -> arm64`),其余一律拒绝 → 输出:`错误:仅支持 amd64 或 arm64 架构(当前为 <arch>)。`
4. **systemd 环境**:`command -v systemctl` 存在且 `/run/systemd/system` 目录存在 → 否则输出:`错误:未检测到正在运行的 systemd,当前版本仅支持使用 systemd 的 Linux 发行版。`
5. **HTTPS 面板地址(`AC-45`)**:未显式传入 `--insecure-http` 时,`--server` 必须以 `https://` 开头 → 否则输出:`错误:面板地址必须使用 https://(本地测试请显式添加 --insecure-http)。`
6. **下载与校验工具**:检查 `curl` 与 `sha256sum` 存在。

### 2.3 SHA256 强制校验与原子安装流程(`AC-11`、`AC-16`、`AC-17`)
1. 创建临时工作目录 `TMP_DIR=$(mktemp -d)` 并注册 `trap 'rm -rf "$TMP_DIR"' EXIT`。
2. 从 `${RELEASE_BASE_URL}/${VERSION}/` 下载:
   - `nanako-agent-linux-${ARCH}`
   - `checksums.txt`
3. 从 `checksums.txt` 提取 `nanako-agent-linux-${ARCH}` 对应的期望 SHA256 值,在 `$TMP_DIR` 内执行 `sha256sum` 比对:
   - **若校验和不匹配或缺失(`AC-17`)**:立即输出 `错误:二进制文件 SHA256 校验失败,已中止安装。` 并以状态码 `1` 退出;**此时 `/usr/local/bin`、`/etc/nanako-monitor` 和 `systemd` 均未被写入或启动**。
4. 校验通过后:
   - 将二进制以 `0755` 权限原子替换安装到 `/usr/local/bin/nanako-agent`(写同目录临时文件后 `mv`,确保正在运行的旧进程升级时不报 `Text file busy`)。
   - 创建 `/etc/nanako-monitor`(权限 `0700`),写入 `/etc/nanako-monitor/agent.env`(权限 **`0600`**,属主 `root:root`)。
   - 写入 `/etc/systemd/system/nanako-agent.service`,执行 `systemctl daemon-reload && systemctl enable nanako-agent.service && systemctl restart nanako-agent.service`(`AC-11` 重启自动启动、`AC-16` 重装平滑重启)。

---

## 3. 被监控机器文件布局与 systemd 单元

### 3.1 存放位置汇总

| 用途 | 绝对路径 | 权限 | 说明 |
|---|---|---|---|
| Agent 二进制 | `/usr/local/bin/nanako-agent` | `0755` (`root:root`) | 单个静态编译 Go 二进制(`CGO_ENABLED=0`) |
| 配置目录 | `/etc/nanako-monitor/` | `0700` (`root:root`) | 仅 root 可访问 |
| 环境配置文件 | `/etc/nanako-monitor/agent.env` | `0600` (`root:root`) | 存放面板地址与该机器的 key |
| systemd 单元 | `/etc/systemd/system/nanako-agent.service` | `0644` (`root:root`) | 开机自启与崩溃自动拉起 |

### 3.2 `/etc/nanako-monitor/agent.env` 格式

```ini
NANAKO_SERVER_URL=https://monitor.example.com
NANAKO_AGENT_KEY=nm_8xK2pL9vQ4nR7tY1wA6sD3fG5hJ0cV8bN2mK4xQ7E9r
NANAKO_INSECURE_HTTP=false
```

*(Agent 从环境变量 `EnvironmentFile=/etc/nanako-monitor/agent.env` 读取 key,不把 key 放在命令行参数中,避免同机普通用户通过 `ps aux` 看到明文 key。)*

### 3.3 `/etc/systemd/system/nanako-agent.service` 模板

```ini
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
ProtectHome=true

[Install]
WantedBy=multi-user.target
```

---

## 4. 卸载脚本 `scripts/uninstall.sh` 行为(`AC-19`)

1. 检查 `id -u == 0`(非 root 给出中文提示退出)。
2. 若 `nanako-agent.service` 存在,依次执行 `systemctl stop nanako-agent.service` 与 `systemctl disable nanako-agent.service`。
3. 删除 `/etc/systemd/system/nanako-agent.service` 并执行 `systemctl daemon-reload`。
4. 删除 `/usr/local/bin/nanako-agent` 与 `/etc/nanako-monitor/` 目录(含 `agent.env`)。
5. 输出中文完成提示。面板侧在连接断开 30 秒后将该机器显示为离线,不会自动删除该机器及其历史数据(`AC-19`)。

---

## 5. 发布产物与容器环境变量契约(`AC-47`、`AC-50`、`AC-51`)

### 5.1 GitHub Releases 产物命名(`AC-50`)
推送 `v*` 标签(如 `v0.1.0`)时,GitHub Actions 以 `CGO_ENABLED=0` 构建并上传以下 3 个文件到对应 GitHub Release:
- `nanako-agent-linux-amd64`
- `nanako-agent-linux-arm64`
- `checksums.txt`(标准 `sha256sum` 输出格式:`<64位十六进制哈希>  <文件名>`)

### 5.2 面板容器环境变量(`AC-8`、`AC-47`、`AC-52`)

| 变量名 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `PUBLIC_URL` | 是 | — | 面板对外完整根 URL(如 `https://monitor.example.com`,无尾斜杠),用于拼装 OAuth `redirect_uri`、校验写请求 `Origin`(`AC-9`)及生成安装命令(`AC-10`)。 |
| `NANAKO_CLIENT_ID` | 登录启用时必填 | 空 | Nanako OAuth 应用 `client_id`。 |
| `NANAKO_CLIENT_SECRET` | 登录启用时必填 | 空 | Nanako OAuth 应用 `client_secret`(禁止打印到日志,`AC-46`)。 |
| `ADMIN_SUBS` | 否(建议必填) | 空 | 逗号分隔的管理员 `sub` 白名单(去除各项首尾空白,按不透明字符串精确匹配)。为空或未设置时公开页面正常提供服务,任何人均无法登录后台,且启动时输出 `WARN` 日志(`AC-8`)。 |
| `PORT` | 否 | `8080` | 容器内 HTTP 监听端口。 |
| `DATA_DIR` | 否 | `/data` | SQLite 主库与 `backups/` 所在目录(`AC-48`)。 |
| `AGENT_RELEASE_VERSION` | 否 | 编译注入的 `VERSION` | 生成安装命令时使用的 Release 标签(如 `v0.1.0`)。 |
| `NANAKO_OAUTH_BASE_URL` | 否 | `https://api.nanako.org` | **仅自动化测试覆盖使用**;指向本地假 OAuth 服务根地址。 |
