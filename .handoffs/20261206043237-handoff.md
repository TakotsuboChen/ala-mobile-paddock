# HANDOFF — 读全文再开始干活

生成时间: 2026-12-05T22:41:13+08:00 · Git HEAD（参考最近提交）: `3ffcc33`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `3ffcc33`（2026-12-05；工作切片 `f5c2fba` → 固化切片 `3ffcc33`；上一归档 `.handoffs/20261205224113-handoff.md`）[V]
- 漂移检查: `git rev-parse --short HEAD~1` 是否仍 = `3ffcc33`——以 `git status --porcelain` 与 `git log --oneline -5` 实际输出为准
- 待重探的 [?]: 见 §4 与 §5
- 先读: [CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、`../ala-mobile-tool/docs/design/LIVERY_DESIGN.md`

## 1. 当前目标
在 `VERSION = 2.0.0` 下交付云端涂装市场、1950–2026 官方 F1 赛历（`0018`–`0024`）、双向反馈中心、草稿事务与失效保护、`1h` 单人审核认领裁决及 `/liveries-manage` Web 控制台（线上镜像 `paddock-api:2.0.0-liveries7`），已完成交接并由用户在模块实机验证基本通过。

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片** `f5c2fba`（36 files：`migrations/0018`–`0024`、`constant/livery.go`、`model/livery.go`、`service/livery_*.go`、`controller/*liveries*.go`、`web/src/features/liveries/`、`liveries-manage.tsx` 及联调接口）已推送 `origin/main`。
- [V] **文档固化切片** `3ffcc33`（[CLAUDE.md](CLAUDE.md) 迁至 `0025+` 与涂装/外连接锁不变量、[CHANGELOG.md](CHANGELOG.md)、[README.md](README.md)）已推送 `origin/main`。
- [?] **线上部署与实机联调（`8.134.50.222`）**：本会话 `/compact` 前已部署 `paddock-api:2.0.0-liveries7`（升级前备份 `~/paddock/backups/pre-liveries7-20261205-220926.dump`）并应用 `0024_livery_v3.sql`；交接前用户在实机确认「涂装市场功能基本测试通过」。
- **工作区**：会前遗留的 `M service/oss.go`、`M service/oss_test.go`（`2026-11-29`，OSS V4 canonical/test 改动）刻意保留未暂存；其余仅待随本切片提交的 `.handoffs/20261205224113-handoff.md` 与本 `HANDOFF.md`。

### 测试与构建输出（交接前运行，exit 0）
```text
$ go vet ./... && go test -count=1 . ./common/... ./model/... ./service/...
Command exited with code 0.
ok  github.com/TakotsuboChen/ala-mobile-paddock         0.009s
ok  github.com/TakotsuboChen/ala-mobile-paddock/common  0.250s
ok  github.com/TakotsuboChen/ala-mobile-paddock/model   0.009s
ok  github.com/TakotsuboChen/ala-mobile-paddock/service 5.723s

$ cd web && bun run typecheck && bun run lint
$ tsc -b
$ oxlint -c .oxlintrc.json src
Found 0 warnings and 0 errors (157 files, 748ms), exit 0
```
- 真实 PostgreSQL 17 集成测试（`controller/integration_sql_test.go` & `livery_integration_test.go` 含 `TestLiveryMarketWorkflowAndModerationPostgres` / `TestLiveryV3FeaturesPostgres`）及 `bun run build` 在 `liveries7` 构建部署前全量通过 [?]。

## 3. 决策与理由
- **全套契约与防提取 / 审核 / 双向反馈规则** —— 已统一固化至 [CLAUDE.md](CLAUDE.md)「涂装市场核心不变量」与 `../ala-mobile-tool/docs/design/LIVERY_DESIGN.md`，避免双端重复抄写产生漂移。
- **保留历史 `service/oss.go` & `service/oss_test.go` 未提交改动** [V] —— 与本次涂装需求无关且属于会前既有改动，遵循只提交本次切片、不夹带无关改动的约束留给用户单独裁决。

## 4. 失败的尝试 — 不要再试
- `SELECT ... FROM livery_feedbacks f LEFT JOIN livery_packs p ... FOR UPDATE` 未指定 `OF f` → 真实 PostgreSQL 17 报 `0A000`（`FOR UPDATE` 不能用于外连接可空侧）[V]——含 `LEFT JOIN` 的锁查询必须写 `FOR UPDATE OF <主表别名>`。不要再试。
- `main.go` 调用 `controller.ReleaseExpiredLiveryClaims` 时漏引 `controller` 包 → `go build ./...` 失败 `undefined: controller` [V]——编辑 `main.go` 后须跑完整编译。不要再试。
- （继承自 `.handoffs/20261205224113-handoff.md` §4，未在本交接复测均标 `[?]`）：
  - 将编辑入口直接放入 `/docs` 访客页 [X]；`PublicHeader` 无条件挂载依赖 Sidebar Context 的 `<ConfigDrawer>` [?]；`<text>` + `@font-face` WOFF2 字标与 Favicon 加载态竞争 [X]；WSL2 经 PowerShell/无 `</dev/null` 调 Chrome/Edge [?]；WSL2 长运行内核不传 `--network=host` 跑 Docker [?]；`MobileDriverDetail` 限 `latestVer`、`buildRecordBroadcastEvent` 漏查 `l.pedal_mode`、`INSERT INTO users` 漏 `nextval('user_reg_seq')`、迁移漏保旧触点、Tailwind 4 / 全局二次 gzip / `curl | head` SIGPIPE [?]。不要再试。

## 5. 已知坑
- ⚠️ **工作区遗留未提交 OSS 改动** [V]：`service/oss.go` 与 `service/oss_test.go`（已通过 `go test ./service/...`）仍在工作区未提交。
- ⚠️ **涂装真库集成测试需临时 PG 容器** [?]：跨包 `controller` 集成测试需设置本地 `TEST_DATABASE_URL` 并加 `-p 1` 串行运行；线上 `paddock-api:2.0.0-liveries7` 与多审核员并发 `1h` 认领自动回收、OSS/Garage 残片清理待长周期运行观察。
- ⚠️ **继承未闭环项 [?]**：移动端 `/docs` 抽屉与 `/docs-manage` 吸顶手感、`2.0.0` 打 tag/Release 时机、`AVATAR_SIDE = 256`、`2000` 行内存日志重启清零、双仓赛道中文名两份硬编码。

## 6. 下一步（有序）
1. 持续观察线上 `paddock-api:2.0.0-liveries7` 运行日志与多审核员并发认领 / `1h` 超时释放表现，必要时用临时本地 PG 容器重跑 `go test -p 1 ./...`。
2. 根据用户后续决定处置会前遗留的 `service/oss.go` & `service/oss_test.go`（独立提交 / 还原）及安排 `v2.0.0` Release。

## 7. 留给用户的开放问题
- 会前遗留在工作区的 [service/oss.go](service/oss.go) 与 [service/oss_test.go](service/oss_test.go) 是否需要单独提交上线或还原？
- 当前 `VERSION = 2.0.0`（线上运行 `paddock-api:2.0.0-liveries7`）何时打 `v2.0.0` tag / 发布 GitHub Release？
