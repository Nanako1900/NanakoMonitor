# NanakoMonitor

轻量自托管多服务器监控面板：实时状态总览、长周期历史趋势，以及各节点到指定地址（三网 ICMP / TCP）的延迟与丢包监测。

- **安全边界**：Agent 主动单向连接面板，仅上报指标与按目标列表执行 Ping 探测，不提供任何远程命令执行、终端或文件读写能力；管理后台仅允许白名单内的 Nanako 账号通过 OAuth 2.0 登录。
- **单镜像交付**：Go 后端 + React/Vite/TypeScript 前端打包进单个 Docker 镜像，使用纯 Go SQLite（WAL 模式），所有持久化数据与备份统一存放在 `/data`。

---

## 目录布局

后续功能开发按以下目录职责归置代码（数据库表结构已在 `internal/db/migrations/001_initial_schema.sql` 一次性建齐，后续模块无需各自新增迁移文件）：

```text
.
├── Dockerfile                         # 面板单镜像多阶段构建（前端构建 -> Go 静态编译 -> Alpine 运行时）
├── cmd/
│   ├── nanako-server/                 # 面板服务端入口与 seed 模拟数据生成子命令
│   ├── nanako-agent/                  # 被监控机 Agent 入口（Linux amd64/arm64 静态二进制）
│   └── fakeoauth/                     # 仅在 //go:build testoauth 下编译的独立假 OAuth 测试进程
├── internal/
│   ├── config/                        # 容器环境变量解析与启动安全门禁
│   ├── db/                            # SQLite 读写分离连接池（WAL + PRAGMA）与 schema 迁移
│   │   └── migrations/
│   │       └── 001_initial_schema.sql # 全部 12 张表与索引定义（对齐 docs/contracts/data-model.md §2）
│   ├── server/                        # HTTP 路由、/healthz 与嵌入式前端静态资源分发
│   ├── version/                       # 面板与默认 Agent 版本号单一来源（默认 v0.1.0，支持编译期 -ldflags 覆盖）
│   ├── protocol/                      # Agent 与面板共用的 WebSocket 协议消息类型与双端清洗截断规则
│   ├── auth/                          # Nanako OAuth 登录、7 天会话与管理 API 鉴权/Origin 中间件
│   ├── machines/                      # 机器与 Ping 目标管理 API、公开机器 API、Agent WebSocket 接入与目标下发、浏览器实时推送
│   ├── history/                       # 指标与 Ping 历史落库去重、5m/1h 降采样与补算、保留期自动清理、历史查询 API、每日备份与 seed
│   ├── agent/                         # Agent 指标采集、ICMP/TCP 探测、60 分钟缓冲与 WebSocket 上报补传
│   └── testutil/fakeoauth/            # //go:build testoauth 本地假 OAuth 测试服务
├── web/                               # React + Vite + TypeScript 前端工程，构建产物 dist/ 通过 embed.go 编入面板
│   └── src/
│       ├── api/                       # 契约类型、接口请求层与错误处理（公开页与后台共用）
│       ├── live/                      # 浏览器 WebSocket 实时数据
│       ├── charts/                    # 历史指标图与 Ping 图（uPlot）
│       ├── components/、lib/、pages/  # 通用组件与页面框架、工具函数、公开页面
│       ├── admin/                     # 管理后台页面
│       └── mocks/                     # 按契约写的模拟后端，仅用于开发与测试，不进入生产构建
├── scripts/                           # Agent 安装/卸载脚本（install.sh、uninstall.sh）、systemd 单元与 CI 发布/端到端脚本
└── docs/
    ├── PRD.md                         # 产品需求与验收标准（AC-1 至 AC-52）
    ├── ui-spec.md                     # 第一期公开页面与管理后台界面规格
    ├── adr/                           # 架构决策记录（ADR-0001..0003）
    └── contracts/                     # OpenAPI、WebSocket 协议、数据模型、安装发布与假 OAuth 契约
```

---

## 部署

### 在 Coolify 中部署

Coolify 直接使用仓库根目录的 `Dockerfile` 构建并运行单实例容器：

1. **新建应用资源**：在 Coolify 中选择 **New Resource → Application**，关联 GitHub 仓库 `Nanako1900/NanakoMonitor`（分支 `main`），Build Pack 选择 **Dockerfile**，Dockerfile 路径保持默认 `/Dockerfile`。
2. **绑定域名与端口**：
   - 将域名（如 `https://monitor.example.com`）绑定到应用。
   - 容器内部监听端口（Ports Exposes）填 `8080`（与默认 `PORT=8080` 一致）。
3. **挂载持久化存储（必选）**：
   - 在 **Persistent Storage / Volumes** 中添加持久化卷，挂载到容器内路径 **`/data`**。
   - SQLite 主库（`/data/monitor.db`）与每日快照（`/data/backups/`）均存放在 `/data` 下；Coolify 重新构建或重启容器后，只要复用同一 `/data` 卷，机器、目标、会话与历史时序数据均完整保留。
4. **配置环境变量**：
   - 按下方「[环境变量](#环境变量)」表填入 `PUBLIC_URL`、`NANAKO_CLIENT_ID`、`NANAKO_CLIENT_SECRET`、`ADMIN_SUBS`（在 Coolify 中将 `NANAKO_CLIENT_SECRET` 标记为 Secret / Sensitive）。
5. **配置健康检查**：
   - 镜像已内置 `HEALTHCHECK`，也可在 Coolify 健康检查中设置为 `GET /healthz`（端口 `8080`，期望状态码 `200`）。
6. **部署并验证**：点击 **Deploy**，待容器状态变为 Healthy 后访问 `https://<你的域名>/healthz` 确认返回 `{"status":"ok","version":"..."}`，再打开 `/admin` 使用白名单内的 Nanako 账号登录。

### 使用 Docker 直接运行

```bash
# 1. 构建镜像
docker build -t nanako-monitor:latest .

# 2. 创建持久化数据卷并启动容器
docker volume create nanako-monitor-data

docker run -d \
  --name nanako-monitor \
  --restart unless-stopped \
  -p 8080:8080 \
  -v nanako-monitor-data:/data \
  -e PUBLIC_URL="https://monitor.example.com" \
  -e NANAKO_CLIENT_ID="<你的 Nanako Client ID>" \
  -e NANAKO_CLIENT_SECRET="<你的 Nanako Client Secret>" \
  -e ADMIN_SUBS="<你的 Nanako sub>" \
  nanako-monitor:latest

# 3. 验证健康检查
curl -fsS http://127.0.0.1:8080/healthz
```

---

## 环境变量

面板容器支持的全部环境变量（对应 `docs/contracts/agent-install.md` §5.2）：

| 变量名 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `PUBLIC_URL` | 是 | — | 面板对外完整根 URL（如 `https://monitor.example.com`，无尾斜杠），用于拼装 OAuth 回调地址、校验管理 API 写请求 `Origin` 及生成 Agent 安装命令。 |
| `NANAKO_CLIENT_ID` | 登录启用时必填 | 空 | Nanako OAuth 应用 `client_id`。 |
| `NANAKO_CLIENT_SECRET` | 登录启用时必填 | 空 | Nanako OAuth 应用 `client_secret`（服务端绝不写入日志或数据库）。 |
| `ADMIN_SUBS` | 否（生产建议必填） | 空 | 逗号分隔的管理员 `sub` 白名单（自动裁剪首尾空白，按不透明字符串精确匹配，兼容 UUID 与纯数字老账号）。为空或未设置时公开页面正常可用，但任何人均无法登录后台，启动日志会输出 `WARN` 警告。 |
| `PORT` | 否 | `8080` | 容器内 HTTP 监听端口（`1–65535`）。 |
| `DATA_DIR` | 否 | `/data` | SQLite 主库（`monitor.db`）与自动备份目录（`backups/`）所在路径。 |
| `AGENT_RELEASE_VERSION` | 否 | 编译注入的 `VERSION` | 后台生成安装与卸载命令时引用的 GitHub Release 版本标签（如 `v0.1.0`）。 |
| `TRUSTED_PROXIES` | 否 | `127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16` | 信任的反向代理（如 Coolify Traefik）IP/CIDR 列表，逗号分隔；设为 `none` 时不信任任何转发头。 |
| `NANAKO_OAUTH_BASE_URL` | 否 | `https://api.nanako.org` | Nanako OAuth 服务根地址。默认仅允许官方地址 `https://api.nanako.org` 或 `https://www.nanako.org`（仅裁剪单个可选尾 `/` 后精确全等比较）；配置为其他地址时面板默认拒绝启动，除非同时显式开启 `NANAKO_TEST_MODE=true`。 |
| `NANAKO_TEST_MODE` | 否 | `false` | **严禁在生产环境开启**。仅在本地或 CI 自动化测试中设为 `true` 以允许连接本地假 OAuth 服务，开启后启动日志会输出测试模式警告。 |

### Agent 环境变量与运行参数

被监控机器上的 `nanako-agent` 默认从进程环境变量或 `/etc/nanako-monitor/agent.env`（`systemd` `EnvironmentFile`，权限 `0600`）读取配置，不将明文 Key 放在命令行参数中（对应 `docs/contracts/agent-install.md` §3.2）：

| 变量名 / 参数 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `NANAKO_SERVER_URL`（或 `--server`） | 是 | — | 面板根地址（如 `https://monitor.example.com`），Agent 自动映射为 `wss://<host>/api/v1/agent/ws`。默认拒绝 `http://` / `ws://`。 |
| `NANAKO_AGENT_KEY` | 是 | — | 该机器独立的 Agent Key（通过 `Authorization: Bearer` 握手鉴权，绝不写入日志）。 |
| `NANAKO_INSECURE_HTTP`（或 `--insecure-http`） | 否 | `false` | **仅本地/CI 测试使用**。显式开启后才允许连接 `http://` / `ws://` 地址。 |
| `--env-file <path>` | 否 | `/etc/nanako-monitor/agent.env`（环境变量未设置且文件存在时自动读取） | 指定环境配置文件路径。 |
| `--version` | 否 | — | 打印 `nanako-agent` 版本号并退出。 |

Agent 每秒探测一次每个 Ping 目标，超时 1 秒，每分钟上报一条汇总。发送 ICMP 需要 `root` 或 `CAP_NET_RAW`（安装脚本写入的服务以 `root` 运行）；缺少权限时日志会报 `cannot probe target`，该目标没有数据，不会被记成丢包。

### Ping 目标

面板在数据库首次初始化时预置 9 个三网目标（地址见 `docs/contracts/data-model.md` §4），之后可以在后台修改、停用或删除，重启不会重新添加。目标保存后立即下发给应用范围内的在线机器。删除目标会同时删除它的历史数据；数据很多时接口最多等待 10 秒，剩余部分在后台继续清理。

---

## OAuth 应用注册

管理后台仅支持 [Nanako OAuth 2.0](https://docs.nanako.org/nanako/oauth2/) 登录。部署前请先在 Nanako 注册 OAuth 应用：

1. **创建应用**：登录 `nanako.org`，进入开发者后台新建 OAuth 2.0 应用（每个 Nanako 账号仅可注册一个应用，提交后需等待人工审核）。
2. **认证方式与权限范围**：
   - 授权模式：授权码模式 + PKCE（面板固定使用大写 `code_challenge_method=S256` 与随机 `state`）。
   - Token 客户端认证方式：选择 **`client_secret_post`**（通过 `application/x-www-form-urlencoded` 表单提交 `client_id` 与 `client_secret`）。
   - 权限范围（Scope）：仅勾选 **`profile`**（不要勾选 `openid`；面板仅在登录瞬间调用 `/oauth/userinfo` 读取 `sub`、`name`、`picture`，随后立即撤销并丢弃 Nanako 签发的 `access_token` / `refresh_token`，不写入数据库或日志）。
3. **填写回调地址（Redirect URIs）**：
   回调地址必须与面板环境变量 `<PUBLIC_URL>/auth/callback` **逐字符完全一致**（末尾不带 `/`）：
   - **生产回调地址**：`https://<你的面板域名>/auth/callback`（例如 `https://monitor.example.com/auth/callback`）
   - **本地开发回调地址**（可选同时登记）：`http://localhost:8080/auth/callback`（Nanako 仅允许本地开发地址使用 `http://`）
4. **配置面板环境变量**：
   - `PUBLIC_URL`：面板对外完整根地址（如 `https://monitor.example.com`，无尾斜杠）。
   - `NANAKO_CLIENT_ID` / `NANAKO_CLIENT_SECRET`：填入审核通过后获得的凭据。
   - `ADMIN_SUBS`：填入允许访问管理后台的管理员 `sub` 白名单，多个账号用英文逗号分隔（兼容 UUID 与老账号纯数字格式，例如 `0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42`）。若留空，公开监控页面仍正常可用，但管理后台禁止任何人登录。
   - 面板默认直连官方端点 `https://api.nanako.org` 下的 `/oauth/authorize`、`/oauth/token`、`/oauth/userinfo`、`/oauth/revoke`（不使用 `.well-known` 自动发现）。

### 本地无凭据联调（假 OAuth 服务）

本地开发与自动化测试无需真实 Nanako 凭据，可启动仓库内置的假 OAuth 服务（仅在 `-tags testoauth` 下编译，生产二进制绝不包含该代码）：

```bash
# 终端 1：启动本地假 OAuth 服务（加 --manual 可在浏览器显示账号切换页）
go run -tags testoauth ./cmd/fakeoauth \
  --addr 127.0.0.1:18080 \
  --redirect-uris http://localhost:8080/auth/callback \
  --manual

# 终端 2：以测试模式启动面板（严禁在生产环境设置 NANAKO_TEST_MODE=true）
PUBLIC_URL="http://localhost:8080" \
DATA_DIR="$(mktemp -d)" \
NANAKO_TEST_MODE="true" \
NANAKO_OAUTH_BASE_URL="http://127.0.0.1:18080" \
NANAKO_CLIENT_ID="test_client_id_0000000000000000" \
NANAKO_CLIENT_SECRET="test_secret_0000000000000000000000000000000=" \
ADMIN_SUBS="0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42" \
go run ./cmd/nanako-server
```

---

## 安装与卸载

### 支持环境

- **操作系统与架构**：Linux（`x86_64` / `amd64` 或 `aarch64` / `arm64`），使用 `systemd` 管理服务（如 Debian 12、Ubuntu 24.04）。
- **运行要求**：以 `root` 用户执行（命令不带 `sudo`，脚本自身校验 `root` 权限）；系统已安装 `curl` 与 `sha256sum`（`coreutils`），且可访问 GitHub 与面板的 `https://` 地址。

### 1. 首次安装（新建机器 / 重新生成 Key）

在管理后台（`/admin`）新建机器（或对已有机器执行「重新生成 Key」），复制后台生成的一键安装命令，在被监控机器上以 `root` 执行：

```bash
curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/install.sh | sh -s -- \
  --server https://monitor.example.com \
  --key <后台一次性生成的 Agent Key> \
  --version v0.1.0
```

- 脚本默认强制校验 `https://` 地址（拒绝 `http://`，本地或 CI 测试需显式附加 `--insecure-http` 与 `--release-base-url <url>`）。
- 脚本从对应版本的 GitHub Release 下载 `nanako-agent-linux-<amd64|arm64>` 与 `checksums.txt`，SHA256 校验不一致时立即中止安装，不会写入任何系统文件或启动服务。
- 安装完成后自动启用开机自启并启动 `nanako-agent.service`，2 分钟内机器在面板上线。

### 2. 原地升级与幂等重装

已安装 Agent 的机器升级到新版本（例如 `v0.2.0`）时无需再次传入明文 Key，脚本会自动读取并复用本机 `/etc/nanako-monitor/agent.env` 中的配置，原子替换二进制并平滑重启服务（仍指向同一台机器，历史数据保留）：

```bash
curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.2.0/scripts/install.sh | sh -s -- --version v0.2.0
```

*(也可直接执行携带完整 `--server`、`--key`、`--version` 的安装命令进行重装或轮换 Key 后重装。)*

### 3. 卸载 Agent

在被监控机器上以 `root` 执行卸载命令（也可从管理后台机器列表复制）：

```bash
curl -fsSL https://raw.githubusercontent.com/Nanako1900/NanakoMonitor/v0.1.0/scripts/uninstall.sh | sh
```

- 卸载脚本会停止并禁用 `nanako-agent.service`，删除 `/etc/systemd/system/nanako-agent.service`、`/usr/local/bin/nanako-agent` 以及 `/etc/nanako-monitor/` 配置目录（含 `agent.env`）。
- 连接断开 30 秒后面板会将该机器显示为离线，**不会自动删除该机器及其历史数据**；如需连同历史数据彻底移除，请在管理后台删除该机器。

### 4. 被监控机器文件布局与版本发布

| 用途 | 路径 | 权限 | 说明 |
|---|---|---|---|
| Agent 二进制 | `/usr/local/bin/nanako-agent` | `0755` (`root:root`) | `CGO_ENABLED=0` 静态编译二进制 |
| 配置目录 | `/etc/nanako-monitor/` | `0700` (`root:root`) | 仅 `root` 可访问 |
| 环境配置文件 | `/etc/nanako-monitor/agent.env` | `0600` (`root:root`) | 存放 `NANAKO_SERVER_URL`、`NANAKO_AGENT_KEY`、`NANAKO_INSECURE_HTTP` |
| systemd 服务单元 | `/etc/systemd/system/nanako-agent.service` | `0644` (`root:root`) | 开机自启、崩溃自动重启与只读文件系统沙箱保护 |

- **发布新版本**：全仓库版本号单一来源为 `internal/version/version.go` 中的 `Version`（`Dockerfile` 默认直接继承该值，Coolify 构建无需传 `build-arg`）。发新版时只需修改 `internal/version/version.go` 的 `Version` 并合并到 `main`，随后推送匹配的 `v*` 标签（如 `v0.2.0`；标签必须与 `internal/version/version.go` 中的 `Version` 一致，否则发布失败），GitHub Actions（`.github/workflows/release.yml`）会自动构建并上传 `nanako-agent-linux-amd64`、`nanako-agent-linux-arm64` 与 `checksums.txt` 到对应的 GitHub Release。

---

## 备份恢复

### 每日自动快照机制

面板容器自动在持久化卷 `/data/backups/` 下维护 SQLite 一致性单文件快照（`AC-49`）：

- **执行时间**：每日 **UTC `03:00`** 自动生成一份快照；若容器启动时 `/data/backups/` 中尚无快照，或最新一份快照距当前已超过 24 小时，面板会在启动 **5 分钟**后自动补跑一次快照。
- **在线无锁生成**：后台通过独立只读事务执行 `VACUUM INTO '/data/backups/monitor-YYYYMMDD-HHMMSS.db.tmp'`，完成后原子重命名为 `monitor-YYYYMMDD-HHMMSS.db`，全程不阻塞在线 Agent 上报或页面查询，生成的 `.db` 文件紧凑完整且不依赖 `-wal` / `-shm`。
- **自动保留策略**：按文件名时间戳降序仅保留最新 **7 份**快照，自动清理更早的快照文件。

### 从快照恢复数据

按以下 4 步可将面板恢复至 `/data/backups/` 中的任意一份快照（恢复期间必须先停止面板容器，避免进程继续写入 `/data/monitor.db`）：

#### 场景 A：使用 Docker 数据卷（或 Coolify 宿主机容器）

```bash
# 1. 停止面板容器（Coolify 部署请先在 Coolify 控制台点击 Stop 停止应用容器）
docker stop nanako-monitor

# 2. 查看可用快照文件列表（将 nanako-monitor-data 替换为实际挂载的卷名或宿主机目录）
docker run --rm -v nanako-monitor-data:/data alpine:3.23 ls -lh /data/backups/

# 3. 移走或删除现有的主库及 WAL/SHM 文件，并将选定快照复制为 /data/monitor.db
docker run --rm -v nanako-monitor-data:/data \
  -e SNAPSHOT="monitor-20261217-030000.db" \
  alpine:3.23 sh -euxc '
    rm -f /data/monitor.db /data/monitor.db-wal /data/monitor.db-shm
    cp "/data/backups/${SNAPSHOT}" /data/monitor.db
  '

# 4. 重新启动面板容器并验证恢复结果（Coolify 部署请在控制台点击 Start）
docker start nanako-monitor
curl -fsS http://127.0.0.1:8080/healthz
```

#### 场景 B：直接操作本地挂载目录（设数据目录为 `$DATA_DIR`）

```bash
# 1. 停止正在运行的 nanako-server 进程或容器
# 2. 删除现有的 monitor.db 及关联 WAL/SHM 文件
rm -f "$DATA_DIR/monitor.db" "$DATA_DIR/monitor.db-wal" "$DATA_DIR/monitor.db-shm"

# 3. 将选定快照复制为 monitor.db
cp "$DATA_DIR/backups/monitor-YYYYMMDD-HHMMSS.db" "$DATA_DIR/monitor.db"

# 4. 重新启动 nanako-server 并通过 /healthz 与页面确认机器、目标和历史数据已恢复
curl -fsS http://127.0.0.1:8080/healthz
```

---

## 本地开发与检查

```bash
# 前端依赖安装、代码检查与构建
cd web
npm ci
npm run lint
npm test
npm run build
cd ..

# 后端格式化检查、静态检查与全量测试（CI 强制携带 -tags testoauth）
gofmt -l cmd internal web/embed.go
go vet ./...
go vet -tags testoauth ./...
go test -v -race -tags testoauth ./...

# 编译面板与 Agent 二进制
CGO_ENABLED=0 go build ./cmd/nanako-server
CGO_ENABLED=0 go build ./cmd/nanako-agent

# 生成模拟历史数据（AC-29 性能基准：50 台机器 × 9 个目标 × 365 天；加 --include-expired 可同时写入超期样本用于 AC-28 验证）
./nanako-server seed \
  --db /tmp/nanako-bench/monitor.db \
  --machines 50 \
  --targets 9 \
  --days 365
```

`scripts/ci/test-agent-ping-netem.sh` 用 `tc netem` 验证真实 Agent 的丢包率与延迟（AC-33、AC-35、AC-36），需要 Linux、`root` 和一台已上线的本机 Agent；CI 的 Agent Install E2E 会自动运行它，用法见 `--help`。

### 前端开发

在 `web/` 目录下：

- `npm run dev`：请求本机 `127.0.0.1:8080` 上的面板服务端。
- `npm run dev:mock`：使用模拟数据，不需要后端。在地址后加 `?mock=<场景>` 切换场景（同一标签页内保持，`?mock=default` 恢复）：

| 场景 | 内容 |
|---|---|
| `default` | 在线、高占用、长名称、离线、等待连接的机器各一台,另有一台未公开的机器(`内网备份-05`)只在后台可见 |
| `empty` | 没有机器 |
| `no-targets` | 没有 Ping 目标 |
| `many` | 100 台机器，每台 30 个 Ping 目标 |
| `error` / `slow` | 接口全部返回 500(后台会话除外) / 延迟 3 秒 |
| `ws-down` | 实时连接 3 秒后断开，随后自动恢复 |
| `flap` / `removed` | 第一台机器 5 秒后离线再恢复 / 被移除 |
| `unauthorized` | 后台:未登录,接口返回 401 |
| `expired` | 后台:实时连接 5 秒后以 `4401` 关闭,之后接口返回 401 |
| `forbidden` | 后台:账号已移出白名单,接口返回 403 |
| `origin` | 后台:访问地址与 `PUBLIC_URL` 不一致,写操作返回 403,实时连接握手失败 |
| `write-error` | 后台:读取正常,写操作(包括退出)返回 500 |
| `session-error` / `no-avatar` | 后台:会话接口返回 500 / 账号没有头像 |

界面有浅色和深色两套主题,跟随系统设置。改样式时两套都要看,可在浏览器开发者工具里模拟 `prefers-color-scheme`;设计变量和对比度要求见 `docs/ui-spec.md` §1。

后台地址是 `/admin`。模拟环境没有登录页,跳转到 `/auth/login` 后显示"页面不存在"属于正常现象。新建机器或重新生成 key 后约 8 秒会模拟 agent 上线。修改只保存在内存里,刷新页面后复原。
