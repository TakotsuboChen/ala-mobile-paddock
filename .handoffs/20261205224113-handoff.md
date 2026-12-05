# HANDOFF — 读全文再开始干活

生成时间: 2026-12-02T13:18:00+08:00 · Git HEAD: `e01dbd5`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `e01dbd5`（2026-12-02T13:17:54+08:00；工作切片 `7ffbecf` → 固化 `e01dbd5`；上一归档 `.handoffs/20261202131754-handoff.md`）[V]
- 漂移检查: `git rev-parse HEAD~1` 是否仍 = `e01dbd5`（`git status --porcelain` 与 `git log --oneline -5` 为准）
- 待重探的 [?]: 见 §5
- 先读: [CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、`../ala-mobile-tool/docs/design/PADDOCK_PLAN.md`

## 1. 当前目标
在 `VERSION = 2.0.0` 下上线 Paddock 层级公共文档中心（`/docs` · `/docs/*`）、完全隔离的后台文档编辑器与 S3/OSS 媒体库（`/docs-manage`），以及 CAMDA 纯 SVG `<path>` 矢量字标 Logo、明暗自适应 Favicon 与页签标题优化，完成全量校验并部署线上 `paddock-api:2.0.0-docs`。**已完成并线上验证。**

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片** `7ffbecf`：
  - 后端与迁移：`migrations/0015_docs.sql`、`0016_doc_assets.sql`、`0017_docs_hierarchy.sql`（`parent_id` `ON DELETE RESTRICT`、`node_type` `'doc'|'folder'`、`full_path` 唯一索引）、`model/doc*.go`、`service/doc_storage.go`、`controller/docs.go`、`router/main.go`（`/api/public/docs/*` + `/api/admin/docs/*`）、`spa_docs_route_test.go`、`controller/integration_sql_test.go`。
  - 前端访客 `/docs` & 后台 `/docs-manage`：纯访客树状文档门户（默认全展开、纯文件夹点击展开/折叠、草稿子树及空纯文件夹剪枝、左侧桌面常驻/移动抽屉目录、右下角悬浮本页目录与回顶按钮、独立标题 `CAMDA 文档中心`）；后台树形管理页 + Tiptap WYSIWYG/源码双模编辑器（KaTeX/Mermaid/表格/代码高亮、S3/OSS 媒体上传、`sticky` 吸顶工具栏含保存按钮、右侧吸顶大纲、`ResizeObserver` `--editor-sticky-top`、移动端可滚修复）。
  - 品牌字标与 Favicon：`controller/camda_logo.svg`（2553B 纯 `<path>`、`viewBox="0 0 634.07 103.68"`、`#09090b`/`#ffffff` 自适应）、`controller/admin_auth.go`（embed 默认图标 + 无参数请求 `no-cache`）、`CamdaWordmarkLogo`（去掉 Logo 旁 `CAMDA` 文本）、`web/index.html`（`?v=7d8ee7d5`、`CAMDA`）及 `useSystemConfig`（消除加载态覆写、精确替换 icon 节点、主站/控制台/登录页标题改为品牌名）。
- [V] **固化切片** `e01dbd5`：更新 [CLAUDE.md](CLAUDE.md)（迁移 `0018+`、文档前后台隔离与纯矢量图标规范）、[README.md](README.md) 与 [CHANGELOG.md](CHANGELOG.md)，并将 WSL2 无头浏览器 / Docker `--network=host` 规范写入全局 `~/.claude/CLAUDE.md`。
- [V] **生产部署与线上核验（`8.134.50.222`）**：
  - `paddock-api:2.0.0-docs` 已更新，VPS `configs.site_logo` 已写入纯 `<path>` SVG，`docs`（2 篇已发布文档）与 `paddock_doc_assets`（43 条）在库；`GET /api/public/logo?v=7d8ee7d5` 返回 `200`（2553B），`/api/status` 返回 `"logo":"/api/public/logo?v=7d8ee7d5" "system_name":"CAMDA"`。
  - Edge 无头实测 `/`、`/docs`、`/docs/quickstart`、`/sign-in` 均 `path_logo=1 font_text=0 errors=0`，`/docs` 标题 `CAMDA 文档中心`，其余页 `CAMDA`。
- **工作区**：仅余会前已有但未涉及本次需求的 `M service/oss.go`、`M service/oss_test.go`（mtime `2026-11-29 11:41`，2026-11-14 OSS V4 canonical/test 改动）留在工作区；本次代码与固化提交均已推至 `origin/main`。

### 测试与构建输出（终稿后全新运行，exit 0）
```text
# 前端（cd web && bun run typecheck && bun run lint && bun run build）
tsc -b: 0 errors | oxlint (155 files): 0 warnings, 0 errors (411ms) | rsbuild build: 3.88s (exit 0)

# 后端（ephemeral docker postgres:16-alpine --network=host 127.0.0.1:55439）
go vet ./... -> exit 0
TEST_DATABASE_URL="postgres://paddock:testpw@127.0.0.1:55439/paddock_test?sslmode=disable" go test -p 1 -count=1 ./...
ok  github.com/TakotsuboChen/ala-mobile-paddock            0.006s
ok  github.com/TakotsuboChen/ala-mobile-paddock/common     0.141s
ok  github.com/TakotsuboChen/ala-mobile-paddock/controller 3.253s
ok  github.com/TakotsuboChen/ala-mobile-paddock/model      0.005s
ok  github.com/TakotsuboChen/ala-mobile-paddock/service    0.024s
```

## 3. 决策与理由
- **纯访客 `/docs` 与 `/docs-manage` 彻底分离** [V]——避免将编辑状态和后台 API 混入公开门户，对齐常规开源文档站体验。
- **纯 SVG `<path>` 替代 `@font-face` WOFF2 + `<text>`** [V]——消除异步 CSS 分包导致的 `Arial Black` 字体回退与 Chromium/Edge Favicon 0ms 抓帧 FOIT 空白，使全站与 Favicon 在 0ms 一致呈现。
- **节点级 `useSystemConfig` icon 替换 + `?v=7d8ee7d5` 预对齐** [V]——阻止加载态覆写回无版本 `/api/public/logo`，仅当后端实际更换自定义图标时替换 `<link rel="icon">` 节点触发刷新。

## 4. 失败的尝试 — 不要再试
- 将编辑入口直接放入 `/docs` 访客页 → 用户否决 [X]——固定分离纯访客 `/docs` 与后台 `/docs-manage`。不要再试。
- `PublicHeader` 无条件挂载依赖 `Sidebar`/`Layout` context 的 `<ConfigDrawer>` → 触发 `RootErrorComponent`「页面渲染出现异常」 [V]——已补 `useOptionalSidebar`/`useOptionalLayout` 兼容无 Provider 的公开布局。不要再试。
- 通过 `<text>` + `@font-face` WOFF2 渲染 `CamdaWordmarkLogo` 与 `camda_logo.svg` → 异步分包回退 `'Arial Black'` 文字且 Favicon 0ms 抓帧空白；`useSystemConfig` 在 `loading` 期降级改写 `DEFAULT_LOGO` 加剧缓存竞争 [X]——已全部改用纯 `<path>` 轮廓并仅就绪变更时更新 icon。不要再试。
- WSL2 下通过 PowerShell 子壳或无 `</dev/null` 调用 Windows Chrome/Edge → 互操作子进程挂死 [X]——直调 `.exe` + `timeout` + `</dev/null`。不要再试。
- 长运行 WSL2 内核（`6.18.58.1`）默认新建 netns 执行 `docker run`/`build` → `runc` 报 `can't get final child's PID from pipe: EOF`（`dmesg`：`copy_net_ns -> __netlink_kernel_create` 失败）[V]——加 `--network=host` 跳过新建网络命名空间。不要再试。
- 继承死路（`.handoffs/20261202131754-handoff.md` §4）[?]：`MobileDriverDetail` 限 `latestVer`/`version_code`、`buildRecordBroadcastEvent` 漏查 `l.pedal_mode`、`INSERT INTO users` 漏写 `nextval('user_reg_seq')`、迁移漏保旧版触发点、Tailwind 4 / 全局 `gzip` 二次压缩 / `curl | head` SIGPIPE。

## 5. 已知坑
- ⚠️ **工作区遗留未提交 OSS 改动** `[V]`：`service/oss.go` 与 `service/oss_test.go` 为 2026-11-29 会前已存在改动（已通过本地 `go test` 验证），尚未决定是否单独提交或还原。
- ⚠️ **移动端真机触控/吸顶与用户端强刷 Favicon 待确认** `[?]`：Edge 无头已验桌面渲染 [V]，真机竖屏 `/docs-manage` 编辑吸顶手感与用户已打开旧标签页强刷后矢量 Favicon 显示待用户确认（依赖：用户在浏览器 `Ctrl+F5` 或手机访问复核）。
- ⚠️ **继承未闭环项 `[?]`**：线上管理台「单踏板」与 `pedal_mode=off` 实战播报待观察；`2.0.0` GitHub tag / Release 时机待用户决定；`AVATAR_SIDE = 256`（双处）、双仓赛道中文名两份硬编码、`2000` 行内存日志重启清零。

## 6. 下一步（有序）
1. 请用户在 Edge 中强刷/重开 `/docs` 验证矢量 `CAMDA` Logo 与标签页 Favicon，并在移动端抽查 `/docs` 侧栏抽屉、悬浮目录与 `/docs-manage` 吸顶编辑滚动。
2. 询问用户如何处置工作区会前遗留的 `service/oss.go` & `service/oss_test.go`（独立 commit / 测试后提交 / 保留），以及何时对 `2.0.0` 打 tag 发版。

## 7. 留给用户的开放问题
- 强刷后 Edge `/docs/*` 标签页是否已正常显示 `CAMDA` 矢量 Logo 与紧裁切 Favicon？
- 会前遗留在工作区的 [service/oss.go](service/oss.go) 与 [service/oss_test.go](service/oss_test.go) 是否需要在下个切片单独提交并上线？
- 当前 `VERSION = 2.0.0`（线上运行 `paddock-api:2.0.0-docs`）是否需要打 `v2.0.0` tag / 发布 GitHub Release？
