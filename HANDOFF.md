# HANDOFF — 读全文再开始干活

生成时间: 2026-12-10T22:47:00+08:00 · Git HEAD（参考最近提交）: `46e18c4`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `46e18c4`（工作切片 `40cd6b0` → `7fa6e6e` → 固化切片 `46e18c4`；上一归档 `.handoffs/20261210224634-handoff.md`；联动模块仓 `../ala-mobile-tool` `eabb988` → `cbb8a1a` → `67ea44a`）[V]
- 漂移检查: `git rev-parse --short HEAD~1` 是否仍 = `46e18c4`——以 `git status --porcelain` 与 `git log --oneline -5` 实际输出为准
- 待重探的 [?]: 见 §4 与 §5
- 先读: [CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、`../ala-mobile-tool/docs/design/LIVERY_DESIGN.md`

## 1. 当前目标
在 `VERSION = 2.0.0` 下交付并上线 **`paddock-api:2.0.0-liveries20`**：完成涂装 v5（`0027_livery_v5_locks_and_notes.sql`、`0028_livery_real_era_suffix.sql`），实现全流程编辑会话锁与审核态锁、审核员直连作者反馈闭环、多贡献者/他人原创裁决与必填原因、JPG 与 PNG 原生编码上传、累计下载次数、最近更新说明透传及现实涂装双时代（`（地效）` / `（空力）`）标题自动同步；本地真库测试、公网 HTTPS 冒烟与真机实测均已通过。

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片 1** `40cd6b0`（`migrations/{0027_livery_v5_locks_and_notes,0028_livery_real_era_suffix}.sql`、`constant/livery.go`、`model/livery.go`、`service/{livery_png,livery_png_test}.go`：表结构与双时代标题回填迁移、规范化虚构键与 `SyncCanonicalRealEraTitlesTx`、PNG/JPG 双格式验证与 JPEG 阶梯压缩）已推送 `origin/main`。
- [V] **工作切片 2** `7fa6e6e`（`router/main.go`、`controller/{livery_locks,livery_draft_helpers,mobile_liveries,livery_feedbacks,admin_liveries,integration_sql_test,livery_integration_test,livery_v5_integration_test}.go`：`/v1/liveries/locks/{acquire,release}`、`source='moderator'` 直连反馈置空 `handle_note` 并接收回复、`mod_removed` + `skip_proof_requirement`、`download_count` 累计、全链路双时代标题联动与 `TestLiveryV5LocksJpegWithdrawModFeedbackAndUpdateNotesPostgres` 真库集成测试）已推送 `origin/main`。
- [V] **固化切片** `46e18c4` 已推送 `origin/main`：更新 [CLAUDE.md](CLAUDE.md)（标记 `0014`–`0028` 为已上线迁移、新迁移 `0029+`，并补齐涂装 v5 不变量）与 [CHANGELOG.md](CHANGELOG.md)（`liveries20` `[Unreleased]` 说明）。
- [V] **线上部署与公网核验（`8.134.50.222` / `paddock.takotsubo.cloud`）**：部署前 Postgres 备份 `/home/takotsubo/paddock/backups/paddock-pre-liveries20-20261210-222927.dump`（`2.6M`）；`paddock-app-1` 运行 `paddock-api:2.0.0-liveries20`（只改 `~/paddock/.env` `PADDOCK_IMAGE`，`deploy/docker-compose.vps.yml` 与仓内一致），启动日志确认已应用 `0027` 与 `0028` 迁移并监听 `0.0.0.0:8080`。公网 `GET /v1/health` → `200`（`{"status":"ok","version":"2.0.0"}`）、`GET /api/status` → `200`、`GET /v1/leaderboard/points?version=200151` → `200`（`13694` B）、`GET /` → `200` HTML、`GET /v1/liveries/market`（未鉴权）→ 预期 `401`。
- **工作区**：除待随本次交接提交的 `.handoffs/20261210224634-handoff.md` 与本 `HANDOFF.md` 外干净。

### 测试与构建输出（代码定稿后于本会话重跑，exit 0）
```text
$ cd web && bun run typecheck && bun run lint
-> tsc -b & oxlint: Found 0 warnings and 0 errors (159 files, 586ms)

$ go vet ./... && TEST_DATABASE_URL="postgres://paddock:t@127.0.0.1:55435/paddock?sslmode=disable" go test -p 1 -count=1 ./...
-> ok  github.com/TakotsuboChen/ala-mobile-paddock            0.007s
-> ok  github.com/TakotsuboChen/ala-mobile-paddock/common     0.123s
-> ok  github.com/TakotsuboChen/ala-mobile-paddock/controller 25.117s
-> ok  github.com/TakotsuboChen/ala-mobile-paddock/model      0.005s
-> ok  github.com/TakotsuboChen/ala-mobile-paddock/service    9.064s
```

## 3. 决策与理由
- **官方涂装双时代后缀按实际共存状态双向动态维护 `[V]`**——`SyncCanonicalRealEraTitlesTx` 仅在同年份/分站同时存在 `era=0`（地效）与 `era=1`（空力）已上架涂装时才向双方追加 `（地效）` / `（空力）`，退回单时代时自动去掉；并支持在已有 `tx` 内传 `tx` 调用，避免触发 `pgxpool MaxConns=12` 自死锁。
- **审核直发反馈与普通提交反馈共用表但隔离展示流 `[V]`**——`source = 'moderator'` 直发反馈时留空 `handle_note`，使其进入作者侧处理/答复通道而不再污染「提交的反馈」。

## 4. 失败的尝试 — 不要再试
- 用无鉴权 `curl -sf .../v1/liveries?page=1&limit=3` 当作健康探针 [X]——路由实际为 `/v1/liveries/market` 且受 `authed` 中间件保护（未登录返回 `401`），不要把路径猜错成 `/v1/liveries`。不要再试。
- （继承自 `.handoffs/20261210224634-handoff.md` §4，未在本会话复测均标 `[?]` / 原 `[X]`）：
  - 在持有 `tx := pool.Begin(ctx)` 期间调用接收 `*pgxpool.Pool` 的函数 [X] / 只预热 1–2 个电信 Core Shield VIP 即切 `'approved'` 对外上架 [X] / 未设 `deadVIPStrikeThreshold` 熔断器 [X] / `MarkCDNKeysWarmingPending` 屏蔽 `cdn_url` 导回 VPS [X] / `LEFT JOIN` 上裸写 `FOR UPDATE`（须 `OF <主表别名>`）[?] / 编辑入口塞进 `/docs` [X] / `<text>` + WOFF2 字标 [X] / WSL2 Docker 不传 `--network=host` [?] / `MobileDriverDetail` 限 `latestVer`、`INSERT users` 漏 `user_reg_seq`、全局二次 gzip、`curl | head` SIGPIPE [?]。不要再试。

## 5. 已知坑
- ⚠️ **`controller/mobile_liveries.go` L3358 与 `controller/livery_feedbacks.go` L1244/1248 的 `ORDER BY (claimed_by = $1) DESC` 仍受 PG `NULLS FIRST` 影响 `[V]`**：本会话代码检查确认尚未改成 `COALESCE(..., false) DESC`（客户端维持置顶排序兜底）。
- ⚠️ **继承未闭环项 `[?]`**：`43.174.*` EdgeOne Anycast 节点稳定性与 `3 GiB` Garage 热备淘汰周期长期观察；真实 PostgreSQL `controller` 集成测试仍须带本地 `TEST_DATABASE_URL` 且 `-p 1` 串行运行；移动端 `/docs` 抽屉与 `/docs-manage` 吸顶手感、`2.0.0` 打 tag/Release 时机、`AVATAR_SIDE = 256`、`2000` 行内存日志重启清零、双仓赛道中文名两份硬编码。

## 6. 下一步（有序）
1. 观察线上 `paddock-api:2.0.0-liveries20` 容器运行日志，重点留意编辑锁（`locks/*`）TTL 释放、双时代标题同步与 `'publishing'` 预热耗时。
2. 若决定根治服务端队列排序 `NULLS FIRST`，在 `controller/mobile_liveries.go` 与 `controller/livery_feedbacks.go` 将 `ORDER BY (claimed_by = $1) DESC` 改为 `ORDER BY COALESCE(claimed_by = $1, false) DESC` 并补真库测试后发版。
3. 待用户决定 `v2.0.0` 正式打 tag / 发布 GitHub Release 时，同步整理 Release Notes。

## 7. 留给用户的开放问题
- 当前 `paddock-api:2.0.0-liveries20` 已与客户端联调通过，是否择机将 `ORDER BY (claimed_by = $1) DESC` `NULLS FIRST` 一并修复上线，或等有其他服务端改动再一起发版？
- `VERSION = 2.0.0` 何时准备正式打 `v2.0.0` tag / 发布 Release？
