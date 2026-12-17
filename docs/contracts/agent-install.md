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
- **标准卸载命令(`AC-19`,同样固定到与面板当前版本一致的版本标签)**:
  ```bash
  curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/uninstall.sh | sh
  ```

---

## 2. 安装脚本 `scripts/install.sh` 参数与校验流程

### 2.1 CLI 参数定义

| 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `--server <url>` | 首次安装必填;升级时若 `/etc/nanako-monitor/agent.env` 已存在可省略 | 已装配置中的值 | 面板根地址(如 `https://monitor.example.com`,脚本自动去掉末尾 `/`)。 |
| `--key <agent_key>` | 首次安装必填;升级时若 `/etc/nanako-monitor/agent.env` 已存在可省略 | 已装配置中的值 | 该机器独立的 Agent Key。 |
| `--version <tag>` | 是 | — | 与面板版本一致的标签(如 `v0.1.0`),必须匹配 `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`。 |
| `--insecure-http` | 否 | 关闭 | **仅本地/CI 测试使用**。未传该参数时,若 `--server` 或 `--release-base-url` 不以 `https://` 开头,脚本立即中文报错退出(`AC-45`)。 |
| `--release-base-url <url>` | 否 | `https://github.com/Nanako1900/NanakoMonitor/releases/download` | **仅本地/CI 测试使用**。允许在 `AC-17` 等自动化测试中指向本地模拟 Release 静态服务;未传 `--insecure-http` 时只接受 `https://` 地址。 |

### 2.2 环境前置检查与中文错误提示(`AC-18`)
脚本在改动系统任何文件前依次检查以下条件,任一不满足即向 `stderr` 输出对应中文提示并以非 0 状态码退出:

1. **操作系统**:`uname -s` 必须为 `Linux` → 否则输出:`错误:仅支持 Linux 系统(当前为 <os>)。`
2. **root 权限**:`id -u` 必须为 `0` → 否则输出:`错误:请使用 root 用户执行安装命令。`
3. **CPU 架构**:`uname -m` 映射(`x86_64 -> amd64`,`aarch64 / arm64 -> arm64`),其余一律拒绝 → 输出:`错误:仅支持 amd64 或 arm64 架构(当前为 <arch>)。`
4. **systemd 环境**:`command -v systemctl` 存在且 `/run/systemd/system` 目录存在 → 否则输出:`错误:未检测到正在运行的 systemd,当前版本仅支持使用 systemd 的 Linux 发行版。`
5. **HTTPS 地址强制检查(`AC-45`)**:未显式传入 `--insecure-http` 时,`--server` 与 `--release-base-url` 均必须以 `https://` 开头 → 否则分别输出:`错误:面板地址必须使用 https://(本地测试请显式添加 --insecure-http)。` 或 `错误:下载地址必须使用 https://(本地测试请显式添加 --insecure-http)。`
6. **下载与校验工具**:检查 `curl` 与 `sha256sum` 存在。

### 2.3 SHA256 下载校验与原子安装流程(`AC-11`、`AC-16`、`AC-17`)
> **完整性校验边界说明**:由于 `nanako-agent-linux-${ARCH}` 与 `checksums.txt` 均从同一个 GitHub Release(`${RELEASE_BASE_URL}/${VERSION}/`)获取,该 SHA256 校验的作用是**防止下载过程中发生文件损坏、截断或版本错配(`AC-17`)**,**不能防范 GitHub 仓库/账号失守后攻击者篡改 `v*` 标签或同时替换 Release 二进制与校验文件**。若需增强供应链防篡改能力,可由仓库所有人在 GitHub 开启 `v*` 标签保护规则与 Immutable Releases。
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
# 使用 read-only 而非 true:既禁止 Agent 写入 /home 与 /root,又保留独立 /home 分区在挂载命名空间内可见,确保 statfs 统计与 df -B1 一致(AC-22、AC-24)
ProtectHome=read-only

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
| `AGENT_RELEASE_VERSION` | 否 | 编译注入的 `VERSION` | 生成安装命令与卸载命令时使用的 Release 标签(如 `v0.1.0`)。 |
| `TRUSTED_PROXIES` | 否 | `127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` | 信任的反向代理(如同机/容器网络内 Coolify Traefik)CIDR 列表,逗号分隔;设为 `none` 时不信任任何转发头。详见 `agent-ws-protocol.md` §3.1。 |
| `NANAKO_OAUTH_BASE_URL` | 否 | `https://api.nanako.org` | OAuth 服务根地址。服务端仅裁剪末尾单个可选 `/` 后做**完整字符串精确全等比较**(严禁用前缀匹配),若不严格等于 `https://api.nanako.org` 或 `https://www.nanako.org`,**面板默认拒绝启动(`exit 1`)**,除非同时显式设置 `NANAKO_TEST_MODE=true`。 |
| `NANAKO_TEST_MODE` | 否 | `false` | **严禁在生产开启**。仅在本地/CI 端到端测试中显式设为 `true` 时,才允许使用非官方 `NANAKO_OAUTH_BASE_URL`,启动时持续输出 `WARN` 提示。 |
