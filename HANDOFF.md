# HANDOFF — 读全文再开始干活

生成时间: 2026-11-29T02:20:31+08:00 · Git HEAD: `836a841`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `836a841`（2026-11-29T02:20:31+08:00；工作切片 `90bf5a3` → 固化 `836a841`）[V]
- 漂移检查: `git rev-parse HEAD~1` 是否仍 = `836a841`——HEAD 必是本次 handoff 提交，其 parent 才是文档记录的 SHA；权威以 `git status --porcelain` 与 `git log --oneline -5` 实际输出为准
- 姊妹仓同步: `../ala-mobile-tool` 已同步升级至 `1.0.5 Beta 1 (105210)` 并更新指南/赛道榜/契约（固化提交 `4ef0fb0`）[V]
- 先读: [CLAUDE.md](CLAUDE.md)、`../ala-mobile-tool/docs/design/PADDOCK_PLAN.md`（唯一契约源）

## 1. 当前目标
修复 Paddock 2.0.0 三项业务一致性回归与文案问题（`"single"` 展示名「单踏板」、零辅助/金标判据补齐 `pedal_linear`、车手主页全服最快圈数量/排名回归全版本累加），保持 `VERSION = 2.0.0` 完成真库测试并部署上线 `paddock-api:2.0.0-gold-pedal-fix`。**已完成并线上验证。**

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片** `[90bf5a3]`：
  - `model/score.go` & `web/src/features/laps/index.tsx`：`FormatPedalLabel("single")` 与管理端踏板下拉均由「单线性」改为「单踏板」，重编生成嵌入静态产物 `web/dist`。
  - `model/score.go`、`controller/mobile_laps.go`、`controller/admin_paddock.go`、`service/bot_core.go`：`DerivedBooleans`、`ScoredBestLapsCTE`、赛道榜、`assist=zero`、`zero_assist_best` 与破纪录播报均改为 `pedal_linear && tc_off && abs_off`（`buildRecordBroadcastEvent` 补查 `l.pedal_mode`）。
  - `controller/mobile_laps.go`：`MobileDriverDetail` 将 `record_count`/`record_rank` 移出 `if latestVer != nil` 并移除 `r.version_code = $1`，恢复全版本 `records(kind='version')` 组合数累加统计。
  - `model/score_test.go` & `controller/integration_sql_test.go`：补全单元测试与 Postgres 集成回归断言。
- [V] **固化切片** `[836a841]`：更新 [CLAUDE.md](CLAUDE.md) 零辅助三要素与全版本 `record_count` 不变量；更新 [CHANGELOG.md](CHANGELOG.md) `[Unreleased]` 条目。
- [V] **生产部署（`8.134.50.222`）**：
  - 部署前 Postgres 备份：`~/paddock/backups/backup-pre-goldfix-20261129020954.dump`（2.3M）。
  - 镜像 `paddock-api:2.0.0-gold-pedal-fix`（`55.3MB` / tar.gz `14MB`）已载入；仅改 `~/paddock/.env` `PADDOCK_IMAGE`，`deploy/docker-compose.vps.yml` 与线上零 diff。
  - 公网 `/v1/health`、`api/status`、`/v1/leaderboard/points`、`/v1/leaderboard/track/0?version=200151`、`/` 均 200；抽样线上 `/v1/driver/01a06d14-e57f-7b62-8a0a-1823bd51644d` 在 `version_points=0` 下正确返回跨版本 `record_count=4, record_rank=3`。
- 工作区: 工作切片与固化切片均已 push，仅余本快照与归档待独立提交。

### 测试与构建输出（真实退出码 0）
```text
# React 前端（cd web && bun run typecheck && bun run lint && bun run build，exit 0）
tsc -b: OK | oxlint (138 files): 0 warnings, 0 errors | rsbuild build: 1.93s

# Go 后端（本地临时 docker postgres:16-alpine pg-tpl2，exit 0）
go vet ./... -> exit 0
TEST_DATABASE_URL="postgres://paddock:t@127.0.0.1:55434/paddock?sslmode=disable" go test -p 1 -count=1 -v ./...
ok  github.com/TakotsuboChen/ala-mobile-paddock/common      0.162s
ok  github.com/TakotsuboChen/ala-mobile-paddock/controller  2.042s (TestFullMobileBotAdminPostgresE2E / TestLegacySqlxUpgradeAndWebhooks / TestAdminLapBroadcastParityPostgres PASS)
ok  github.com/TakotsuboChen/ala-mobile-paddock/model       0.005s
ok  github.com/TakotsuboChen/ala-mobile-paddock/service     0.020s
```

## 3. 决策与理由
- **金标与零辅助条件对齐模块《围场指南》** [V]——将原有仅看 `tc_off && abs_off` 升级为 `pedal_linear && tc_off && abs_off`，利用 `best_laps.pedal_linear` 既有字段直接生效，使原生按键或缺失踏板历史圈不再亮金标，消除契约与文案矛盾。
- **`record_count` / `record_rank` 独立于 `latestVer` 统计** [V]——严格还原重构前 Rust `driver.rs` 行为（`records WHERE kind='version' AND user_id IS NOT NULL` 全版本组合数）。

## 4. 失败的尝试 — 不要再试
- **Go 2.0.0 重写 `MobileDriverDetail` 时将 `record_count` 放进 `if latestVer != nil` 且加 `version_code = $1`** → 导致持有历史版本纪录但 `8.1.0` 零纪录的车手主页显示 `0 / 暂无` [V]——已移除并加跨版本真库回归测试锁住。不要再试。
- **`buildRecordBroadcastEvent` 仅查 `tc/abs` 忽略 `l.pedal_mode`** → 导致 `DerivedBooleans` 启用踏板校验后管理员端破纪录金标播报恒为 `false` [V]——已补查 `l.pedal_mode`。不要再试。
- **继承死路（`.handoffs/20261129022031-handoff.md` §4）** `[?]`：`INSERT INTO users` 必须写 `nextval('user_reg_seq')`；迁移须对照旧版全部触发点与 SQL 过滤条件（见全局记忆 `migration-preserve-existing-behavior`）；以及同包测试循环引用 / Tailwind 4 / 全局 `gzip` / `curl | head` SIGPIPE 等环境约束。

## 5. 已知坑
- ⚠️ **线上管理端「单踏板」筛选/表单展示与 `pedal_mode=off` 播报实战待按需观察** `[?]`——已由本地 `rsbuild` 与真库测试 `TestAdminLapBroadcastParityPostgres` 验证 [V]，生产管理台浏览器尚未现场登录走查（依赖：登录 `https://paddock.takotsubo.cloud/sign-in` 观察）。
- ⚠️ **继承项 `[?]`**：`AVATAR_SIDE = 256` 双处硬编码（`service/avatar_migrate.go` 与 `AvatarCompress.kt`）[V]；双仓赛道中文名两份硬编码 [V]；运行日志内存环形缓冲（2000 行）重启后清零 [?]。

## 6. 下一步（有序）
1. **配合模块 `1.0.5 Beta 1` 实测反馈**：观察车手主页全版本最快圈数、带/不带线性踏板的金标显示及群播报效果。
2. **（待你决定）GitHub 发版打标**：当前运行 `VERSION = 2.0.0`（容器 `paddock-api:2.0.0-gold-pedal-fix`），待用户指示决定何时打 `v2.0.0` tag / GitHub Release。

## 7. 留给用户的开放问题
- 线上 `paddock-api:2.0.0-gold-pedal-fix` 实测车手主页全版本纪录数、排名及新金标过滤是否符合预期？
- `2.0.0` 是否需要同步在 GitHub 打 `v2.0.0` tag / 发 Release？
