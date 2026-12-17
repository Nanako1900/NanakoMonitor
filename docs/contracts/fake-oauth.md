# 自动化测试本地假 OAuth 服务契约

本文规定仓库内用于自动化测试与本地联调的假 Nanako OAuth 2.0 服务规范(对应 `docs/PRD.md` "契约需要覆盖 → 用于自动化测试的本地假 OAuth 服务",架构决策见 `docs/adr/0003-oauth-session-and-mock-auth.md`)。

**设计目标**:忠实复现真实 [Nanako OAuth 2.0](https://docs.nanako.org/nanako/oauth2/) 的协议细节与报错约束,使 CI 在零真实凭据的前提下完整覆盖 `AC-1` 至 `AC-9` 与 `AC-46`,同时防止"测试通过但线上因 Nanako 严格校验而失败"。

---

## 1. 接入方式与生产隔离硬约束

1. **编译期物理隔离(`//go:build testoauth`)**:
   - 假 OAuth 服务包(`internal/testutil/fakeoauth`)及供前端/QA Playwright 端到端测试使用的独立进程入口(`cmd/fakeoauth`)**全部添加 Go 构建标签 `//go:build testoauth`**。
   - 生产镜像构建(`Dockerfile` 中的 `go build`)不带 `testoauth` 标签,**生产 `nanako-server` 二进制内绝不包含假 OAuth 服务代码,也不提供任何启动假 OAuth 的子命令**。
   - **CI 强制标签与防静默跳过硬约束(`AC-51`)**:
     - `AC-51` 的 GitHub Actions 后端测试命令**必须显式携带 `-tags testoauth`**(即 `go test -tags testoauth ./...`),本地全量测试脚本同样默认带上该标签。
     - `AC-1` 至 `AC-9`(及 `AC-46`)所在的认证集成测试包中,**必须包含一个带反向构建标签 `//go:build !testoauth` 的守卫测试文件**(例如 `TestOAuthAcceptanceRequiresTestOAuthBuildTag` 直接调用 `t.Fatal("AC-1..AC-9 测试必须携带 -tags testoauth 运行,禁止静默跳过")`):一旦有人或 CI 漏传 `-tags testoauth` 执行 `go test ./...`,测试立即显式失败而非静默跳过,同时由于是 `*_test.go` 文件,生产 `go build` 仍不会将其编入正式二进制。
   - 在 `go test -tags testoauth ./...` 中可通过 `httptest.NewServer` 一行启动内存实例;端到端测试通过 `go run -tags testoauth ./cmd/fakeoauth --addr 127.0.0.1:18080` 独立启动。
2. **面板运行期防误配门禁**:
   - 面板默认固定连接 `https://api.nanako.org`。判断官方地址时仅裁剪末尾单个可选 `/` 后做**完整字符串精确全等比较**(严禁使用前缀匹配),当 `NANAKO_OAUTH_BASE_URL` 不严格等于 `https://api.nanako.org` 或 `https://www.nanako.org` 时,**面板进程默认直接报错拒绝启动(`exit 1`)**,除非同时显式注入环境变量 `NANAKO_TEST_MODE=true`(启动时持续输出测试模式 `WARN` 日志)。
   - 测试环境下向面板注入:
     - `NANAKO_TEST_MODE=true`
     - `NANAKO_OAUTH_BASE_URL=http://127.0.0.1:<port>`
     - `NANAKO_CLIENT_ID=test_client_id_0000000000000000`
     - `NANAKO_CLIENT_SECRET=test_secret_0000000000000000000000000000000=`(刻意带末尾 `=`,验证表单 `%3D` 编码!)
     - `ADMIN_SUBS=0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f,42`(同时覆盖新账号 UUID 格式与老账号纯数字格式 `sub`)
   - 严禁在仓库任何配置或测试中放入真实 Nanako 凭据。

---

## 2. 完整模拟的四个端点与真实约束复现

假 OAuth 服务仅在根路径提供以下四个端点,**刻意不提供可用的 `/.well-known/openid-configuration`**(若被请求直接返回 `500` 并使测试失败,确保面板绝未误调 `.well-known` 自动发现)。

### 2.1 `GET /oauth/authorize`
按真实 Nanako 校验顺序检查查询参数:

1. `client_id`、`redirect_uri` 必填,且 `redirect_uri` 必须与预注册列表**逐字节完全一致**(否则直接返回 `400` JSON `{"error":"invalid_redirect_uri"}`,不重定向)。
2. `response_type` 必须为 `code`(否则返回 `400 unsupported_response_type`)。
3. `scope` 按单个空格切分校验:
   - 首尾多余空格或连续双空格直接返回 `400 {"error":"invalid_scope","error_description":"scope '' 不被允许"}`。
   - 默认只允许 `profile`(若面板误传 `openid profile`,立即返回 `400 invalid_scope`,与真实网页注册应用一致)。
4. `code_challenge` 与 `code_challenge_method`:
   - 严格区分大小写:**仅当 `code_challenge_method == "S256"` 时按 SHA-256 校验**;若误传小写的 `"s256"` 则按 `"plain"` 记录,从而在换取 token 时必然触发 `code_verifier 验证失败`。
5. `state` 原样无转义拼接回回调 URL(`?code=<44字符带=>&state=<原样state>`),从而在面板误生成含 `=`、`&`、`#` 的不安全 `state` 时立刻暴露缺陷。
6. **测试交互模式**:
   - 自动模式(CI 默认):直接 `302` 重定向回 `redirect_uri?code=...&state=...`(可通过预设当前模拟登录用户或测试头/查询桩切换不同账号,如管理员 UUID 账号、管理员数字老账号 `sub="42"`、非白名单普通账号 `sub="9999"`、或用户点击拒绝返回 `?error=access_denied&state=...`)。
   - 浏览器手动联调模式:渲染一个极简本地账号选择页(一键选择"以管理员登录 / 以无权限用户登录 / 模拟拒绝授权")。

### 2.2 `POST /oauth/token`
严格复现真实 Nanako 限制:

1. **`Content-Type` 必须为 `application/x-www-form-urlencoded`**(若传 `application/json` 或使用 `Authorization: Basic` 头而非表单 `client_id` + `client_secret`,直接返回 `400 unsupported_grant_type` 或 `401 invalid_client`)。
2. 校验 `grant_type == "authorization_code"`、`code` 未被使用且未超过 10 分钟、`redirect_uri` 与 `/oauth/authorize` 逐字节一致。
3. 同时校验 `client_secret` 匹配及 PKCE `BASE64URL_NOPAD(SHA256(code_verifier)) == code_challenge`(任一不匹配返回 `400 {"error":"invalid_grant","error_description":"code_verifier 验证失败"}` 或 `401 {"error":"invalid_client"}`)。
4. 支持故障注入开关(如模拟上游返回 `500` 或 `400 invalid_grant`),供 `AC-4` 验证登录失败页。
5. 成功返回 `200 OK`(注意**不含 `id_token`**,且 `access_token` 与 `refresh_token` 均为 44 字符以 `=` 结尾的不透明字符串):
   ```json
   {
     "access_token": "fake_at_aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA=",
     "token_type": "Bearer",
     "expires_in": 7200,
     "refresh_token": "fake_rt_zY9xW7vU5tS3rQ1pN9mL7kJ5hG3fE1dC9bA=",
     "scope": "profile"
   }
   ```

### 2.3 `GET /oauth/userinfo`
1. 校验 `Authorization: Bearer <access_token>`(前缀 `Bearer ` 大小写敏感;无效或已撤销返回 `401 {"error":"invalid_token"}`)。
2. 成功返回 `200 OK`:
   ```json
   {
     "sub": "0198c4a1-7f3e-7b21-9d04-1a2b3c4d5e6f",
     "name": "nanako",
     "picture": "https://cdn.nanako.org/avatars/demo.png"
   }
   ```
   *(支持模拟未设置头像时 `picture: ""` 的账号,验证前端默认头像兜底。)*

### 2.4 `POST /oauth/revoke`
校验 `application/x-www-form-urlencoded` 表单中的 `client_id`、`client_secret`、`token`(及可选 `token_type_hint`),标记对应模拟令牌失效并返回 `200 {}`。

---

## 3. 自动化测试必测用例矩阵(`AC-1`..`AC-9`、`AC-46`)

| 验收项 | 假 OAuth 配合验证方式 |
|---|---|
| `AC-1` | 未携带 Cookie 请求 `GET /admin/machines` 断言 `302` 跳转到假 OAuth `/oauth/authorize`;直接请求 `GET /api/v1/admin/machines` 断言 `401` 且响应体不含机器数据。 |
| `AC-2` | 使用白名单内的 UUID `sub` 与纯数字 `sub="42"` 走完回调,断言 `GET /api/v1/admin/session` 返回 `200` 及正确的 `name`、`picture`。 |
| `AC-3` | 使用不在 `ADMIN_SUBS` 中的 `sub="9999"` 完成回调,断言返回 `403` "无权限" HTML、响应无 `nanako_session` Set-Cookie,再次访问 `/admin` 仍 `302` 跳转登录。 |
| `AC-4` | 分别测试:(1) 篡改/缺失回调 `state`;(2) 假 OAuth `/oauth/token` 注入失败;断言均不写 `sessions` 表、返回含 `/auth/login` 重新登录入口的失败页。 |
| `AC-5` | 登录成功后,用移除该 `sub` 后的 `ADMIN_SUBS` 重建面板实例(复用同一 SQLite 文件),携带原 Cookie 请求 `/api/v1/admin/machines` 断言返回 `403`。 |
| `AC-6` | 调用 `POST /api/v1/admin/session/logout` 后,携带原 Cookie 值再次请求 `/api/v1/admin/session` 断言返回 `401`。 |
| `AC-7` | 检查登录成功回调响应头 `Set-Cookie`,断言同时包含 `HttpOnly`、`Secure`、`SameSite=Lax` 与 `Max-Age=604800`;在数据库中将 `expires_at` 拨至过去时间后断言请求返回 `401`。 |
| `AC-8` | 以空 `ADMIN_SUBS=""` 启动面板,断言启动日志包含警告、`GET /api/v1/public/machines` 返回 `200`、任何账号完成 OAuth 回调均被拒之门外(`403`)。 |
| `AC-9` | 携带有效管理 Cookie 但 `Origin: https://evil.example.com`(或缺失 `Origin`)调用 `POST`/`PATCH`/`PUT`/`DELETE /api/v1/admin/*`,断言一律返回 `403`。 |
| `AC-46` | 完成登录与失败流程后,扫描整个 SQLite 库所有表文本内容与捕获的服务端日志缓冲区,断言假 OAuth 签发的 `fake_at_...`、`fake_rt_...`、`client_secret` 与机器明文 `nm_...` 出现次数全部为 `0`。 |
