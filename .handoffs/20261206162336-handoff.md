# HANDOFF — 读全文再开始干活

生成时间: 2026-12-06T04:32:37+08:00 · Git HEAD（参考最近提交）: `063c763`
信任规则: [V] = 交接时已用命令验证；[?] = 仅记忆未复核，当线索对待；[X] = 已证伪，别用。

## 0. 复核（下一会话先做）
- 锚点: `main` 最近提交参考 `063c763`（工作切片 `b506a20` → `9e13ecd` → 固化切片 `063c763`；上一归档 `.handoffs/20261206043237-handoff.md`；联动模块仓 `../ala-mobile-tool` `4c66a90` → `783a521`）[V]
- 漂移检查: `git rev-parse --short HEAD~1` 是否仍 = `063c763`——以 `git status --porcelain` 与 `git log --oneline -5` 实际输出为准
- 待重探的 [?]: 见 §4 与 §5
- 先读: [CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、`../ala-mobile-tool/docs/design/LIVERY_CDN_RESEARCH.md`

## 1. 当前目标
在 `VERSION = 2.0.0` 下完成涂装存储与 CDN 分发改造并上线 **`paddock-api:2.0.0-liveries16`**：交付 Cloudflare R2 私有源站客户端（`0025_livery_r2_backend.sql`）、`.aliv` 独立域与 Type-A URL 鉴权、后台 `/system-settings/livery-storage` 全链路自检与两阶段存量迁移、暂存留本地 Garage + 审批 `16` 并发 Fail-Closed 写 R2 并流水线重叠 `CoreShieldWarmSession` 预热、后台 25-VIP 扩温保活及 `3 GiB` 有界 `?proxy=1` 应急热备；真库集成测试与线上 `t=0s` 跨运营商压测全量通过。

## 2. 已验证状态 — 工作实际停在哪
- [V] **工作切片 1** `b506a20`（`service/oss.go`、`service/oss_test.go`：收纳历史 OSS V4 canonical 签名修复、对齐 Garage 默认 `avatars`/`paddock`，并引入直连复用连接池 `newPooledStorageHTTPClient`）已推送 `origin/main`。
- [V] **工作切片 2** `9e13ecd`（`migrations/0025_livery_r2_backend.sql`、`service/{r2,cdn_auth,cdn_warmup,livery_storage,livery_publish_sync,livery_r2_migrate,doc_storage,livery_crypto}.go`、`controller/{admin_livery_storage,admin_liveries,mobile_liveries}.go`、`controller/livery_r2_integration_test.go`、`main.go`、`router/main.go`、`web/...`）已推送 `origin/main`。
- [V] **固化切片** `063c763`（[CLAUDE.md](CLAUDE.md)、[CHANGELOG.md](CHANGELOG.md)、[README.md](README.md)）已推送 `origin/main`。
- [V] **线上部署与压测验收（`paddock.takotsubo.cloud`）**：运行 `paddock-api:2.0.0-liveries16`（`.env` `PADDOCK_IMAGE` 已切，未改 compose），`/v1/health` 返回 `{"status":"ok","version":"2.0.0"}`；`t=0s` 跨三网压测通过，测完已清理临时压测套装/R2 与 Garage 试件/账号/日志，库内保留 `11|r2` 涂装、`4` 套装、`371` 用户、`1` 管理员。
- **工作区**：除待随交接提交的 `.handoffs/20261206043237-handoff.md` 与本 `HANDOFF.md` 外完全干净。

### 测试与构建输出（代码定稿后运行，exit 0）
```text
$ go vet ./... && TEST_DATABASE_URL="postgres://postgres:testpw@127.0.0.1:55432/paddock_test?sslmode=disable" go test -p 1 -count=1 ./...
ok  github.com/TakotsuboChen/ala-mobile-paddock            0.006s
ok  github.com/TakotsuboChen/ala-mobile-paddock/common     0.143s
ok  github.com/TakotsuboChen/ala-mobile-paddock/controller 7.172s
ok  github.com/TakotsuboChen/ala-mobile-paddock/model      0.005s
ok  github.com/TakotsuboChen/ala-mobile-paddock/service    5.254s

$ cd web && bun run typecheck && bun run lint && bun run build
tsc -b + oxlint + rsbuild build -> exit 0 (dist total 10350.7 kB)
```

## 3. 决策与理由
- **`r2` 模式永久直发 CDN + `Approve` 重叠预热 EdgeOne Core Shield + `3 GiB` 有界本地热备** [V] —— `CoreShieldWarmSession` 与 `16` 并发 R2 PUT 重叠执行（事务可见前拉透 1–2 个代表性电信 VIP 共享上层缓存），避免上架首发下载流量挤压 VPS；`PruneGarageHotMirrorIfNeeded` 以 `DefaultMaxHotGarageMirrorBytes`（`3 GiB`）自动淘汰最旧副本，仅服务客户端 `?proxy=1` 断流逃生。
- **`service/r2.go` 独立直连 `http.Transport` 并支持后台 Proxy 热切** [V] —— 与容器内访问 Telegram 的全局 `HTTPS_PROXY` 彻底解耦，实测广州直连 16 并发 PUT R2 稳定达 `8.23 MiB/s`。

## 4. 失败的尝试 — 不要再试
- 审核上架先写入本地 `'garage'` 再通过 `MarkCDNKeysWarmingPending` 在预热前屏蔽 `cdn_url` → 一旦刚上架出现集中下载会把 ~54 Mbps VPS 出口打满 [X]——已删除该策略与旧 catchup 异步入库，改回同步 Fail-Closed 写 R2 + 重叠 Core Shield 预热。不要再试。
- （继承自 `.handoffs/20261206043237-handoff.md` §4，未在本会话复测均标 `[?]`，已证伪维持 `[X]`）：
  - `LEFT JOIN` 上裸写 `FOR UPDATE`（须 `OF <主表别名>`）[?]；`main.go` 漏引 `controller` [?]；编辑入口塞进 `/docs` [X]；`PublicHeader` 无条件挂 `<ConfigDrawer>` [?]；`<text>` + WOFF2 字标 [X]；WSL2 Docker 不传 `--network=host` [V]（本会话亦继续以 `--network=host` 跑 PG 测试/build 通过）；`MobileDriverDetail` 限 `latestVer`、`INSERT users` 漏 `user_reg_seq`、全局二次 gzip、`curl | head` SIGPIPE [?]。不要再试。

## 5. 已知坑
- ⚠️ **EdgeOne 免费版长期负载与 `3 GiB` Garage 热备自动裁剪阈值待长周期观察** [?]：`PruneGarageHotMirrorIfNeeded` 已编入 30m 定时协程与每次 `Approve` 后异步巡检，待生产流量增长至跨过 `3 GiB` 后观察淘汰日志与磁盘空间；EdgeOne 免费版风控阈值亦需长期观测。
- ⚠️ **继承未闭环项 [?]**：真实 PostgreSQL `controller` 集成测试仍须带本地 `TEST_DATABASE_URL` 且 `-p 1` 串行运行；移动端 `/docs` 抽屉与 `/docs-manage` 吸顶手感、`2.0.0` 打 tag/Release 时机、`AVATAR_SIDE = 256`、`2000` 行内存日志重启清零、双仓赛道中文名两份硬编码。

## 6. 下一步（有序）
1. 持续观察线上 `paddock-api:2.0.0-liveries16` 容器日志（`[approve]`、`[cdn-warmup]`、`[cdn-keepwarm]` 2h/4h 保活与 Garage 磁盘占用）。
2. 若后续需要接入备用商业 CDN 域名，在 Web 管理台 `/system-settings/livery-storage` 配置备用域、CDN 鉴权方式并用内置「全链路探针自检」校验后 5 秒切换。
3. 待用户拍板 `v2.0.0` 正式发版时，统一整理 Tag / GitHub Release。

## 7. 留给用户的开放问题
- 当前 `VERSION = 2.0.0`（线上运行 `paddock-api:2.0.0-liveries16`）何时打 `v2.0.0` tag / 发布 GitHub Release？
- 是否需要为管理台预设并测通一个备用冷备 CDN 域名（`livery_blob_public_base` / `livery_public_base` 热切用）？
