# NanakoMonitor 界面规格(第一期)

状态:提议 · 对应 `docs/PRD.md` AC-2、AC-10、AC-12、AC-14、AC-20、AC-21、AC-23、AC-25、AC-27、AC-30–AC-32、AC-37–AC-39、AC-42、AC-43 的界面部分。

字段名、枚举值、错误码一律引用 `docs/contracts/openapi.yaml`(下称 OpenAPI)和 `docs/contracts/browser-ws-protocol.md`(下称 WS 协议),本文不另起别名。两者与本文冲突时以契约为准。各 AC 落在哪一节见 [§12](#12-ac-对照)。

## 0. 通用约定

- **语言与时区**:界面只有中文;所有时间按浏览器所在时区显示。
- **技术**:React + Vite + TypeScript,图表用 uPlot。本文不规定组件库;下文"新增"的组件都很小,自行实现。
- **文本安全**:机器名、`system_info` 各字段、`mountpoint`、目标名、`error.message` 一律作为纯文本渲染,不作为 HTML 插入。
- **公开页数据边界**(AC-40):公开页面只读 `/api/v1/public/*` 和 `/api/v1/public/ws`,不显示 IP、主机名、agent 版本或目标地址。
- **格式**:

| 数据 | 规则 | 示例 |
|---|---|---|
| 字节量(`*_bytes`) | 1024 进制,保留 1 位小数,单位 B / KiB / MiB / GiB / TiB | `2.0 GiB` |
| 速率(`*_bps`) | 同上加 `/s`(单位见 [§13](#13-契约差异与默认处理) 第 1 条) | `1.2 MiB/s` |
| 百分比 | 1 位小数 | `37.4%` |
| 延迟、抖动(`*_ms`) | 1 位小数 | `31.6 ms` |
| 负载 | 2 位小数 | `1.42` |
| 运行时长(`uptime_seconds`) | ≥ 1 天:`N 天 N 小时`;< 1 天:`N 小时 N 分`;< 1 小时:`N 分` | `10 天 0 小时` |
| 绝对时间 | `YYYY-MM-DD HH:mm:ss` | `2026-12-17 18:48:02` |
| 相对时间 | < 60 秒"刚刚";< 60 分"N 分钟前";< 24 小时"N 小时前";其余"N 天前"。每 10 秒刷新一次;鼠标悬停 / 长按显示绝对时间 | `3 分钟前` |
| 空值 | `null` 或缺失显示 `—` | |

## 1. 设计变量

取值以 `web/src/styles.css` 开头的 `:root` 为准,本节与它保持一致;组件里只引用变量名,不写颜色值。

**主题**:浅色、深色各一组颜色,由 `prefers-color-scheme` 跟随系统设置,没有手动开关。`html` 声明 `color-scheme: light dark`,原生控件和滚动条一起切换。图表颜色由 uPlot 在创建实例时通过 `getComputedStyle` 从**图表所在的元素**读取;系统切换主题或对比度时重建图表实例。

**用色原则**:界面只有黑白灰,颜色只出现在数据和状态上。主按钮、开关、轻提示用墨色 `--color-primary`(深色主题下反转);品牌蓝 `--color-focus` 只用于键盘焦点。链接与正文同色,悬停加下划线。

**指标色**:CPU 蓝、内存紫、磁盘青绿、网络靛蓝,只用在标签前的小方块、占用条和曲线上,文字不用。组件用 `data-metric="cpu|mem|disk|net"` 标明指标类型,样式表据此把 `--chart-1`、`--chart-2`、`--chart-fill` 指到该指标的颜色;小方块、占用条正常段和曲线都只读 `--chart-*`。

**系统偏好**:`prefers-reduced-transparency: reduce` 时页头、时间范围栏、悬浮导航的毛玻璃退回实色;`prefers-contrast: more` 时加深边框和次要文字,毛玻璃同样退回实色;`prefers-reduced-motion` 见 [§1.3](#13-尺寸字体与动效)。

**文字颜色规则**:文字只用 `--color-text`、`--color-text-muted`、`--color-danger`,以及实色底上的 `--color-on-primary`、`--color-on-danger`。`--color-online`、`--color-offline`、`--color-pending`、`--color-warning` 是**状态色,只用于图标、占用条和边框,不用作文字颜色**。

### 1.1 颜色

| 变量 | 浅色 | 深色 | 用途 |
|---|---|---|---|
| `--color-bg` / `--color-shell` | `#fbfbfb` / `#f3f3f4` | `#101013` / `#0a0a0d` | 页面背景 / 后台外壳 |
| `--color-surface` | `#ffffff` | `#17171a` | 卡片、表格、对话框 |
| `--color-subtle` | `#f4f4f5` | `#2a2a2d` | 命令块、卡片按下 |
| `--color-hover` / `--color-selected` | `#f4f4f5` / `#eeeef0` | `#212124` / `#2f2f33` | 悬停底色 / 当前导航项 |
| `--color-border` / `-strong` | `#e4e4e7` / `#d4d4d8` | `rgba(255, 255, 255, 0.09)` / `0.16` | 卡片边框、分隔线 / 悬停边框、虚线框 |
| `--color-control` | `#8b8b94` | `rgba(255, 255, 255, 0.36)` | 输入框和选择列表的边框、关闭状态的开关底槽 |
| `--color-track` | `#eeeef0` | `#2a2a2d` | 占用条底槽、骨架 |
| `--color-text` / `-muted` | `#09090b` / `#64636e` | `#fafafa` / `#9f9fa9` | 正文、链接 / 次要文字、标签 |
| `--color-primary` / `-hover` | `#18181b` / `#27272a` | `#e4e4e7` / `#f4f4f5` | 墨色:主按钮、打开的开关、轻提示、标记 |
| `--color-on-primary` | `#fafafa` | `#18181b` | 墨色底上的文字 |
| `--color-focus` | `#0070e3` | `#5fa7ff` | 键盘焦点 |
| `--color-danger` | `#cc0012` | `#ff6568` | 占用 ≥ 90%、错误文字、"离线"文字 |
| `--color-danger-fill` / `-hover` | `#e40014` / `#c40011` | `#d4000f` / `#b8000d` | 危险按钮底色 |
| `--color-on-danger` | `#ffffff` | `#ffffff` | 危险按钮上的文字 |
| `--color-danger-soft` | `#fdeced` | `#3a1719` | "离线"徽标底色、危险操作悬停 |
| `--color-warning-soft` | `#fef7e6` | `#2e240f` | 横条底色 |
| `--color-online` | `#15a047` | `#3fcf6e` | 在线(状态色) |
| `--color-offline` | `#e40014` | `#ff6568` | 离线(状态色) |
| `--color-offline-line` / `-tint` | `rgba(228, 0, 20, x)`,x = 0.32 / 0.035 | `rgba(255, 101, 104, x)`,x = 0.38 / 0.06 | 总览卡片离线说明框的边框 / 底色 |
| `--color-pending` | `#84848d` | `#7f7f89` | 等待连接(状态色) |
| `--color-warning` | `#c27400` | `#f5a524` | 占用 ≥ 80%、横条边框和图标(状态色) |
| `--color-segment` / `-on` | `#f4f4f5` / `#ffffff` | `#17171a` / `#2f2f33` | 时间范围切换的底槽 / 选中项 |
| `--color-card-foot` | `#fafafa` | `#141417` | 总览卡片底部信息条 |
| `--color-backdrop` / `--color-mask` | `rgba(9, 9, 11, 0.18)` / `rgba(255, 255, 255, 0.6)` | `rgba(0, 0, 0, 0.55)` / `rgba(23, 23, 26, 0.6)` | 对话框遮罩 / 图表刷新遮罩 |
| `--shadow-card` / `--shadow-raised` | 见 `styles.css` | 见 `styles.css` | 卡片 / 菜单、对话框、轻提示、悬浮导航、卡片悬停 |
| `--cpu` / `-2` / `-fill` | `#2171cc` / `#5894e0` / `rgba(33, 113, 204, 0.1)` | `#5fa7ff` / `#4c88d3` / `rgba(95, 167, 255, 0.14)` | CPU、负载、进程 |
| `--mem` / `-2` / `-fill` | `#8250df` / `#a67fe8` / `rgba(130, 80, 223, 0.1)` | `#b392f0` / `#9479c5` / `rgba(179, 146, 240, 0.14)` | 内存 |
| `--disk` / `-2` / `-fill` | `#0f8a7e` / `#45a198` / `rgba(15, 138, 126, 0.1)` | `#3cc5b0` / `#34a292` / `rgba(60, 197, 176, 0.14)` | 磁盘、挂载点 |
| `--net` / `-2` / `-fill` | `#5b5bd6` / `#8c8ce2` / `rgba(91, 91, 214, 0.1)` | `#8e8cf5` / `#7675c9` / `rgba(142, 140, 245, 0.14)` | 网络、流量、连接、ping |
| `--chart-grid` | `#f0f0f2` | `#1f1f23` | 网格线 |
| `--loss-1` … `--loss-5` | `rgba(228, 0, 20, x)`,x = 0.08 / 0.18 / 0.32 / 0.5 / 0.8 | `rgba(255, 101, 104, x)`,x = 0.14 / 0.26 / 0.42 / 0.6 / 0.86 | 丢包着色,见 [§6.3](#63-ping-图) |
| `--loss-hatch` | `rgba(255, 255, 255, 0.55)` | `rgba(0, 0, 0, 0.45)` | 100% 丢包的斜纹 |

### 1.2 对比度

按 WCAG 公式计算(半透明色先与底色混合,小数向下取整)。文字都不低于 4.5:1,图标、占用条、图表曲线、焦点环、输入框边框和开关底槽都不低于 3:1。卡片边框和分隔线只是装饰,不作要求。

| 前景 / 背景 | 浅色 | 深色 |
|---|---|---|
| `text` / `bg` · `surface` · `shell` · `subtle` · `selected` · `warning-soft` · `segment-on` | 19.22 · 19.89 · 17.94 · 18.10 · 17.17 · 18.62 · 19.89 | 18.19 · 17.13 · 18.94 · 13.70 · 12.77 · 14.62 · 12.77 |
| `text-muted` / `bg` · `surface` · `shell` · `subtle` · `selected` · `card-foot` · `segment` | 5.71 · 5.91 · 5.33 · 5.37 · 5.10 · 5.66 · 5.37 | 7.24 · 6.82 · 7.53 · 5.45 · 5.08 · 7.00 · 6.82 |
| `on-primary` / `primary` · `primary-hover` | 16.97 · 14.27 | 13.96 · 16.11 |
| `on-danger` / `danger-fill` · `danger-fill-hover` | 4.87 · 6.25 | 5.51 · 6.89 |
| `danger` / `surface` · `bg` · `hover` · `danger-soft` | 5.87 · 5.67 · 5.34 · 5.14 | 6.22 · 6.61 · 5.59 · 5.55 |
| `online` / `surface` · `bg` · `hover`(非文字) | 3.41 · 3.29 · 3.10 | 8.82 · 9.37 · 7.92 |
| `pending` / `surface` · `bg` · `hover`(非文字) | 3.70 · 3.58 · 3.37 | 4.51 · 4.79 · 4.05 |
| `offline` / `surface` · `danger-soft`(非文字) | 4.87 · 4.26 | 6.22 · 5.55 |
| `warning` / `surface` · `warning-soft` · `track`(非文字) | 3.62 · 3.39 · 3.12 | 8.76 · 7.48 · 7.01 |
| `danger` / `track`(非文字) | 5.06 | 4.98 |
| `cpu` / `surface` · `track`(非文字) | 4.88 · 4.21 | 7.20 · 5.76 |
| `mem` / `surface` · `track`(非文字) | 5.04 · 4.35 | 7.05 · 5.64 |
| `disk` / `surface` · `track`(非文字) | 4.23 · 3.65 | 8.35 · 6.68 |
| `net` / `surface`(非文字) | 5.36 | 6.15 |
| `net` / 描边底色 `surface`(非文字,ping 曲线穿过丢包色块时,见 [§6.3](#63-ping-图)) | 5.36 | 6.15 |
| `cpu-2` / `surface`(非文字) | 3.12 | 4.91 |
| `mem-2` / `surface`(非文字) | 3.07 | 4.94 |
| `disk-2` / `surface`(非文字) | 3.08 | 5.73 |
| `net-2` / `surface`(非文字) | 3.01 | 4.39 |
| `control` / `surface`(非文字) | 3.37 | 3.33 |
| `focus` / `surface` · `bg` · `shell`(非文字) | 4.74 · 4.58 · 4.27 | 7.20 · 7.65 · 7.96 |

### 1.3 尺寸、字体与动效

| 变量 | 值 | 用途 |
|---|---|---|
| `--space-1` `--space-2` `--space-3` `--space-4` `--space-6` `--space-8` | 4 / 8 / 12 / 16 / 24 / 32 px | 间距 |
| `--card-pad` | 16px;窄屏 14px | 卡片内边距 |
| `--radius-sm` / `--radius` / `--radius-md` | 6 / 8 / 10 px | 标签、菜单项 / 输入框、命令块 / 横条、菜单、轻提示 |
| `--radius-lg` / `--radius-xl` / `--radius-full` | 12px / 14px / 999px | 卡片和后台面板 / 对话框 / 按钮、分段控件、导航、占用条 |
| `--text-xs` `--text-ui` `--text-sm` `--text-title` `--text-md` | 12 / 13 / 14 / 15 / 16 px | 标签和小标题 / 数据和表格 / 正文和按钮 / 机器名和顶栏标题 / 区块标题和输入框 |
| `--text-lg` `--text-page` `--text-xl` | 20 / 24 / 28 px;窄屏 xl 为 24 px | 对话框标题 / 后台页面标题 / 详情页机器名 |
| `--font-sans` | `system-ui, "PingFang SC", "Microsoft YaHei", sans-serif` | 正文;只用系统字体,不加载外部资源 |
| `--font-mono` | `ui-monospace, "SFMono-Regular", Menlo, Consolas, monospace` | 命令、key、数值表格 |
| `--content-max` | 1200px | 内容区最大宽度 |
| `--card-min` | 300px | 总览卡片最小宽度 |
| `--chart-h` / `--chart-h-narrow` | 180px / 160px | 图表绘图区高度(宽屏 / 窄屏) |
| `--hit-min` | 44px;宽屏且用鼠标(`pointer: fine`)时 32px | 可点区域最小边长 |
| `--header-h` | 53px | 吸顶页头的高度,时间范围栏吸在它下面 |
| `--bar-opacity` / `--bar-blur` | 86% / `blur(12px)` | 页头、时间范围栏、悬浮导航的毛玻璃 |
| `--transition` | `0.15s ease-out` | 悬停、按下、开关的过渡 |
| `--ease` | `cubic-bezier(0.23, 1, 0.32, 1)` | 卡片悬停、开关滑块 |

总览卡片的百分比为 22px(卡片窄于 340px 时按比例缩小,最小 18px),实时数据主数字为 26px。大标题和大数字的字距收紧。实时变化的数字用等宽数字(`tabular-nums`)。`prefers-reduced-motion: reduce` 时关闭全部动画和过渡。悬停样式只写在 `@media (hover: hover)` 里,触屏点按后不会残留。

**图标**:内联 SVG(`components/Icon.tsx`),颜色取 `currentColor`,一律 `aria-hidden`,含义由旁边的文字或按钮的 `aria-label` 给出。

断点(写在媒体查询里,不能用变量):**窄屏 < 768px,宽屏 ≥ 768px**;实时数据小块在 ≥ 1024px 时再多分两列。

## 2. 路由与流程

### 2.1 路由

| 路由 | 页面 | 渲染方 |
|---|---|---|
| `/` | 总览([§4](#4-页面总览)) | 前端 SPA |
| `/machines/:machine_id?range=<HistoryRange>` | 机器详情([§5](#5-页面机器详情)) | 前端 SPA |
| `/admin` | 机器管理([§8](#8-页面机器管理)) | 前端 SPA(服务端先做登录守卫) |
| `/admin/machines/:machine_id?range=<HistoryRange>` | 后台机器详情([§5.8](#58-后台变体)) | 前端 SPA |
| `/admin/targets` | ping 目标管理([§9](#9-页面ping-目标管理)) | 前端 SPA |
| `/auth/login`、`/auth/callback`、`/admin` 的 403 | 登录失败、无权限、后台未启用([§10](#10-登录相关页面)) | 服务端 HTML |
| 其他 | 404:"页面不存在" + 链接"返回首页" | 前端 SPA |

`range` 缺省或不在 `1h, 6h, 24h, 7d, 30d, 1y` 内时按 `24h` 处理,并用 `replace` 改写地址栏。

### 2.2 流程

```mermaid
flowchart TD
  V[访客打开 /] --> O[总览]
  O -->|点机器卡片| D[详情 /machines/:id]
  D -->|切换时间范围| D
  D -->|返回| O

  A[打开 /admin] -->|未登录:服务端 302| N[Nanako 授权页]
  N -->|成功| M[机器管理 /admin]
  N -->|state 错 / 换 token 失败 / 取消授权| F[登录失败页] -->|重新登录| N
  N -->|sub 不在白名单| X[无权限页]
  M -->|添加机器| C[新建对话框] --> K[安装命令对话框:只显示一次] --> M
  M -->|重新生成 key| RC[确认] --> K
  M -->|删除| DC[确认] --> M
  M -->|顶栏"目标"| T[ping 目标管理] -->|新建 / 编辑| TF[目标表单] --> T
  T -->|删除| TC[确认] --> T
  M & T -->|会话失效:401 或 WS 4401| L[/auth/login?return_to=当前路径/]
```

恢复:任何管理请求返回 `401 UNAUTHORIZED`、或管理端 WS 以 `4401` 关闭,前端整页跳转 `/auth/login?return_to=<当前路径>`(`return_to` 只用 `/admin` 开头的站内路径);登录后服务端回到原页面。

## 3. 通用组件与模式

均为新增(仓库还没有前端代码)。

### 3.1 在线状态徽标 `StatusBadge`

| 条件 | 文案 | 图标 |
|---|---|---|
| `online = true` | 在线 | 实心圆点,`--color-online` |
| `online = false` 且 `last_seen_at` 非空 | 离线 | 圆圈加叉,`--color-offline`;徽标带 `--color-danger-soft` 底色和浅红细边框,文字用 `--color-danger` |
| `online = false` 且 `last_seen_at = null` | 等待连接 | 虚线圆圈,`--color-pending` |

图标 + 文字,三种图标轮廓不同,不只靠颜色区分。状态色只用于图标,在线和等待连接的文字用 `--color-text`([§1](#1-设计变量) 文字颜色规则);总览卡片里在线是常态,文字用 `--color-text-muted`。离线时在徽标旁显示"最后在线 {相对时间}"(AC-25),总览卡片的位置见 [§4](#4-页面总览)。

### 3.2 占用条 `UsageBar`

显示 `used / total` 的百分比。条高 4px。< 80% 用所属指标的颜色 `--chart-1`,80%–< 90% 用 `--color-warning`,≥ 90% 用 `--color-danger`。总览卡片和实时数据里的百分比在 ≥ 80% 时前面加警示图标,≥ 90% 时数字也用 `--color-danger`。`UsageBar` 与百分比数字 `UsageValue` 共用同一处阈值定义。`total = 0` 时显示 `—`,不画条(总览卡片留一条空底槽,保持三栏对齐)。带 `role="meter"`、`aria-valuenow`、`aria-label`(如"内存使用率")。

### 3.3 二次确认对话框 `ConfirmDialog`

- `role="alertdialog"`,`aria-labelledby` 指向标题,`aria-describedby` 指向正文;焦点锁在对话框内,**初始焦点在"取消"**。
- 按钮:左"取消",右危险按钮(`--color-danger-fill` 底色),文字见各调用处。
- Esc 或点遮罩 = 取消;请求进行中两者无效,两个按钮都禁用,危险按钮文字改为"…中"(如"删除中…")。
- 请求失败:对话框不关闭,在按钮上方显示错误(按 [§3.6](#36-错误处理))。成功:关闭对话框,焦点回到触发按钮所在行;若该行已删除,回到列表标题。

### 3.4 复制块 `CopyBlock`

- 内容放在只读 `<pre>`,`--font-mono`、`--text-sm`,**自动换行(`white-space: pre-wrap; word-break: break-all`)**,任何宽度下都不出现横向滚动。
- 右上角"复制"按钮,调用 `navigator.clipboard.writeText`:
  - 成功:按钮文字变为"已复制",2 秒后恢复;`aria-live="polite"` 区播报"已复制到剪贴板"。
  - 失败或接口不可用:自动选中 `<pre>` 全部文字,在块下方提示"无法自动复制,请手动复制已选中的内容"。
- 点击 `<pre>` 本身也会选中全部文字,方便手机长按复制。

### 3.5 轻提示 `Toast`

底部居中,窄屏左右留 `--space-4`;`aria-live="polite"`;4 秒后消失。同一时间最多 3 条。

### 3.6 错误处理

按 `error.code` 判断,不只看 HTTP 状态码(原因见 [§13](#13-契约差异与默认处理) 第 4 条)。`error.message` 可以直接显示(OpenAPI `ErrorResponse`)。

| 情况 | 处理 |
|---|---|
| `UNAUTHORIZED` | 整页跳转 `/auth/login?return_to=<当前路径>` |
| `FORBIDDEN` | 后台整体换成"无权限"状态([§7.3](#73-状态)) |
| `ORIGIN_MISMATCH` | 提示"请求来源与面板地址不一致,请通过面板配置的地址(PUBLIC_URL)访问后台" |
| `VALIDATION_ERROR` 且 `details.field` 对应表单字段 | 显示在该字段下方 |
| `VALIDATION_ERROR` 其他 | 显示 `error.message` |
| `MACHINE_NOT_FOUND` / `TARGET_NOT_FOUND` | 见各页面 |
| 其他错误码 | 显示 `error.message` |
| 网络失败 / 响应不是 JSON | "网络连接失败,请检查网络后重试" |

### 3.7 实时连接 `useLiveMachines`

- 公开页连 `/api/v1/public/ws`,后台连 `/api/v1/admin/ws`,整个应用每种只保持一条连接。
- `snapshot`:用 `data.machines` 整体替换本地机器表。`realtime`:按 `machine_id` 更新 `online`、`last_seen_at`、`latest_metrics`。`machine_upserted`:按 `data.machine.id` 新增或整体替换,并按 `sort_order` 重新排序。`machine_removed`:按 `machine_id` 移除。
- 非 `4401` 的断开按 `1s → 2s → 5s` 退避重连,之后保持每 5 秒一次;重连后的 `snapshot` 对齐状态。
- 断开超过 3 秒时,页面顶部显示横条"实时连接已断开,正在重连…"(`role="status"`);重连成功后横条消失,不弹提示。
- 后台:收到 Close `4401` 不重连,按 `UNAUTHORIZED` 处理("退出中"除外,见下一条)。握手失败时浏览器拿不到 HTTP 状态码,所以连接在打开前失败时先调一次 `GET /api/v1/admin/session`:返回 401 / 403 按 [§3.6](#36-错误处理) 处理,否则按普通断开退避重连。
- 后台**连续 3 次**握手失败(连接都没打开过)且每次 `GET /api/v1/admin/session` 都返回 200 时,判定为来源不一致:停止自动重连,把断开横条换成"实时连接失败:请求来源与面板地址不一致,请通过面板配置的地址(PUBLIC_URL)访问后台" + 按钮"重试"(点后计数清零重新连接)。任何一次连接成功打开后计数清零。
- 后台**退出中**([§7.2](#72-交互)):前端已主动关闭管理端 WS,不再重连;之后收到的 Close `4401` 一律忽略。

## 4. 页面:总览

**路由** `/` · **接口** `GET /api/v1/public/machines`、`/api/v1/public/ws` · **AC** AC-20、AC-23、AC-25、AC-39、AC-42、AC-43

**目的**:访客一眼看到所有公开机器的状态,点进某台看详情。

**布局**(自上而下,内容区最大宽度 `--content-max`,左右内边距 `--space-4`)

1. 顶栏:左"NanakoMonitor";右侧小字"共 {N} 台 · 在线 {M} 台"。
2. 实时连接横条(仅断开时)。
3. 卡片网格:`repeat(auto-fill, minmax(var(--card-min), 1fr))`,间距 `--space-3`。375px 时一列,1280px 时 3 列。顺序与接口返回一致(AC-20)。
4. 页脚:右侧链接"管理后台"→ `/admin`。

**机器卡片**(整卡是指向 `/machines/{id}` 的链接)

| 区块 | 内容 | 字段 |
|---|---|---|
| 标题 | 左侧名称(单行省略),右侧状态徽标;下一行 `{os_name} · {arch}`,单行省略,没有机器信息时不显示这一行 | `name`、`online`、`system_info.os_name`、`system_info.arch` |
| 三栏占用 | CPU、内存、磁盘并排。每栏自上而下:指标色小方块 + 标签、大号百分比、占用条、说明(`{cpu_cores} 核` 或 `{used} / {total}`,窄时换行,不省略) | `cpu_pct`、`cpu_cores`、`mem_*_bytes`、`disk_*_bytes` |
| 底部信息条 | 浅灰底,三栏与上面对齐:"↓ 下行"、"↑ 上行"、"运行" | `net_rx_bps`、`net_tx_bps`、`uptime_seconds` |

`latest_metrics = null` 时,三栏和信息条整块换成一个虚线框,框里是状态图标加一句说明,不铺一排 `—`。卡片边框和文字不因离线变色。

**状态**

| 状态 | 表现 |
|---|---|
| 加载中 | 3 张骨架卡片,`aria-busy="true"` |
| 空(`machines: []`) | 居中文字 **"暂无机器"**(AC-43),无按钮 |
| 正常 | 卡片网格;`realtime` 到达即更新数值,不刷新页面(AC-23) |
| 离线 | 徽标"离线";说明框为淡红底、红色虚线,"已离线 · 最后在线 {相对时间}"(AC-25)。仍带着 `latest_metrics` 时照常显示三栏,并在系统那一行下面加一行"最后在线 {相对时间}" |
| 等待连接 | 徽标"等待连接";说明框"等待 agent 首次连接" |
| 在线但还没有数据 | 说明框"已连接,等待第一份数据" |
| 错误 | "加载失败:{error.message}" + 按钮"重试" |
| 内容过长 | 名称、系统都是单行省略,`title` 属性给完整文字 |

**可访问性**:卡片链接的可读名称为"{name},{在线 / 离线 / 等待连接}";Tab 顺序按卡片顺序。

## 5. 页面:机器详情

**路由** `/machines/:machine_id` · **接口** `GET /api/v1/public/machines/{machine_id}`、`GET /api/v1/public/machines/{machine_id}/metrics?range=`、`GET /api/v1/public/machines/{machine_id}/ping?range=`、`/api/v1/public/ws` · **AC** AC-23、AC-25、AC-27、AC-37、AC-39、AC-42

**目的**:看一台机器的机器信息、实时数据、历史趋势和到各 ping 目标的延迟丢包。

### 5.1 布局

1. 返回链接"← 总览"。
2. 标题区:名称(`--text-xl`,可换行)+ 状态徽标;离线时下方显示横条"这台机器已离线,最后在线 {绝对时间}({相对时间})"(AC-25)。
3. **机器信息**([§5.2](#52-机器信息))。
4. **实时数据**([§5.3](#53-实时数据))。
5. **历史**:时间范围切换([§6.1](#61-时间范围切换))+ 指标图网格([§6.2](#62-指标图))。
6. **Ping 延迟与丢包**:丢包图例 + 每个目标一张图([§6.3](#63-ping-图))。时间范围与第 5 区共用同一个切换器,切换器在滚动时吸顶。

### 5.2 机器信息

两列"标签:值"列表(窄屏一列):系统 `os_name`、内核 `kernel_version`、架构 `arch`、CPU `cpu_model`(`cpu_cores` 核)、虚拟化 `virt_type`。`system_info = null` 时整块显示"这台机器还没有上报机器信息"。

### 5.3 实时数据

数据来自详情接口的 `machine.latest_metrics`,之后由 WS `realtime` 更新(AC-23)。≥ 1024px 4 列、768–1023px 2 列、窄屏 1 列的小块网格。成对的数值一行一个,标签在左、数字在右:

| 小块 | 内容 |
|---|---|
| CPU | 占用条 `cpu_pct`;下方"负载 `load_1` / `load_5` / `load_15`" |
| 内存 | 占用条 `mem_used_bytes / mem_total_bytes`;下方"Swap {swap_used_bytes} / {swap_total_bytes}"(`swap_total_bytes = 0` 时显示"Swap 未启用") |
| 磁盘总量 | 占用条 `disk_used_bytes / disk_total_bytes` |
| 磁盘读写 | "读" `disk_read_bps`;"写" `disk_write_bps` |
| 网络速率 | "↓ 下行" `net_rx_bps`;"↑ 上行" `net_tx_bps` |
| 累计流量 | "↓ 下行" `net_rx_total_bytes`;"↑ 上行" `net_tx_total_bytes`;下方"开机以来" |
| 连接与进程 | "TCP" `tcp_conns`;"UDP" `udp_conns`;"进程" `process_count` |
| 运行时长 | `uptime_seconds` |

下方**挂载点**列表(`disks`,按接口顺序):每行 `mountpoint`(单行省略,`title` 给全文)、`fs_type`、占用条、`{used_bytes} / {total_bytes}`。`disks_truncated = true` 时在列表下方提示"挂载点超过 64 个,只列出其中 64 个(含 /);上方磁盘总量按全部挂载点统计。"

`latest_metrics = null`(离线或从未上线)时整块显示"暂无实时数据"。

### 5.4 状态

| 状态 | 表现 |
|---|---|
| 加载中 | 标题、信息、实时数据骨架;图表区各自显示加载占位 |
| `404 MACHINE_NOT_FOUND` | 整页:"机器不存在或未公开" + 链接"返回总览" |
| 浏览中收到该机器的 `machine_removed`,或重连后的 `snapshot` 里没有它 | 整页换成同上的"机器不存在或未公开"(AC-41 由契约保证) |
| 离线 | 见 [§5.1](#51-布局) 第 2 项;实时数据按 [§5.3](#53-实时数据) 空值处理;历史图照常显示 |
| 等待连接 | 徽标"等待连接";机器信息、实时数据显示空态;图表显示"该时间范围内暂无数据" |
| 详情接口其他错误 | "加载失败:{error.message}" + "重试" |
| 内容过长 | 名称换行;`os_name`、`cpu_model` 换行显示,不截断 |

### 5.5 交互

- 切换时间范围 → 更新地址栏 `?range=`(`replace`,不新增历史记录)→ 同时重新请求 metrics 和 ping,取消上一次未完成的请求 → 图表保留旧数据并加半透明遮罩和加载指示,新数据到后替换。
- `range = 1h` 时页面可见期间每 60 秒静默重新请求一次 metrics 和 ping;其余范围不自动刷新。
- 浏览器宽度变化时,图表用 `ResizeObserver` 跟随容器宽度重绘。

### 5.6 文案

区块标题:"机器信息""实时数据""历史""Ping 延迟与丢包""挂载点"。其余见上文各表。

### 5.7 可访问性

区块用 `<section>` + `<h2>`;每张图表的容器带 `role="img"` 和 `aria-label`(见 [§6.4](#64-图表通用状态与可访问性));离线横条 `role="status"`。

### 5.8 后台变体

路由 `/admin/machines/:machine_id`,套在后台框架([§7](#7-后台框架))里,布局与上面相同,差异只有:

- 接口换成 `GET /api/v1/admin/machines/{machine_id}`、`.../metrics`、`.../ping`、`/api/v1/admin/ws`;可以看不公开的机器(AC-41)。
- 标题区多一行:"IPv4 `ipv4` · IPv6 `ipv6` · agent `agent_version` · {公开 / 不公开}"。
- 每张 ping 图标题下显示目标地址(来自 `ping_targets[].address`,TCP 加端口)。
- 返回链接为"← 机器管理"。

## 6. 图表规格

### 6.1 时间范围切换

胶囊形分段按钮(浅灰底槽,选中项是白色胶囊加轻阴影),吸在页头下面,`role="radiogroup"`,`aria-label="时间范围"`,方向键切换。

| 文案 | `range` | 返回精度(`step_seconds`) |
|---|---|---|
| 1 小时 | `1h` | 指标 30 / ping 60 |
| 6 小时 | `6h` | 指标 30 / ping 60 |
| 24 小时(默认) | `24h` | 指标 30 / ping 60 |
| 7 天 | `7d` | 300 |
| 30 天 | `30d` | 300 |
| 1 年 | `1y` | 3600 |

精度由服务端按 `range` 决定(AC-27),前端只显示:切换器右侧小字"精度 {step_seconds 转文字}"(30 秒 / 1 分钟 / 5 分钟 / 1 小时)。

### 6.2 指标图

数据来自 `MetricsHistoryResponse.series`。X 轴范围固定为 `from_ts`–`to_ts`(Unix 秒,按浏览器时区显示)。宽屏两列网格,窄屏一列。

| 图(`data-metric`) | 序列(第一条取 `--chart-1`,其余取 `--chart-2`) | Y 轴 |
|---|---|---|
| CPU 使用率(`cpu`) | `cpu_pct`;`step_seconds > 30` 时加虚线"峰值" `cpu_max_pct` | 0–100% |
| 负载(`cpu`) | `load_1`、`load_5`、`load_15`(点线) | 自动 |
| 内存(`mem`) | 内存 `mem_used_bytes / mem_total_bytes`、Swap `swap_used_bytes / swap_total_bytes`(总量为 0 的点画空) | 0–100% |
| 磁盘使用(`disk`) | `disk_used_bytes / disk_total_bytes` | 0–100% |
| 磁盘读写(`disk`) | 读 `disk_read_bps`、写 `disk_write_bps` | 字节速率 |
| 网络(`net`) | 下行 `net_rx_bps`、上行 `net_tx_bps`;`step_seconds > 30` 时加虚线峰值 `net_rx_max_bps`、`net_tx_max_bps`,颜色与各自的实线相同 | 字节速率 |
| 连接数(`net`) | TCP `tcp_conns`、UDP `udp_conns` | 自动 |
| 进程数(`cpu`) | `process_count` | 自动 |

- **同图多条线**:同一色相只分深浅两档(再浅就达不到 3:1),更多的线用线型区分:虚线是峰值,点线是第三条线。图例的短线与曲线线型一致。
- **缺口**:相邻 `timestamps` 之差大于 `1.5 × step_seconds` 时,在中间插入 `null`,曲线断开,不连线跨过缺口。
- **填充**:只有一条实线序列的图,在曲线下方用 `--chart-fill` 填充;多条序列和 ping 图不填充。
- **X 轴刻度**:`1h`/`6h`/`24h` 用 `HH:mm`;`7d`/`30d` 用 `MM-DD`;`1y` 用 `YYYY-MM`。
- **图例**:图下方显示光标所在时间(绝对时间)和各序列的值(按 [§0](#0-通用约定) 格式化;百分比图同时给出字节量,如"内存 50.0%(2.0 / 4.0 GiB)")。各值等宽排列,标签在上、数字在下,移动光标时不换行、不跳动。窄屏用触摸拖动移动光标。

### 6.3 Ping 图

数据来自 `PingHistoryResponse.targets`,**每个元素一张图**,按 `sort_order` 排序。窄屏一列,宽屏两列。

- **标题**:`name` + 类型标签(`icmp` 显示"ICMP",`tcp` 显示"TCP")。标题右侧给出整个范围的汇总:"平均延迟 {avg} ms · 丢包 {Σloss_count / Σsent_count}%"。平均延迟取 `avg_rtt_ms` 非空点的平均值;全部为空时显示"平均延迟 —"。
- **曲线**:`avg_rtt_ms`,`data-metric="net"`,颜色 `--chart-1`,Y 轴单位 ms,从 0 起。`null` 点断开曲线。曲线下面先用同样的数据画一条 `--color-surface` 描边,每侧比曲线宽 2px:曲线穿过丢包色块时两侧仍是卡片底色,对比度不受色块深浅影响。描边不进图例。
- **丢包着色**:对每个 `loss_rate > 0` 的点,在 `[timestamps[i], timestamps[i] + step_seconds)` 时段画满高的背景色块(画在曲线下层):

| 丢包率 `loss_rate` | 颜色 |
|---|---|
| = 0 | 不着色 |
| 0 < x < 5 | `--loss-1` |
| 5 ≤ x < 20 | `--loss-2` |
| 20 ≤ x < 50 | `--loss-3` |
| 50 ≤ x < 100 | `--loss-4` |
| = 100(此时 `*_rtt_ms` 为 `null`,AC-36) | `--loss-5` 加 `--loss-hatch` 斜纹,无曲线 |

- **没有数据与 100% 丢包要区分**:`timestamps` 中缺失的时段(规则同 [§6.2](#62-指标图) 缺口)不着色、不画线;100% 丢包画 `--loss-5` 色块。
- **丢包图例**:在"Ping 延迟与丢包"标题下方,一行 5 个色块 + 文字"<5%""5–20%""20–50%""50–<100%""100%",前缀"丢包:"。
- **光标图例**:时间、平均 / 最小 / 最大延迟(`avg_rtt_ms` / `min_rtt_ms` / `max_rtt_ms`)、抖动 `jitter_ms`、丢包"{loss_count}/{sent_count}({loss_rate}%)"。
- **性能**(AC-29 相关):目标最多约 30 个,图表进入视口附近时才创建 uPlot 实例(`IntersectionObserver`),离开后不销毁。

### 6.4 图表通用状态与可访问性

| 状态 | 表现 |
|---|---|
| 加载中(首次) | 与图同高的骨架 |
| 加载中(切换范围) | 旧图上加遮罩 + 加载指示 |
| 空(`timestamps` 为空) | 图框内居中"该时间范围内暂无数据" |
| ping 没有目标(`targets: []`) | 区块内显示"没有对这台机器生效的 ping 目标" |
| 错误 | 区块内显示"图表加载失败:{error.message}" + "重试"(只重试该区块的请求) |

每张图的容器 `role="img"`,`aria-label` 为文字摘要,如"CPU 使用率,最近 24 小时,平均 35.2%,最高 92.0%";ping 图为"北京电信 延迟,最近 24 小时,平均 31.6 ms,丢包 0.4%"。

## 7. 后台框架

**接口** `GET /api/v1/admin/session`、`POST /api/v1/admin/session/logout`、`/api/v1/admin/ws` · **AC** AC-2、AC-42

### 7.1 布局

- **外壳 + 面板**:宽屏时整页是浅灰外壳(`--color-shell`),内容放在一块带边框的圆角面板(`--color-bg`)里;窄屏没有面板,内容直接放在外壳上。
- **宽屏顶栏**(一行,吸顶):左"NanakoMonitor 管理后台";中为胶囊形导航"机器"(`/admin`)、"目标"(`/admin/targets`)、"公开页面 ↗"(`/`,新标签页);右头像 + `name` + 按钮"退出"。
- **窄屏顶栏**(一行,吸顶):左标题、右头像按钮(点开菜单:`name`、"退出")。
- **窄屏导航**:底部悬浮的胶囊栏,三项等分,避开 `safe-area-inset-bottom`。页面末尾、轻提示和键盘焦点都要让开它;打开的菜单盖在它上面。
- 头像来自 `picture`(`<img referrerpolicy="no-referrer">`,圆形,尺寸 `--space-8`)。`picture` 为空字符串或加载失败时,显示 `name` 首字的圆形色块(AC-2)。
- 页脚小字:"面板版本 {panel_version}"。

### 7.2 交互

- 进入任何后台路由先请求 `GET /api/v1/admin/session`,成功后再渲染页面。
- 点"退出",按以下顺序执行:
  1. 前端标记为**退出中**:"退出"按钮禁用,文字变为"退出中…"。
  2. 主动关闭管理端 WS(Close `1000`),停止重连。
  3. 发 `POST /api/v1/admin/session/logout`。
  4. 退出中期间,管理端 WS 的 Close `4401` 和任何管理请求返回的 401 都**忽略**,不跳转登录([§3.6](#36-错误处理) 的 `UNAUTHORIZED` 处理暂停)。
  5. 只按 logout 的结果决定去向:204 或 401 → 整页跳转 `/`;其他错误 → 取消退出中标记,恢复"退出"按钮,重新连接管理端 WS,轻提示"退出失败:{error.message}"。

### 7.3 状态

| 状态 | 表现 |
|---|---|
| 加载会话中 | 顶栏骨架 + 内容区加载指示 |
| `401 UNAUTHORIZED` | 跳转登录([§3.6](#36-错误处理)) |
| `403 FORBIDDEN` | 内容区整块:标题"无权限",正文"当前账号已不在管理员白名单中。",链接"返回公开首页";顶栏只保留标题 |
| 其他错误 | "加载失败:{error.message}" + "重试" |

## 8. 页面:机器管理

**路由** `/admin` · **接口** `GET /api/v1/admin/machines`、`POST /api/v1/admin/machines`、`PATCH /api/v1/admin/machines/{machine_id}`、`PUT /api/v1/admin/machine-order`、`POST /api/v1/admin/machines/{machine_id}/regenerate-key`、`DELETE /api/v1/admin/machines/{machine_id}`、`/api/v1/admin/ws` · **AC** AC-10、AC-12、AC-14、AC-20、AC-21、AC-25、AC-42、AC-43

**目的**:添加机器并拿到安装命令;改名、设置公开、调整顺序、重新生成 key、删除。

### 8.1 布局

1. 标题行:"机器({N})" + 右侧主按钮"添加机器"。
2. 机器列表([§8.2](#82-机器列表))。
3. 折叠区"卸载命令"(默认收起):说明"在被监控的机器上用 root 执行。卸载后这台机器在面板上显示为离线,不会自动删除。" + 复制块 `uninstall_command`。

### 8.2 机器列表

**宽屏为表格**,列:

| 列 | 内容 | 字段 |
|---|---|---|
| 顺序 | "上移""下移"两个图标按钮 | `sort_order` |
| 名称 | 名称(单行省略,`title` 给全文),点击进入后台详情 | `name` |
| 状态 | 状态徽标 | `online` |
| 最后在线 | 在线时"在线";否则相对时间(悬停绝对时间);`last_seen_at = null` 时"—" | `last_seen_at` |
| agent 版本 | 等宽字体 | `agent_version` |
| IP | 两行:IPv4、IPv6(各自单行省略,`title` 全文) | `ipv4`、`ipv6` |
| 公开 | 开关 | `is_public` |
| 操作 | "改名" + "更多"菜单 | |

**窄屏为卡片列表**,每张卡片:第一行名称 + 状态徽标;之后"标签:值"列出最后在线、agent 版本、IPv4、IPv6;底部一行:公开开关(带文字"公开")、上移、下移、"改名"、"更多"。

"更多"菜单项:"查看详情"、"复制升级命令"(复制 `upgrade_command`,反馈同 [§3.4](#34-复制块-copyblock))、"重新生成 key"、"删除"(危险色)。

列表由接口初始化,之后由管理端 WS 更新([§3.7](#37-实时连接-uselivemachines)):上下线、最后在线时间实时变化(AC-25),在别的标签页做的改动也会同步过来。

### 8.3 状态

| 状态 | 表现 |
|---|---|
| 加载中 | 3 行骨架 |
| 空(`machines: []`,AC-43) | 居中引导:标题"还没有机器",正文"添加一台机器,复制安装命令到服务器上用 root 执行,几分钟内就能在这里看到它。",主按钮"添加机器"(打开新建对话框) |
| 错误 | "加载失败:{error.message}" + "重试" |
| 内容过长 | 名称、IPv6 单行省略 + `title`;窄屏卡片中换行显示 |
| 无权限 / 未登录 | 由后台框架处理([§7.3](#73-状态)) |

### 8.4 添加机器

对话框"添加机器"(窄屏为全屏面板):

| 字段 | 控件 | 校验(与 OpenAPI `CreateMachineRequest` 一致) |
|---|---|---|
| 名称 `name` | 文本框,右下角计数"{n}/50";自动聚焦 | 去掉首尾空白后按 Unicode 字符计 1–50 个 |
| 公开显示 `is_public` | 复选框,默认勾选;说明"在公开页面显示这台机器" | — |

- 错误文案:为空 → "请填写机器名称";超长 → "名称不能超过 50 个字符"。在失焦或提交时显示;不合法时不发请求(AC-10)。
- 按钮"取消""创建";提交中"创建"变为"创建中…"并禁用。
- 成功(201)→ 关闭本对话框,立刻打开**安装命令对话框**([§8.5](#85-安装命令对话框key-只显示一次)),列表追加该机器。
- `VALIDATION_ERROR` 且 `details.field = "name"` → 显示在名称下方;其他错误显示在按钮上方。

### 8.5 安装命令对话框(key 只显示一次)

新建机器(`201`)和重新生成 key(`200`)后都打开,数据来自 `MachineKeyIssuedResponse`。

- 标题:新建时"安装「{machine.name}」";重新生成时"「{machine.name}」的新安装命令"。
- 警示条(`--color-warning` 边框、`--color-warning-soft` 底色、警示图标):"**安装命令包含这台机器的 key,只显示这一次。** 关闭后无法再次查看,只能重新生成。"
- "安装命令":复制块 `install_command`;下方说明"在服务器上用 root 执行。支持 Debian、Ubuntu 等使用 systemd 的 Linux(amd64 / arm64)。"
- "仅 key"(默认收起的折叠区):复制块 `agent_key`。
- 连接状态行(`aria-live="polite"`,文字用 `--color-text`):初始**一律**为"等待 agent 连接…"(带转圈),不看响应中的 `machine.online`,也不读本地机器表。只有在收到响应**之后**,管理端 WS 推来 `data.machine.id` 等于该机器、且 `online = true` 的 `machine_upserted`,才变为"已连接,机器在线"(前面加 `--color-online` 的在线图标)。`realtime` 事件不改变这一行。这条规则依赖的服务端行为见 [§13](#13-契约差异与默认处理) 第 7 条。
- 按钮:只有一个"完成"。
- 关闭(点"完成"、Esc 或遮罩):**如果两个复制按钮都没成功复制过**,先弹确认"关闭后无法再次查看安装命令和 key。确定关闭?",按钮"返回复制""仍然关闭"。
- 关闭后从内存中丢弃 `agent_key` 和 `install_command`:不写入 URL、`localStorage`、日志或错误上报。

### 8.6 改名

点"改名" → 小对话框,文本框预填当前名称并全选,校验与 [§8.4](#84-添加机器) 相同 → "保存"发 `PATCH { name }` → 成功后关闭并更新该行。名称没有变化时"保存"禁用。

### 8.7 公开开关

`role="switch"`,`aria-label="公开显示 {name}"`。点击 → 开关进入加载态(禁用)→ `PATCH { is_public }` → 成功后按响应更新;失败恢复原值并轻提示"修改失败:{error.message}"。不需要确认。

### 8.8 调整顺序

- 第一行"上移"、最后一行"下移"禁用。
- 点击 → 在本地交换位置 → `PUT /api/v1/admin/machine-order`,`machine_ids` 为**交换后的全部机器 ID**(按显示顺序)→ 请求期间所有上移 / 下移按钮禁用 → 成功后用响应的 `machines` 替换列表;失败恢复原顺序并轻提示"调整顺序失败:{error.message}"。
- 移动后焦点留在被移动那一行的同一个按钮上;`aria-live` 播报"{name} 已移到第 {n} 位"。

### 8.9 重新生成 key

确认对话框([§3.3](#33-二次确认对话框-confirmdialog)):

- 标题:"重新生成「{name}」的 key?"
- 正文:"旧 key 会立即失效,正在运行的 agent 会断开。需要在这台机器上用新的安装命令重新执行一次。历史数据会保留。"
- 危险按钮:"重新生成"(进行中"重新生成中…")。
- 成功 → 关闭确认,打开安装命令对话框([§8.5](#85-安装命令对话框key-只显示一次))。`MACHINE_NOT_FOUND` → 关闭确认,移除该行,轻提示"这台机器已不存在"。

### 8.10 删除机器

确认对话框:

- 标题:"删除机器「{name}」?"
- 正文:"这台机器的全部历史数据会一起删除,它的 agent 将无法再连接。此操作无法撤销。"
- 危险按钮:"删除"(进行中"删除中…")。
- 成功(204)→ 移除该行,轻提示"已删除「{name}」"。`MACHINE_NOT_FOUND` → 同样移除该行,轻提示"这台机器已不存在"。删除最后一台后显示空态引导。

## 9. 页面:ping 目标管理

**路由** `/admin/targets` · **接口** `GET /api/v1/admin/ping-targets`、`POST /api/v1/admin/ping-targets`、`PATCH /api/v1/admin/ping-targets/{target_id}`、`DELETE /api/v1/admin/ping-targets/{target_id}`、`GET /api/v1/admin/machines`(取"指定机器"的候选列表) · **AC** AC-30、AC-31、AC-32、AC-38、AC-42、AC-43

**目的**:新建、编辑、停用、删除 ping 目标,并选择应用范围。

### 9.1 布局

1. 标题行:"Ping 目标({N})" + 主按钮"新建目标"。
2. 说明小字:"保存后,应用范围内的在线机器会在 2 分钟内按新设置开始或停止测试。"
3. 目标列表,顺序与接口一致(`sort_order`)。预置目标与自建目标外观、操作完全相同(AC-30),不加任何标记。第一期不提供调整目标顺序的界面。

**宽屏表格列**:名称、类型("ICMP"/"TCP")、地址(TCP 时为 `address:port`,IPv6 为 `[address]:port`;单行省略 + `title`)、应用范围("全部机器" 或 "指定 {machine_ids.length} 台")、启用(开关 `enabled`)、操作("编辑""删除")。
**窄屏卡片**:名称 + 类型标签;地址;应用范围;底部一行启用开关、"编辑"、"删除"。

### 9.2 状态

| 状态 | 表现 |
|---|---|
| 加载中 | 3 行骨架 |
| 空(`targets: []`) | 标题"还没有 ping 目标",正文"新建一个目标,应用范围内的机器会每秒探测一次并每分钟汇总延迟和丢包。",主按钮"新建目标" |
| 停用 | 该行文字用 `--color-text-muted`,开关为关 |
| 错误 | "加载失败:{error.message}" + "重试" |
| 内容过长 | 名称、地址单行省略 + `title` |

### 9.3 目标表单(新建 / 编辑)

对话框"新建目标" / "编辑目标"(窄屏全屏面板)。编辑时预填该目标的全部字段;只提交有变化的字段(`UpdatePingTargetRequest`)。

| 字段 | 控件 | 前端校验(与 OpenAPI `createPingTarget` 描述一致) | 错误文案 |
|---|---|---|---|
| 名称 `name` | 文本框,计数"{n}/50" | 去掉首尾空白后 1–50 个字符 | "请填写目标名称" / "名称不能超过 50 个字符" |
| 类型 `type` | 单选"ICMP"(`icmp`)、"TCP"(`tcp`),新建默认 ICMP | 必选 | — |
| 地址 `address` | 文本框,占位"IPv4、IPv6 或域名" | 去掉首尾空白后:合法 IPv4,或不带方括号和端口的 IPv6,或 RFC 1123 域名(总长 ≤ 253,各段 1–63 个字母数字或连字符、不以连字符开头或结尾);不含协议头、`/`、空白 | "地址格式不合法,需为有效 IPv4、IPv6 或域名" |
| 端口 `port` | 数字框,**只在类型为 TCP 时显示** | TCP 时必填,1–65535 的整数 | "TCP 目标端口必须在 1 到 65535 之间" |
| 应用范围 `scope` | 单选"全部机器(包括以后新增的机器)"(`all`)、"指定机器"(`selected`),新建默认全部 | 必选 | — |
| 机器 `machine_ids` | 仅 `selected` 时显示:机器复选列表(名称 + 状态徽标,含不公开的机器),上方"全选""清空";超过 8 台时列表区域内部滚动 | 至少选 1 台(见 [§13](#13-契约差异与默认处理) 第 3 条) | "请至少选择一台机器" |
| 启用 `enabled` | 复选框"启用",新建默认勾选 | — | — |

- 类型从 TCP 切到 ICMP:端口输入框隐藏,提交时 `port: null`。范围从"指定机器"切到"全部机器":提交 `machine_ids: []`。
- 提交:"保存"→ 进行中"保存中…" → 新建成功(201)在列表中按 `sort_order` 插入;编辑成功(200)替换该行;关闭对话框并轻提示"已保存"。
- `VALIDATION_ERROR` 且 `details.field` 为 `name` / `address` / `port` / `machine_ids` → 显示在对应字段下;`TARGET_NOT_FOUND` → 关闭对话框,移除该行,轻提示"这个目标已不存在"。
- 机器候选列表加载失败:在该区域显示"机器列表加载失败" + "重试",其他字段仍可编辑。

### 9.4 启用开关

`role="switch"`,`aria-label="启用 {name}"`。点击 → 加载态 → `PATCH { enabled }` → 成功按响应更新;失败恢复并轻提示"修改失败:{error.message}"。停用不需要确认(可随时再启用,历史保留)。

### 9.5 删除目标

确认对话框:

- 标题:"删除目标「{name}」?"
- 正文:"所有机器到这个目标的历史延迟和丢包数据会一起删除。此操作无法撤销。如果只是暂时不测,可以改为停用。"
- 危险按钮:"删除"(进行中"删除中…")。
- 成功(204)→ 移除该行,轻提示"已删除「{name}」";`TARGET_NOT_FOUND` → 同样移除,轻提示"这个目标已不存在"。

## 10. 登录相关页面

**接口** `GET /admin`、`GET /auth/login`、`GET /auth/callback` · **AC** AC-2(登录成功进入后台)· 相关但不在本规格 AC 范围:AC-1、AC-3、AC-4、AC-8

登录跳转由服务端完成,前端没有登录页。以下三种结果页由服务端以 HTML 返回(实现在登录子 issue),文案以 OpenAPI 示例为准:

| 页面 | 触发 | 标题 | 正文 | 链接 |
|---|---|---|---|---|
| 登录失败 | `/auth/callback` 返回 400 | 登录失败 | 登录状态校验失败或授权码已失效,请重试。 | "重新登录" → `/auth/login` |
| 无权限 | `/auth/callback` 返回 403 | 无权限 | 当前 Nanako 账号不在管理员白名单中。 | "返回公开首页" → `/` |
| 后台未启用 | `/admin` 或 `/auth/login` 返回 403 | 见 OpenAPI 示例 | 见 OpenAPI 示例 | 返回首页 → `/` |

布局:不加载前端包;页面居中一张卡片(`--color-surface`、`--radius`、内边距 `--space-6`,最大宽度 `--card-min` 的 1.5 倍),标题 `--text-lg`,正文 `--text-md`,链接为主按钮样式;`<html lang="zh-CN">`,`<meta name="viewport" content="width=device-width, initial-scale=1">`,375px 下不出现横向滚动。不显示 `sub`、错误详情或上游错误码。

## 11. 窄屏(375px)要求

375px 下公开页面和后台都**不出现横向滚动条**,并能完成所有操作。逐条:

1. 全局 `box-sizing: border-box`;内容区左右内边距 `--space-4`,可用宽度 343px。
2. 总览卡片一列([§4](#4-页面总览))。
3. 详情页机器信息、实时数据、图表都是一列;图表宽度跟随容器,高度 `--chart-h-narrow`。
4. 时间范围切换器 6 个按钮在一行内放下(每个约 52px,文字用 `--text-ui`);放不下时允许折成两行,不允许横向滚动。
5. 后台表格在窄屏换成卡片([§8.2](#82-机器列表)、[§9.1](#91-布局))。
6. 安装命令、卸载命令、key、IPv6、长名称全部换行或省略([§3.4](#34-复制块-copyblock));总览卡片始终保持三栏,说明文字换行。
7. 对话框在窄屏为全屏面板,底部按钮固定;内容超高时面板内部滚动。
8. 所有可点元素(开关、上移 / 下移、菜单、复制、底部导航)最小 `--hit-min`;底部悬浮导航不能挡住最后一行的操作([§7.1](#71-布局))。
9. 验收方法:375px、768px、1280px 三个宽度各走一遍,另用 50 个字符的机器名、IPv6 地址、64 个挂载点的数据各试一次。

## 12. AC 对照

| AC | 规格位置 |
|---|---|
| AC-2 | §7.1(name 与头像)、§7.2、§10 |
| AC-10 | §8.4(名称校验)、§8.5(安装命令与复制)、§3.4 |
| AC-12 | §8.5(只显示一次、关闭确认、不留存) |
| AC-14 | §8.10、§3.3 |
| AC-20 | §8.6、§8.7、§8.8;§4(公开页按顺序显示) |
| AC-21 | §8.2 |
| AC-23 | §3.7、§4、§5.3 |
| AC-25 | §3.1、§3.7、§4、§5.1、§8.2 |
| AC-27 | §6.1、§6.2、§5.5 |
| AC-30 | §9.1(预置目标不区别对待) |
| AC-31 | §9.3 |
| AC-32 | §9.3(应用范围) |
| AC-37 | §6.3、§6.1 |
| AC-38 | §9.5、§3.3 |
| AC-39 | §4、§5 |
| AC-42 | §11,以及 §4、§7.1、§8.2、§9.1 中的窄屏布局 |
| AC-43 | §4(公开页"暂无机器")、§8.3(后台引导) |

## 13. 契约差异与默认处理

以下 8 处是契约没有写明或前后不一致、本规格先按默认值处理的地方。它们由 NNK-20 在契约里给出答案;**答案与这里的默认处理不一致时,以契约为准**,实现按契约改。

1. **速率单位**:网络速率(`net_*_bps`、`net_*_max_bps`)可以从 `agent-ws-protocol.md` §3.2("相邻采样窗口字节差速率")推出是字节/秒;**磁盘读写速率(`disk_read_bps`、`disk_write_bps`)的单位哪里都没写**,OpenAPI 的 `RealtimeMetrics`、`MetricsColumnarSeries` 也都没有单位说明。默认磁盘读写同样按字节/秒显示。
2. **停用的目标是否出现在公开详情里**:`PublicMachineDetailResponse.ping_targets` 和 `PingHistoryResponse.targets` 的说明是"生效目标",没有说明 `enabled = false` 的目标(以及从应用范围中移除的机器)的历史是否仍然返回。默认:前端只渲染 `PingHistoryResponse.targets` 中返回的目标,返回什么就画什么。
3. **`scope = selected` 且 `machine_ids` 为空是否合法**没有定义。默认:前端要求至少选一台。
4. **写接口的 403 与"移出白名单"对不上**:`components.responses.OriginMismatchError` 的描述写着"或账号已不在白名单中",示例错误码却是 `ORIGIN_MISMATCH`;而错误码总表和 `components.responses.ForbiddenAdminError` 把移出白名单定为 `FORBIDDEN`(ADR-0003 §决定.2 只写了返回 `403`,没写错误码)。默认:前端按 `error.code` 区分,`FORBIDDEN` 显示无权限,`ORIGIN_MISMATCH` 显示来源不一致([§3.6](#36-错误处理))。
5. **ping 历史为空时的形状**没有示例:默认目标仍在 `targets` 中,`series` 各数组为空,前端显示"该时间范围内暂无数据"。
6. **登录结果页的链接文字不统一**(OpenAPI 示例中分别为"返回公开面板""返回首页""返回公开首页"),建议登录子 issue 实现时统一为"返回公开首页"。不影响前端。
7. **重新生成 key 之后的在线状态**:没有写明 `regenerateMachineKey` 响应里的 `machine.online` 是否立即为 `false`,也没有写明新 key 的 agent 连上时是否一定推送 `machine_upserted`(`online = true`)——如果旧连接断开后不满 30 秒就重连,服务端可能从未把它判为离线,也就没有"重连恢复在线"事件。默认:新 key 的 agent 完成握手后,服务端总会推送一次该机器 `online = true` 的 `machine_upserted`;[§8.5](#85-安装命令对话框key-只显示一次) 的连接状态行只认这个事件。若服务端不推送,状态行会一直停在"等待 agent 连接…",不影响关闭对话框。
8. **`sort_order` 相同时公开端的排序**:创建和 `PATCH` 都允许传 `sort_order`,可能出现相同值;服务端再按 `created_at`、`id` 排,但 `PublicMachineSummary` 没有 `created_at`,公开端无法在本地复现同样的顺序。默认:`snapshot` 和列表接口返回的顺序为准;收到 `machine_upserted` 后按 `sort_order` **稳定排序**,`sort_order` 相同的机器保持原有相对位置,新出现的机器排在同值机器之后;下一次 `snapshot` 或重新加载时以服务端顺序覆盖。
