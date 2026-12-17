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
   - 发起登录时生成 32 字节随机数编码为**无填充 base64url**(`[A-Za-z0-9_-]{43}`)作为 `state`(避免 Nanako 原样回显时 `=`、`&`、`#` 破坏回调 URL),生成 PKCE `code_verifier` 与 `S256` `code_challenge`,将 `(state, code_verifier, return_to)` 存入有效期 10 分钟的签名临时 Cookie `nanako_oauth`(`HttpOnly; Secure; SameSite=Lax; Path=/auth/callback`)。
   - 回调时校验 `state`,随后以 `application/x-www-form-urlencoded` 调用 `/oauth/token`,同时提交 `client_id`、`client_secret`、`code`、`redirect_uri`、`code_verifier`(所有含 `=` 尾缀的凭据与授权码通过标准 `url.Values` 百分号编码),设置 10 秒 HTTP 超时。
   - 调用 `/oauth/userinfo` 读取 `sub`、`name`、`picture` 后,**立即在内存作用域丢弃** Nanako `access_token` 与 `refresh_token`(可选异步尽力调用 `/oauth/revoke` 撤销刚签发的令牌,失败仅记脱敏错误码,不落库、不打印令牌值),严格满足 `AC-46`。
2. **服务端 SQLite 会话表 + 每次请求实时复核 `ADMIN_SUBS`**:
   - 验证 `sub` 属于内存白名单集合 `ADMIN_SUBS` 后,面板生成 32 字节随机高熵会话令牌,客户端 Cookie `nanako_session` 仅持有该令牌(`HttpOnly; Secure; SameSite=Lax; Path=/; Max-Age=604800`),SQLite `sessions` 表仅存其 `SHA-256` 哈希、`sub`、`name`、`picture`、`expires_at`。
   - 每次请求管理页面或 `/api/v1/admin/*` 时,鉴权中间件同时检查:(a) `sessions` 表存在且未过期;(b) `session.sub` 仍在当前进程启动时加载的 `ADMIN_SUBS` 集合中。若已被移出 `ADMIN_SUBS`,立即删除该会话记录并返回 `403`(`AC-5`)。
   - 退出登录(`POST /api/v1/admin/session/logout`)直接 `DELETE FROM sessions WHERE token_hash = ?` 并清除 Cookie,旧 Cookie 立刻返回 `401`(`AC-6`)。
3. **写操作强制同源 `Origin` 校验**:
   - 对 `/api/v1/admin/*` 的 `POST`、`PUT`、`PATCH`、`DELETE` 请求,中间件解析请求头 `Origin`(必须存在且归一化后的 `scheme://host[:port]` 与 `PUBLIC_URL` 的 Origin 完全相等),不一致或缺失一律返回 `403 ORIGIN_MISMATCH`(`AC-9`)。
4. **通过可替换基地址接入仓库内假 OAuth 服务**:
   - 面板支持可选环境变量 `NANAKO_OAUTH_BASE_URL`(未设置时固定为 `https://api.nanako.org`;非 `https://api.nanako.org` / `https://www.nanako.org` 时在启动日志输出测试模式警告)。
   - 在测试辅助包/命令中实现遵循真实 Nanako 契约细节的本地假 OAuth 服务(校验表单编码、`client_secret_post`、大写 `S256`、精确 `scope=profile`、返回 44 字符带 `=` 尾缀的模拟令牌、支持 UUID 与纯数字两种 `sub` 及错误注入),使 `AC-1` 至 `AC-9` 与 `AC-46` 全部可在 CI 中无外部依赖自动验收。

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
