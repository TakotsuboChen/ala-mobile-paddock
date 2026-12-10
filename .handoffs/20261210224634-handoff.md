# HANDOFF — 读全文再开始干活

生成时间: 2026-12-06T16:23:36+08:00 · Git HEAD（参考最近提交）: `f7e77d0`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `f7e77d0`（工作切片 `a533a5b` → `c7f894b` → 固化切片 `f7e77d0`；上一归档 `.handoffs/20261206162336-handoff.md`；联动模块仓 `../ala-mobile-tool` `ac291b4` → `33ede0f` → `b7aa950` → `e0c7a98`）[V]
- 漂移检查: `git rev-parse --short HEAD~1` 是否仍 = `f7e77d0`——以 `git status --porcelain` 与 `git log --oneline -5` 实际输出为准
- 待重探的 [?]: 见 §4 与 §5
- 先读: [CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、`../ala-mobile-tool/docs/design/LIVERY_CDN_RESEARCH.md`

## 1. 当前目标
在 `VERSION = 2.0.0` 下交付并上线 **`paddock-api:2.0.0-liveries19`**：完成涂装 v4（`0026_livery_v4_quota_async_claims.sql` 月度配额与赞助证明账本、单审核员反馈互斥认领、原创撤回重编与直接裁决、后台配置规则与 `publishing` 筛选）、异步 `'publishing'`（「审核通过，正在缓存」）驱动 **`NationwidePublishWarmSession` 25-VIP 预热与死节点 3 次熔断闸门**、`liveryImageSem` 并发信号量，以及修复 `MobileLiveryPackDownload` 在 `pgxpool` `MaxConns=12` 下的事务内嵌套连接池自死锁；本地 `-race`、真库集成/高强压测与线上真实实测全绿并零残留。

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片 1** `a533a5b`（`migrations/0026_livery_v4_quota_async_claims.sql`、`model/livery.go`、`service/{livery_quota,livery_crypto,cdn_warmup,r2_test,cdn_warmup_stress_test}.go`：v4 迁移模型与配额计算、`liveryImageSem`、`NationwidePublishWarmSession` 及死节点熔断单元/并发测试）已推送 `origin/main`。
- [V] **工作切片 2** `c7f894b`（`main.go`、`router/main.go`、`controller/{admin_livery_storage,livery_feedbacks,mobile_liveries,livery_integration_test,livery_r2_integration_test,livery_v4_integration_test,livery_highload_stress_test}.go`、`web/src/features/{liveries/admin-liveries-page,system-settings/livery-storage}.tsx`：异步缓存上架、防连接池死锁、反馈认领与赞助提额、管理台与全链路压测）已推送 `origin/main`。
- [V] **固化切片** `f7e77d0`（[CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)）已推送 `origin/main`。
- [V] **线上部署与真实高强实测（`paddock.takotsubo.cloud`）**：运行 `paddock-api:2.0.0-liveries19`（通过 `.env` `PADDOCK_IMAGE` 切换，`deploy/docker-compose.vps.yml` 与线上零差异；备份 `paddock-pre-liveries19_20261206_160757.dump`）。4 作者 12 槽并发上传 `0.91s`，`600/600` EdgeOne 预热探测 `failed=0`；`20` 个内地单播 VIP `t=0s` `240/240` 预览 `100% HIT` + `125/126` `.aliv HIT`，确认 `43.174.*` 为 EdgeOne `NX-CT/Public-114` Anycast 节点；测后清零全部临时数据（`users=378`、`packs=6`、`items=19`、`stress_users=0`、`stress_subs=0`、`stress_logs=0`）。
- **工作区**：除待随本次交接提交的 `.handoffs/20261206162336-handoff.md` 与本 `HANDOFF.md` 外完全干净。

### 测试与构建输出（代码定稿后运行，exit 0）
```text
$ go test -v -p 1 -race -count=1 ./service ./controller -run "TestNationwide|TestPrioritize|TestCDNWarmup|TestLivery"
ok  github.com/TakotsuboChen/ala-mobile-paddock/service    3.460s
ok  github.com/TakotsuboChen/ala-mobile-paddock/controller 71.042s (TestLiveryHighLoadEndToEndNationwideSimulation 16.67s: 768/768 preview HIT, 128/128 download HIT, 0 post-approve R2 reads)

$ go vet ./... && TEST_DATABASE_URL="..." go test -p 1 -count=1 ./...
-> PASS in 33s (temporary container paddock-test-pg removed)

$ cd web && bun run typecheck && bun run lint && bun run build
-> oxlint: Found 0 warnings and 0 errors (159 files) | rsbuild build: ready built in 3.96s (dist Total 10352.5 kB)
```

## 3. 决策与理由
- **`publishing` 异步状态推进 `NationwidePublishWarmSession` 全网 25-VIP 预热完毕后再置 `'approved'`** [V] —— 单靠 1–2 个电信 Core Shield VIP 在实测 4 涂装上架时仍有 2 涂装于部分节点 `MISS` 龟速；新流程通过 Stage 1 健康种子转移（`bootstrapMu`）→ Stage 2 封面/预览优先（`80ms` 全局节奏 / `10` worker）扫完全国单播 VIP + `deadVIPStrikeThreshold=3` 死节点熔断，并由 `EnqueueLiveryPublishWarmupTargets` 后台补温失败节点，彻底达成 `t=0s` 全国 `HIT`。
- **严禁在 `tx` 事务未结束前调用传入 `*pgxpool.Pool` 的辅助函数** [V] —— `model/db.go` `MaxConns=12` 下，`MobileLiveryPackDownload` 在 `tx` 内调用 `ResolveLiveryURLResolver(ctx, pool)` 会在 12 并发下载时立刻耗尽池连接自死锁 120s 报 500；已将此类调用统统移到 `tx.Commit()` 之后。

## 4. 失败的尝试 — 不要再试
- 在持有 `tx := pool.Begin(ctx)` 期间调用接收 `*pgxpool.Pool` 的函数（如 `ResolveLiveryURLResolver(ctx, pool)`）→ `12` 并发下载必引发全池自死锁直到 120s 超时 500 [X]——必须放到 `tx.Commit()` 之后。不要再试。
- 只预热 1–2 个电信 Core Shield VIP 即切 `'approved'` 对外上架 → 刚过审进市场仍会撞到未覆盖边缘节点 `MISS` [X]——改用 `'publishing'` + `NationwidePublishWarmSession`。不要再试。
- 未设 `deadVIPStrikeThreshold` 熔断器直接让所有 VIP 跑完 6 次重试验收 → 海外/Anycast 异常节点（如 `43.174.*`）会在 20+ 对象上把总闸耗时拖长数倍 [X]。
- （继承自 `.handoffs/20261206162336-handoff.md` §4，未在本会话复测均标 `[?]`，已证伪维持 `[X]`）：
  - `MarkCDNKeysWarmingPending` 屏蔽 `cdn_url` 导回 VPS [X] / `LEFT JOIN` 上裸写 `FOR UPDATE`（须 `OF <主表别名>`）[V] / `main.go` 漏引 `controller` [?] / 编辑入口塞进 `/docs` [X] / `PublicHeader` 无条件挂 `<ConfigDrawer>` [?] / `<text>` + WOFF2 字标 [X] / WSL2 Docker 不传 `--network=host` [V]（本会话亦已用 `--network=host` 跑 PG17 集成测试与镜像构建通过）/ `MobileDriverDetail` 限 `latestVer`、`INSERT users` 漏 `user_reg_seq`、全局二次 gzip、`curl | head` SIGPIPE [?]。不要再试。

## 5. 已知坑
- ⚠️ **`43.174.*` EdgeOne Anycast 节点行为与 `3 GiB` Garage 热备淘汰周期待长观察** [?]：`liveries19` 实测已确认 `43.174.*` 属 EdgeOne `NX-CT/Public-114` 海外/公共 Anycast 节点而非国内区域单播机房；EdgeOne 免费版长期高比例图片风控阈值及 `DefaultMaxHotGarageMirrorBytes`（`3 GiB`）跨界后淘汰日志待后续观察。
- ⚠️ **继承未闭环项 [?]**：真实 PostgreSQL `controller` 集成测试仍须带本地 `TEST_DATABASE_URL` 且 `-p 1` 串行运行；移动端 `/docs` 抽屉与 `/docs-manage` 吸顶手感、`2.0.0` 打 tag/Release 时机、`AVATAR_SIDE = 256`、`2000` 行内存日志重启清零、双仓赛道中文名两份硬编码。

## 6. 下一步（有序）
1. 持续观察线上 `paddock-api:2.0.0-liveries19` 容器日志中异步 `'publishing'` 预热耗时、死节点熔断分布及赞助提额/配额账本运行状况。
2. 如需启用多吉云/阿里云备用加速域名，在 Web 管理台 `/system-settings/livery-storage` 配置并自检后一键热切 `livery_public_base` / `livery_blob_public_base`。
3. 待用户决定 `v2.0.0` 正式打 tag / 发布 GitHub Release 时，同步整理 Release Notes。

## 7. 留给用户的开放问题
- 线上 `paddock-api:2.0.0-liveries19` 在真机端全流程（上传/配额与赞助/异步缓存上架/即刻预览下载）的实测感受是否满意？
- 当前 `VERSION = 2.0.0` 何时准备打 `v2.0.0` tag / 发布 GitHub Release，以及是否需要提前配通备用商业 CDN 域名？
