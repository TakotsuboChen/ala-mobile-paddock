# HANDOFF — 读全文再开始干活

生成时间: 2026-11-27T12:35:00+08:00 · Git HEAD: `5db32ac`（工作切片 `0e86912` → 固化切片 `5db32ac`）
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` @ `5db32ac`（`ala-mobile-paddock`，紧随工作切片 `0e86912`）
- 漂移检查: `git rev-parse HEAD~1` 是否仍 = `5db32ac`（不一致以 `git log -n 5` 实际输出为准）
- 姊妹仓 `../ala-mobile-tool` 同步提交至 `c4a245b`（含 `references/new-api` 本地参考克隆，已 gitignore）[V]
- 先读: [CLAUDE.md](CLAUDE.md) + `../ala-mobile-tool/docs/design/PADDOCK_PLAN.md`（契约源）

## 1. 当前目标
**Paddock 2.0.0 全栈重构并线上发布**：参照 `NewAPI` 以 Go 1.26 + React 19 + TypeScript + Rsbuild + Tailwind CSS 4 重写服务端与管理台，保持模块端 `/v1/*` 零改动、既有 Postgres 数据与管理员登录态零感迁移，并部署 `paddock-api:2.0.0` 上线。**已完成并线上验证**。

## 2. 已验证状态 — 工作实际停在哪
- [V] **全量重构与清理**：[0e86912] 移除 Rust (`Cargo.*`、`paddock-api/`)；新增 Go 后端（`constant/`、`common/`、`dto/`、`model/`、`service/`、`middleware/`、`controller/`、`router/`、`embeds.go`、`main.go`）、迁移 `0014_admin_sessions_v2.sql`、React 19 SPA（`web/`）及多阶段 [Dockerfile](Dockerfile)。
- [V] **固化与文档**：[5db32ac] 新建 `CLAUDE.md`（含交接入口），更新 `README.md` 与 `CHANGELOG.md`（`[2.0.0]`），`deploy/docker-compose.vps.yml` 与线上 `diff` 为空。
- [V] **本地验证（全新 shell，退出码均为 0）**：
  - `cd web && bun run typecheck && bun run lint && bun run build` → `tsc -b` 0 错、`oxlint` 138 文件 0 错 0 警、`rsbuild build` 2.12s（805.3 kB gzip）
  - `go vet ./...` 与 `TEST_DATABASE_URL=... go test -p 1 -count=1 ./...`（`postgres:17-alpine` 临时库）→ `common`(0.133s) / `controller`(0.853s) / `model`(0.004s) / `service`(0.017s) 全绿
  - `paddock-api:2.0.0` 容器实测（55.3 MB）：新库与模拟 `_sqlx_migrations`(1..13)+自定义 `configs` 升级双通，`/v1/health`、预压缩静态 JS 单次 gzip、SPA 回退、404 JSON、`POST /api/user/login` + Refresh Token 轮换 + 全量 `/api/*` 接口 200。
- [V] **线上备份与部署（`8.134.50.222`）**：
  - 升级前库备份：`~/paddock/backups/backup-pre-2.0.0-20261127122312.dump`（2.3 MB）
  - 容器 `paddock-app-1` 运行 `paddock-api:2.0.0`；`paddock_go_migrations` 记录 `1..14`；DB 完整保留 `users=256 / laps=6275 / best_laps=938 / records=37 / sessions=499 / configs=22 / admins=1`（`Takotsubo` `auth_version=1` `$argon2id$`）；日志正常且已处理实时 `/qq/webhook -> 200`。
  - 线上 HTTPS：`https://paddock.takotsubo.cloud` `/v1/health`(`2.0.0`)、`/v1/leaderboard/points`(163)、`/v1/leaderboard/track/5`(76)、`/v1/driver/...`、`/v1/avatar/...`、`qq/`、`tg/`、`/api/status`、`/api/public/overview`、`/api/public/logo`、`/` 与静态资源均 200。
- 工作区: 仅余待提交的 `HANDOFF.md` 与 `.handoffs/20261127123428-handoff.md`。

## 3. 决策与理由
- **完全平滑升级而非重构库表** [V]——保留 `0001`–`0013` 原表结构，仅加 `0014_admin_sessions_v2.sql`，启动探测 `_sqlx_migrations` 跳过旧迁移、`admins` 非空不重播默认管理员、`common/crypto.go` 原生解析 Rust Argon2id PHC 字符串。
- **静态资源防二次 gzip** [V]——按 NewAPI `web-router.go` 把 `gzip.Gzip` 放进 `r.NoRoute` 并以 `!serveFS.Exists` 守卫（见 `CLAUDE.md`）。否决全局 `r.Use(gzip.Gzip(...))`，否则会与 `ServeFrontendFiles` 预压缩冲突。
- **部署只换 `.env` 镜像 tag** [V]——继续沿用 `PADDOCK_IMAGE=paddock-api:2.0.0`，不改 `deploy/docker-compose.vps.yml`。

## 4. 失败的尝试 — 不要再试
- `controller` 同包集成测试引 `router` → Go 报 `import cycle not allowed in test` [V]——须用独立测试包 `package controller_test`。不要再把调用 `router.SetupRouter` 的测试放进 `package controller`。
- Tailwind CSS 4 + Rsbuild 直用 `@import 'shadcn/tailwind.css'` → 构建报错找不到模块 [V]——改用 `@import "tailwindcss"; @import "tw-animate-css";`。
- `r.Use(gzip.Gzip(...))` 与 `ServeFrontendFiles` 并列注册 → 预压缩资源可能被二次 gzip [V]——必须放 `NoRoute` 且用 `!serveFS.Exists` 守卫。
- `set -euo pipefail` 下 `curl | head` 触发退出码 23（`SIGPIPE`），`ssh bash -s` heredoc 内插 `docker exec -i` 会吞掉剩余输入 [V]——验证用 Python / 非 `-i` 命令参数。
- 继承自 `.handoffs/20261127123428-handoff.md` §4：compose 按仓内文件 `sed` [V] / `scp` 默认 `root` [X] / `psql -v` 传大 JSON（见 memory `paddock-deploy-chain-local-build`）。原 Rust 死路（VPS `cargo build` OOM、`serde Option`、`askama`、`jsdom`）随 Rust 下线作废 [X]。

## 5. 已知坑
- ⚠️ **线上控制台浏览器实登与设置页操作未由人工实点** [?]——因无 `Takotsubo` 明文密码，线上未直接走浏览器提交登录表单；密码哈希校验依赖 `common/crypto_test.go` 的 Rust Argon2id 向量测试与库内 `$argon2id$` 前缀核对。
- ⚠️ **群内真实 Bot 指令互动未现场触发** [?]——`/qq/`、`/tg/` 与实时 `/qq/webhook` 返回 200，但注册/重置/查询用户名/破纪录播报的完整端到端群消息表现仍待下一次实际群交互验证。
- ⚠️ 继承项 `[?]`：`AVATAR_SIDE = 256` 双处硬编码（`service/avatar_migrate.go` 与 `AvatarCompress.kt`）；双仓赛道中文名两份硬编码；运行日志内存环形缓冲（2000 行）重启后清零（持久化看 container stdout）。
- （已解决 `[V]`：原 `HANDOFF.md` §5 中的 Dockerfile 无版本注入、manage_admin 网页 SSR 未验及 `0ba46f2` 旧坑已随 2.0.0 Go + React SPA 重构与本地/线上验证消除，不再搬运。）

## 6. 下一步（有序）
1. **用户实机/浏览器验收**：访问 `https://paddock.takotsubo.cloud` 以原 `Takotsubo` 账号登录后台，实点仪表盘/车手/圈速（含 13 项调教）/双日志终端/Bot 设置与 OSS 状态确认手感与展示。
2. **群内 Bot 抽查**：在 QQ / Telegram 群内抽查常用指令与破纪录播报输出。
3. **（可选，由用户决定）打 `v2.0.0` git tag**：当前代码与线上均已跑在 `2.0.0`，如需发布 GitHub Release 再按用户指令打 tag。

## 7. 留给用户的开放问题
- 新版 NewAPI 风格控制台 UI 文案、夜间配色或列表字段展示是否需要进一步微调？
- `2.0.0` 是否需要同步补发仓库 git tag / GitHub Release？
