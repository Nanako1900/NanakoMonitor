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
│   ├── nanako-server/                 # 面板服务端入口（后续在此扩展 seed 模拟数据子命令）
│   ├── nanako-agent/                  # 被监控机 Agent 入口（Linux amd64/arm64 静态二进制）
│   └── fakeoauth/                     # [待 NNK-10 添加] 仅在 //go:build testoauth 下编译的独立假 OAuth 进程
├── internal/
│   ├── config/                        # 容器环境变量解析与启动安全门禁
│   ├── db/                            # SQLite 读写分离连接池（WAL + PRAGMA）与 schema 迁移
│   │   └── migrations/
│   │       └── 001_initial_schema.sql # 全部 12 张表与索引定义（对齐 docs/contracts/data-model.md §2）
│   ├── server/                        # HTTP 路由、/healthz 与嵌入式前端静态资源分发
│   ├── version/                       # 编译期注入版本号（默认 v0.1.0）
│   ├── protocol/                      # Agent 与面板共用的 WebSocket 协议消息类型与双端清洗截断规则
│   ├── auth/                          # [待 NNK-10 添加] Nanako OAuth 登录、会话与管理 API 鉴权中间件
│   ├── agent/                         # Agent 指标采集、60 分钟环形缓冲与 WebSocket 上报补传
│   └── testutil/fakeoauth/            # [待 NNK-10 添加] //go:build testoauth 本地假 OAuth 测试服务
├── web/                               # React + Vite + TypeScript 前端工程，构建产物 dist/ 通过 embed.go 编入面板
├── scripts/                           # [待 NNK-16 添加] install.sh / uninstall.sh 与 systemd 单元模板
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

---

## OAuth 应用注册

> 待 `NNK-10` 补充 Nanako 开发者后台 OAuth 应用注册步骤、权限范围（`scope=profile`）及生产/本地回调地址（`<PUBLIC_URL>/auth/callback`）配置说明。

---

## 安装与卸载

> 待 `NNK-16` 补充被监控 Linux 机器的一键安装、原地升级与卸载命令说明。

---

## 备份恢复

> 待 `NNK-15` 补充 `/data/backups` 每日自动快照机制与从任意快照恢复数据的操作步骤。

---

## 本地开发与检查

```bash
# 前端依赖安装、代码检查与构建
cd web
npm ci
npm run lint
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
```
