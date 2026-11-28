# HANDOFF — 读全文再开始干活

生成时间: 2026-11-29T01:50:30+08:00 · 最近提交: `7882eef`（工作切片 `a174725`、`f6730fd` → 固化切片 `7882eef`）
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点参考: `main` 最近提交 `7882eef`（`ala-mobile-paddock`，紧跟 `a174725` + `f6730fd`）[V]
- 漂移检查: 运行 `git status --porcelain`、`git log --oneline -5` 与 `git rev-parse HEAD~1` 比对是否仍为 `7882eef`（不一致以 git 实际输出为准）
- 姊妹仓同步: `../ala-mobile-tool` 已同步完成 `8.1.0 (200151)` 适配（最近提交 `7d77d73`，并将同步生成交接提交）[V]
- 先读: [CLAUDE.md](CLAUDE.md) + `../ala-mobile-tool/docs/design/PADDOCK_PLAN.md`（契约源）

## 1. 当前目标
**Paddock 适配 Ala Mobile 8.1.0（`200151`）+ 20 条官方赛道 + 恢复管理端增改删成绩播报**：保持 `VERSION = 2.0.0`，完成后端、React 控制台与真库集成测试并部署上线 `paddock-api:2.0.0-ala810-bcast`；用户实测「测试新赛道记录正常」。**已完成并线上验证**。

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片 1（8.1.0 + 20 赛道）** `[a174725]`：`constant/paddock.go` 新增 `200151 -> 8.1.0` 与 `TrackCount = 20`（`16–19` 四条 DLC 赛道，并将 `0`/`4` 改为「（旧）」）；`controller/mobile_laps.go` 移除硬编码注释；`web/src/features/{home,dashboard,laps}/` 更新总赛道数 20、图表短标签与默认补录版本 `200151`。
- [V] **工作切片 2（恢复管理端成绩播报）** `[f6730fd]`：`service/bot_core.go` 新增 `SnapshotDimRecordsTx`、`BroadcastLapChange`、`BroadcastLapChangeIfChanged` 与 `WaitBroadcasts`/`DrainBroadcastQueues`；`controller/admin_paddock.go` 在 `ApiAdminLapCreate`/`ApiAdminLapUpdate`/`ApiAdminLapDelete` 提交后按重构前 Rust 语义（`alltime > version`、并列防误播、删除仅变化且有递补时播报）触发 `BroadcastRecordAsync`；`controller/integration_sql_test.go` 新增 `TestAdminLapBroadcastParityPostgres` 覆盖 QQ/TG 双端。
- [V] **固化切片** `[7882eef]`：[CLAUDE.md](CLAUDE.md) 新增四挂点播报不变量与迁移测试要求；[CHANGELOG.md](CHANGELOG.md) 增补 `[Unreleased] - 2026-11-29` 条目。
- [V] **生产部署（`8.134.50.222`）**：Postgres 备份 `~/paddock/backups/backup-pre-bcast-20261129013815.dump`（`2.3M`，另有 `backup-pre-810-20261129011626.dump`）；镜像 `paddock-api:2.0.0-ala810-bcast`（`55.3MB`）；仅更新 `.env` `PADDOCK_IMAGE`，`deploy/docker-compose.vps.yml` 与线上 `diff` 完全一致；`https://paddock.takotsubo.cloud` `/v1/health`(`2.0.0`)、`/api/status`、`/v1/leaderboard/points`、`/` 均 200；用户实测新赛道记录与播报正常。
- 工作区: 仅余待提交的 `HANDOFF.md` 与 `.handoffs/20261129015015-handoff.md`。

### 测试与构建输出（真实退出码 0）
```text
# Go 后端（本地临时 docker postgres:16-alpine，exit 0）
TEST_DATABASE_URL="postgres://paddock:paddock@127.0.0.1:15433/paddock_test?sslmode=disable" go test -count=1 -v -p 1 ./...
ok  github.com/TakotsuboChen/ala-mobile-paddock/common      0.160s
ok  github.com/TakotsuboChen/ala-mobile-paddock/controller  2.172s (TestFullMobileBotAdminPostgresE2E / TestLegacySqlxUpgradeAndWebhooks / TestAdminLapBroadcastParityPostgres PASS)
ok  github.com/TakotsuboChen/ala-mobile-paddock/model       0.005s
ok  github.com/TakotsuboChen/ala-mobile-paddock/service     0.018s

# React 前端（cd web && bun run typecheck && bun run lint && bun run build，exit 0）
tsc -b: OK | oxlint (138 files): 0 warnings, 0 errors | rsbuild build: 1.84s (2235.3 kB -> 805.3 kB gzip)
```

## 3. 决策与理由
- **管理端播报与 Rust 原版行为严格对齐** [V]——`ApiAdminLapCreate`/`ApiAdminLapUpdate` 走 `BroadcastLapChange`（匹配 `cur.LapMs == targetMs` 且 `UserID` 防并列误播，保留 `AutoHiddenSQLExpr` 解除屏蔽自动播报 + 金标判据），`ApiAdminLapDelete` 走 `BroadcastLapChangeIfChanged`（删非纪录圈或删空赛道静默），`ApiAdminUserDelete` 沿用原版不播报；否决仅从前端硬触发播报，避免绕过事务后真实 `records` 状态。
- **跨语言迁移/重写强制逐挂点对齐** [V]——教训：2.0.0 Rust→Go 时遗漏管理端三处播报呼叫引发线上回归，经验已固化到 [CLAUDE.md](CLAUDE.md) 及全局记忆 `migration-preserve-existing-behavior`。

## 4. 失败的尝试 — 不要再试
- `TestAdminLapBroadcastParityPostgres` 初次直接 `INSERT INTO users (...)` 未写 `reg_seq` → Postgres `SQLSTATE 23502`（`reg_seq` 无表级 `DEFAULT`）[V]——须显式传入 `nextval('user_reg_seq')`。不要省略 `reg_seq`。
- `2.0.0` Rust→Go 迁移仅将 `BroadcastRecordAsync` 接入 `MobileLapsPost`，遗漏 `admin_paddock.go` 增/改/删三入口 [V]——任何重构禁止漏接既有副作用触发源。
- 继承 `[?]`（来自 `.handoffs/20261129015015-handoff.md`）：同包 `package controller` 测试引 `router` 报 import cycle；Tailwind 4 `@import 'shadcn/tailwind.css'` 缺模块；全局 `gzip.Gzip` 与预压缩 SPA 二次压缩；`set -euo pipefail` 下 `curl | head` 报 SIGPIPE 23、`ssh bash -s` heredoc 内插 `docker exec -i` 吞输入；旧 compose `sed` / `scp root` / `psql -v`。

## 5. 已知坑
- ⚠️ **线上管理台浏览器表单与 Bot 文本指令（`查询用户名` / `重置密码`）全链路待观察** `[?]`——新赛道记录与播报已于 2026-11-29 经用户实机反馈正常，管理端后台其余操作与群文本指令仍依赖本地 e2e 测试及按需现场观察。
- ⚠️ **继承项 `[?]`**：`AVATAR_SIDE = 256` 双处硬编码（`service/avatar_migrate.go` 与 `AvatarCompress.kt`）；双仓赛道名两份硬编码（已同步扩展至 20 条）；运行日志内存环形缓冲（2000 行）重启后清零。

## 6. 下一步（有序）
1. **继续按需观察线上播报与日志**：确认管理端手动补录、编辑、删除三类操作在 QQ 群与 Telegram 群的实机模板/金标/`{{at_me}}` 渲染符合预期。
2. **版本决策（待用户定夺）**：当前服务端以 `VERSION = 2.0.0`（容器 `paddock-api:2.0.0-ala810-bcast`）运行；后续发版时由用户决定是否升版号并打 GitHub git tag / Release。

## 7. 留给用户的开放问题
- 管理端手动新增/编辑/删除成绩触发的 QQ / Telegram 播报格式与金标行为是否完全符合预期？
- `2.0.0` 是否需要同步在 GitHub 打 tag / 发 Release，或待模块侧 `1.0.5` 一并处理？
