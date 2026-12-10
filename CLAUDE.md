# CLAUDE.md — Ala Mobile Paddock (2.0.0+)

## Cross-session handoff

- On session start: read [HANDOFF.md](HANDOFF.md) fully, then summarize the previous session's goal, current state, and next step before proceeding.

## 技术栈与日常命令

- **技术栈**：Go `1.26`（Gin + pgx/v5 + Argon2id + JWT/Refresh 会话）+ React `19` + TypeScript + Rsbuild + Tailwind CSS `4`（参照 `new-api` 架构重构），静态构建产物与迁移 SQL 编译期嵌入单二进制（`embeds.go`）。
- **版本单一事实源**：`VERSION` 与 `constant/paddock.go`（`constant.Version`），`GET /v1/health` 与 `/api/status` 返回之；改版本须事先获用户确认。
- **前端校验与构建**：
  ```bash
  cd web && bun run typecheck && bun run lint && bun run build
  ```
- **后端静态检查与真库集成测试**（须指向本地/临时测试库，`controller/integration_sql_test.go` 拒绝非本地 host）：
  ```bash
  go vet ./...
  TEST_DATABASE_URL="postgres://paddock:testpw@127.0.0.1:55432/paddock_test?sslmode=disable" go test -p 1 -count=1 ./...
  ```
- **镜像构建**：`DOCKER_BUILDKIT=1 docker build -t paddock-api:<ver> -f Dockerfile .`

## 仓库核心不变量（改前必读）

- **静态预压缩防二次 gzip**：`router/main.go` 中 `gzip.Gzip(...)` 必须放在 `r.NoRoute` 链内并以 `!serveFS.Exists("/", c.Request.URL.Path)` 为守卫（对齐 NewAPI `web-router.go`）。禁止用全局 `r.Use(gzip.Gzip(...))` 包裹 `ServeFrontendFiles`，否则预压缩静态资源会被二次压缩导致浏览器 `ERR_CONTENT_DECODING_FAILED`。
- **历史库平滑升级契约**：`migrations/` 下 `0001`–`0013` 与历史 Rust `_sqlx_migrations` 一一对应，`0014`–`0028` 为已上线 2.0.0 迁移；**禁止改动任何已应用编号**，新迁移只可追加 `0029+`。`model/migrate.go` 在检测到 `_sqlx_migrations` 或现有列时跳过 `0001`–`0013`；`EnsureBootstrapAdmin` 在 `admins` 非空时绝不写入默认账号；`common/crypto.go` 兼容历史 `$argon2id$` PHC 哈希。
- **公共文档中心与后台编辑隔离**：`/docs` 与 `/docs/*` 为纯访客树状只读门户（禁止塞入编辑 UI 或后台接口调用），管理员编辑与附件上传（经 `service/doc_storage.go` 存 Garage/OSS）统一在 `/docs-manage`；纯文件夹 `node_type='folder'` 不可跳转且删非空节点触发 `ON DELETE RESTRICT` 返回 `409`；改动公共路由须保持 `spa_docs_route_test.go` 通过。
- **品牌字标与 Favicon 纯矢量红线**：`CamdaWordmarkLogo` 与 `controller/camda_logo.svg` 必须保持零 `@font-face` 的纯 SVG `<path>` 轮廓（禁止退回 `<text>` + WOFF2/异步 CSS，否则 Chromium/Edge Favicon 0ms 抓帧因 FOIT 变空白且页内字标偶发回退系统字体）；`web/index.html` 默认 `?v=<sha256[:8]>` 须对齐 `/api/status` 返回值，`useSystemConfig` 仅在 `status?.logo` 就绪且变化时替换 `<link rel="icon">` 节点，避免加载态降级覆写为裸 `/api/public/logo`。
- **单一事实源与迁移行为一致性**：
  - 排行榜积分 CTE、加成公式、辅助中文展示（`"single"`=`"单踏板"`）与零辅助三要素判据（`pedal_linear && tc_off && abs_off`）均收口于 `model/score.go`；`/v1/driver` 的 `record_count` / `record_rank` 必须统计全版本 `records(kind='version')` 组合数，不可按 `latestVer` 过滤。
  - QQ / Telegram Bot 共享规则引擎与内置动作元数据（`action_metas`）在 `service/bot_core.go`，`configs.bot_message_rules` 只要键存在即视作用户数据、永不回落预设。
  - **破纪录主动播报四挂点不得遗漏**：`MobileLapsPost`（模块上传）与 `ApiAdminLapCreate` / `ApiAdminLapUpdate` / `ApiAdminLapDelete`（管理端新增/编辑/删除）必须一致触发 `service.BroadcastRecordAsync`（管理端走 `BroadcastLapChange` / `BroadcastLapChangeIfChanged`，保持与重构前 Rust 一致的 `alltime > version` 优先与删除递补语义），任何重构或接口改动须保留全部触发挂点并通过 `TestAdminLapBroadcastParityPostgres` 验证。
- **涂装市场核心不变量（2026-12-10 v5 升级）**：
  - `ALIV1`（AES-256-GCM）密钥混淆分片须与 `../ala-mobile-tool/native/src/aliv_crypto.c` 逐字节一致；预览图统一 `256×256` JPEG，上传原生支持 **PNG 与 JPG**（要求 `1:1`、`256..8192` 并规范至 `1024/2048` 且 `≤2MB`，`service/livery_png.go` + `liveryImageSem` 并发解码/重压信号量防爆发 OOM）；全盘车队展示名统一 `红牛二队`（保留旧名检索别名）。
  - 互斥编辑会话锁与双时代标题同步（`0027`–`0028`）：`controller/livery_locks.go` 提供 `/v1/liveries/locks/{acquire,release}`（90s TTL），配合 `uq_livery_submissions_active_lock_key` 实现“编辑进入 → 审核出结果”全流程锁；现实涂装当同年份/分站同时存在地面效应与主动空力两套时，由 `model.SyncCanonicalRealEraTitlesTx`（在提交、审核、`mod_removed`/删除及后台下架处同步触发，且可安全在 `tx` 内传 `tx` 运行不触碰 `pool`）自动补齐与还原 `（地效）` / `（空力）` 标题后缀；下载量 `download_count` 按总下载/更新次数累计。
  - PostgreSQL 含 `LEFT JOIN` 的加锁查询必须写 `FOR UPDATE OF <主表别名>`（裸 `FOR UPDATE` 在真库报 `0A000`）；审核与反馈认领租约 `1h`、每审核员各自限认领 `1` 单、同一 `target_pack_id` 同时仅允许 `1` 条活跃更新请求（含 `publishing`），由后台 1 分钟协程 `controller.ReleaseExpiredLiveryClaims` 自动回收超时认领；月度下载配额与赞助提额账本收口于 `service/livery_quota.go`（按北京时间每月 1 日 00:00 重置，审核员无限流量）。
  - **数据库连接池防自死锁红线**：`model/db.go` 固定 `pgxpool` `MaxConns = 12`；**禁止在持有未提交/未回滚的 `tx` 事务期间再调用传入 `*pgxpool.Pool` 的辅助函数**（如 `ResolveLiveryURLResolver`），否则 12 并发下载即可耗尽池连接触发 120s 死锁 500；Pool 级读取/清理必须在 `tx.Commit()` 之后执行。
  - R2 + EdgeOne 全网预热发布闸门（2026-12-06）：开启 `r2` 模式后暂存与审核图留本地 Garage；审核通过后提交进入异步 `'publishing'`（「审核通过，正在缓存」，对市场不可见），后台 `16` 并发 Fail-Closed 写 R2 并流式驱动 `NationwidePublishWarmSession`（Stage 1 `bootstrapMu` 健康节点故障转移点亮上层 L2 护盾 → Stage 2 封面/预览优先队列以 `warmupPublishWorkers=10` / `warmupPacingInterval=80ms` 扫完国内 ~25 个三网单播 VIP + `deadVIPStrikeThreshold=3` 死节点熔断）直至 `CloseAndWait()` 完毕方切换 `'approved'` 上架，残留失败 VIP 再交 `EnqueueLiveryPublishWarmupTargets` 异步补温。已上架对象始终返回 CDN URL（绝不因预热未完把主下载导回 VPS），本地 Garage 仅保留 `DefaultMaxHotGarageMirrorBytes`（`3 GiB`）自动裁剪热备供 `?proxy=1` 应急。
- **部署与安全红线**：线上切换镜像只修改服务端 `.env` 的 `PADDOCK_IMAGE`，保持 `deploy/docker-compose.vps.yml` 与线上逐字一致；严禁向 git 提交任何生产 IP、密码、密钥或 `.env`。
