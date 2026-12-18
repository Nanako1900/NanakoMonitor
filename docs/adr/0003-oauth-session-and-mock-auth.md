# 0003 Nanako OAuth 登录会话、CSRF 防护与本地假 OAuth 测试机制

状态:提议

## 背景

`docs/PRD.md` 对管理后台认证与安全边界作出了明确规定:

- 仅使用 Nanako OAuth 2.0 四个手动配置端点(`/oauth/authorize`、`/oauth/token`、`/oauth/userinfo`、`/oauth/revoke`),禁止使用返回错误 `/api/v1` 前缀的 `.well-known` 自动发现("约束 → 登录")。
- 授权码模式开启 PKCE(`code_challenge_method=S256`,大小写敏感)与 `state`,`scope` 只申请 `profile`,Token 接口使用表单编码与 `client_secret_post`;Nanako 不签发 `id_token`,`sub` 既可能是 UUID 也可能是老账号数字,一律按不透明字符串处理("约束 → 登录")。
- 面板不得保存 Nanako 的 `access_token` 和 `refresh_token`,数据库与日志均不可出现它们(`AC-46`)。
- 会话有效期 7 天,Cookie 带 `HttpOnly`、`Secure`、`SameSite=Lax`(`AC-7`);点击退出立即失效(`AC-6`);当某管理员的 `sub` 从 `ADMIN_SUBS` 移除并重启面板后,已登录会话的下一次管理请求必须立即返回 401 或 403(`AC-5`);`ADMIN_SUBS` 为空时公开页正常、后台禁止任何人登录并打印启动警告(`AC-8`)。
- 管理 API 写操作(`POST`/`PUT`/`PATCH`/`DELETE`)校验 `Origin` 与 `PUBLIC_URL` 一致,否则返回 403(`AC-9`)。
- 仓库公开,自动化测试不能依赖真实 Nanako 凭据,需在契约中约定本地假 OAuth 服务("给小队的说明 → 契约需要覆盖")。

## 决定

1. **手动四端点 OAuth 客户端 + 严格编码规则**:
   - 默认上游根地址为 `https://api.nanako.org`,固定拼接 `/oauth/authorize`、`/oauth/token`、`/oauth/userinfo`、`/oauth/revoke` 四个路径,不引入任何 OIDC `.well-known` 发现库。
   - 发起登录时生成 32 字节随机数编码为**无填充 base64url**(`[A-Za-z0-9_-]{43}`)作为 `state`(避免 Nanako 原样回显时 `=`、`&`、`#` 破坏回调 URL),生成 PKCE `code_verifier` 与 `S256` `code_challenge`,将 `(state, code_verifier, return_to, exp)` 存入有效期 10 分钟的 HMAC-SHA256 签名临时 Cookie `nanako_oauth`(`HttpOnly; Secure; SameSite=Lax; Path=/auth/callback`)。签名密钥由面板进程每次启动时通过 `crypto/rand` 随机生成 32 字节并**仅保存在进程内存中**(不落盘、不写库、无需额外环境变量,**严禁复用 `NANAKO_CLIENT_SECRET`**;若面板恰好在 10 分钟登录跳转中途重启,该次未完成回调按 `AC-4` 提示重新登录即可,不影响已建立的 7 天管理会话)。
   - 回调时校验 `state`,随后以 `application/x-www-form-urlencoded` 调用 `/oauth/token`,同时提交 `client_id`、`client_secret`、`code`、`redirect_uri`、`code_verifier`(所有含 `=` 尾缀的凭据与授权码通过标准 `url.Values` 百分号编码),设置 10 秒 HTTP 超时。
   - 调用 `/oauth/userinfo` 读取 `sub`、`name`、`picture` 后,**立即在内存作用域丢弃** Nanako `access_token` 与 `refresh_token`(可选异步尽力调用 `/oauth/revoke` 撤销刚签发的令牌,失败仅记脱敏错误码,不落库、不打印令牌值),严格满足 `AC-46`。
2. **服务端 SQLite 会话表 + 每次请求实时复核 `ADMIN_SUBS`**:
   - 验证 `sub` 属于内存白名单集合 `ADMIN_SUBS` 后,面板生成 32 字节随机高熵会话令牌,客户端 Cookie `nanako_session` 仅持有该令牌(`HttpOnly; Secure; SameSite=Lax; Path=/; Max-Age=604800`),SQLite `sessions` 表仅存其 `SHA-256` 哈希、`sub`、`name`、`picture`、`expires_at`。
   - 每次请求管理页面或 `/api/v1/admin/*` 时,鉴权中间件同时检查:(a) `sessions` 表存在且未过期(否则返回 `401 UNAUTHORIZED`);(b) `session.sub` 仍在当前进程启动时加载的 `ADMIN_SUBS` 集合中。若已被移出 `ADMIN_SUBS`(或 `ADMIN_SUBS` 为空),立即删除该会话记录、关闭关联的 `/api/v1/admin/ws` 连接并返回 `403 FORBIDDEN`(`AC-5`、`AC-8`)。
   - 退出登录(`POST /api/v1/admin/session/logout`)直接 `DELETE FROM sessions WHERE token_hash = ?`、立即以 Close `4401` 断开绑定该会话的所有活跃 `/api/v1/admin/ws` 连接并清除 Cookie,旧 Cookie 立刻返回 `401`(`AC-6`);后台心跳同样在会话满 7 天到期时主动断开对应管理端 WebSocket。
3. **写操作强制同源 `Origin` 校验**:
   - 在通过上述会话校验(`401 UNAUTHORIZED`)与 `ADMIN_SUBS` 白名单校验(`403 FORBIDDEN`)之后,对 `/api/v1/admin/*` 的 `POST`、`PUT`、`PATCH`、`DELETE` 请求及 `/api/v1/admin/ws` 握手请求,中间件解析请求头 `Origin`(必须存在且归一化后的 `scheme://host[:port]` 与 `PUBLIC_URL` 的 Origin 完全相等),不一致或缺失一律返回 `403 ORIGIN_MISMATCH`(`AC-9`)。
4. **编译期与运行期双重隔离的本地假 OAuth 服务**:
   - **编译期隔离**:假 OAuth 服务实现(`internal/testutil/fakeoauth` 及端到端测试独立二进制 `cmd/fakeoauth`)全部置于 Go 构建标签 `//go:build testoauth` 下,**生产构建的 `nanako-server` 镜像中绝不编译任何假 OAuth 代码或子命令**。
   - **运行期门禁**:`NANAKO_OAUTH_BASE_URL` 未设置时固定为 `https://api.nanako.org`。判断是否为官方地址时,仅允许裁剪末尾单个可选 `/`,随后**对规范化后的完整字符串做精确全等比较**(`normalized == "https://api.nanako.org" || normalized == "https://www.nanako.org"`,其中 `https://www.nanako.org` 同样为官方地址的依据见 [Nanako OAuth 2.0 官方文档](https://docs.nanako.org/nanako/oauth2/) *Endpoints* 一节:*"The same four paths are also served from https://www.nanako.org. Either host works; pick one and use it consistently."*,面板默认值仍保持 `https://api.nanako.org`),**严禁使用前缀匹配(`HasPrefix`)**(防止 `https://api.nanako.org.evil.com` 绕过);若不等于上述两个官方地址之一,面板启动时**默认直接输出致命错误并退出(`exit 1`)**,仅当同时显式设置 `NANAKO_TEST_MODE=true` 时才允许启动并持续打印测试模式 `WARN` 日志,杜绝生产环境误配接入假登录服务。
   - 假 OAuth 服务完整校验表单编码、`client_secret_post`、大写 `S256`、精确 `scope=profile`、返回 44 字符带 `=` 尾缀的模拟令牌、支持 UUID 与纯数字两种 `sub` 及错误注入,使 `AC-1` 至 `AC-9` 与 `AC-46` 全部可在 CI 中无外部依赖自动验收。

## 备选方案

### 方案 A:无状态签名 JWT Cookie 保存管理会话
- **优点**:每次管理 API 请求少一次 SQLite 主键查询。
- **放弃原因**:无法直接满足 `AC-6`("点退出会话立即失效,旧 cookie 调用返回 401"),除非再引入服务端黑名单表,反而比直接查 SQLite 主键更复杂;在 WAL 模式下按主键查 `sessions` 耗时 < 0.1 ms。

### 方案 B:在单元测试中 Mock Go 接口,不提供独立 HTTP 假 OAuth 服务
- **优点**:测试代码更少。
- **放弃原因**:无法在浏览器端到端测试(如 Playwright)和容器黑盒测试中完整走通 302 跳转、Cookie 属性(`AC-7`)、表单 `%3D` 编码和 `state` 篡改(`AC-4`)等真实 HTTP 交互。

## 后果

- **变容易的**:会话吊销(`AC-6`)、白名单移除重启生效(`AC-5`)、面板容器重建后会话保持(`AC-48`)都具备确定性行为;CI 与本地开发完全不需要真实 Nanako OAuth 凭据。
- **变困难的**:需要定期清理 `sessions` 表中的过期行(复用每小时数据清理任务顺带执行 `DELETE FROM sessions WHERE expires_at < ?`)。
- **需要留意的**:`Cookie` 固定带 `Secure` 属性(`AC-7`);现代浏览器在 `http://localhost` 下原生允许读写 `Secure` Cookie,而 Go `net/http/cookiejar` 在 `http://127.0.0.1` 非 TLS 测试中默认不自动回传 `Secure` Cookie,HTTP 集成测试需显式携带 Cookie 头或使用 `httptest.NewTLSServer`。

## 回退

- 若未来需要支持多实例共享会话或吊销某个管理员的全部设备会话,现有 `sessions(token_hash, sub, ...)` 表结构已支持按 `sub` 批量失效或平滑迁移至 PostgreSQL / Redis,无需修改前端或浏览器 Cookie 协议。
