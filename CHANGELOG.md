# Changelog

本文件记录 paddock 服务端的所有显著变更。格式基于 [Keep a Changelog](https://keepachangelog.com/zh-CN/2.0.0/)，版本遵循 [Semantic Versioning](https://semver.org/lang/zh-CN/)。

## 版本约定

- 服务端语义化版本 = `VERSION` 与 `constant/paddock.go`（编译期经 `-ldflags` 注入二进制，`GET /v1/health` 与 `GET /api/status` 可核）。
- 每次发布打 git tag `v<semver>`，Docker 镜像 tag `paddock-api:<semver>`。
- 早期开发（2026-08-31 ~ 09-04）以「服务端 v1~v39」部署序号口头记录进度，**1.0.0 ≈ 线上 v39 水位**。历史文档中残留的 vNN 记法均指当时的部署批次或方案定案序号，与语义化版本无映射关系。

## [Unreleased] - 2026-12-10（随 2.0.0 上线补丁 `liveries20`，保持版本号 2.0.0）

### Added & Changed
- **涂装系统 v5：互斥编辑锁、JPG 原生编码、作者反馈闭环、累计下载与现实双时代标题后缀**（`0027_livery_v5_locks_and_notes.sql`、`0028_livery_real_era_suffix.sql`、`constant/livery.go`、`model/livery.go`、`service/livery_png.go`、`router/main.go`、`controller/{livery_locks,livery_draft_helpers,mobile_liveries,livery_feedbacks,admin_liveries,livery_v5_integration_test}.go`）：
  - **全流程编辑会话锁与审核态互斥**：新增 `/v1/liveries/locks/{acquire,release}`（90s TTL）与 `uq_livery_submissions_active_lock_key`，锁定从进入分类/编辑到提交审核出结果的并发提交/编辑冲突；新增 `livery_packs.last_update_note` 透传最近更新说明至 `/v1/liveries/downloads/check-updates` 与详情页。
  - **审核直连反馈与裁决闭环**：审核向作者直发 `source = 'moderator'` 反馈时置空 `handle_note`、路由至作者处理通道不再混入普通反馈中心提交列表并正常接收作者回复；新增「仅撤回下架（回退至 `mod_removed` 且 `skip_proof_requirement = true`）」与必填原因校验；放开下载计数 `download_count` 按总下载/更新次数累计。
  - **JPG 原生支持与双时代后缀自动联动**：支持 PNG/JPG 原生入库密封 `ALIV1`；新增 `model.SyncCanonicalRealEraTitlesTx` 及 `0028` 数据回填迁移，当同年份/大奖赛同时存在地面效应与主动空力两套官方实车涂装时自动补充 `（地效）` / `（空力）` 后缀并在撤回删除后还原。

### 2026-12-06（`liveries19`，保持版本号 2.0.0）

- **涂装系统 v4：下载流量配额、赞助证明提额、异步全网缓存上架与撤回裁决体系**（`0026_livery_v4_quota_async_claims.sql`、`service/{livery_quota,cdn_warmup,livery_crypto}.go`、`controller/{mobile_liveries,livery_feedbacks,admin_livery_storage,livery_v4_integration_test,livery_highload_stress_test}.go`、`web/src/features/{liveries/admin-liveries-page,system-settings/livery-storage}.tsx`）：
  - **月度下载流量配额与赞助永久提额**：默认 200 MB/月基础流量 + 每过审含文件涂装贡献 +20 MB/月 + 每赞助 1 元 +20 MB/月永久加成（精确到分四舍五入），按北京时间每月 1 日 00:00 重置，审核员无限流量；新增 `/v1/liveries/quota`、`/v1/liveries/sponsor-proofs`、`/v1/liveries/feedbacks/:id/proofs/:proof_id` 与管理端可调规则（`livery_monthly_base_quota_mb` / `livery_contrib_bonus_mb` / `livery_sponsor_bonus_mb_per_yuan`）。
  - **异步 `publishing` 全网 25-VIP 缓存闸门**：审批通过先进入 `publishing`（「审核通过，正在缓存」，市场隐藏）并后台运行 R2 PUT + `NationwidePublishWarmSession`（Stage 1 健康节点 L2 种子故障转移 → Stage 2 封面/预览优先队列以 10 worker / 80ms 节奏推完全国 ~25 个三网单播 VIP + `deadVIPStrikeThreshold=3` 死节点熔断 + `EnqueueLiveryPublishWarmupTargets` 异步补温）完毕后方切换 `'approved'` 上架。
  - **原创撤回重编与反馈认领/裁决完善**：新增原创作者撤回下架（`POST /v1/liveries/packs/:id/withdraw`，`save_to_draft` 自动置 `skip_proof_requirement=true`）、反馈认领互斥机制（`uq_livery_feedbacks_one_claim_per_mod` + 超时自动释放）及审核直接下架单贡献者/原创包处罚门槛。
  - 新增高并发抗死锁端到端全网压测 `TestLiveryHighLoadEndToEndNationwideSimulation` 与 `TestNationwidePublishWarmSession_HighLoadPriorityDeadVIPAndSeedFailover`。

- **涂装 Cloudflare R2 私有源站与 EdgeOne CDN 分域分发体系**（`0025_livery_r2_backend.sql`、`service/{r2,cdn_auth,cdn_warmup,livery_storage,livery_publish_sync,livery_r2_migrate}.go`、`controller/{admin_livery_storage,mobile_liveries}.go`、`web/src/features/system-settings/livery-storage.tsx`）：
  - 新增 R2 私有 S3v4 客户端、`.aliv` 独立加速域名（`livery_blob_public_base`）与 Type-A 临时鉴权（`none`/`tencent`/`aliyun`/`doge`）、管理台 `/system-settings/livery-storage` 自检与两阶段零感存量迁移。
  - 上传暂存与审核图留存本地 Garage；审批 `Approve` 开启 16 并发 Fail-Closed 直写 R2 并流水线重叠执行 `CoreShieldWarmSession` 预热代表性电信 VIP，事务提交前完成上层共享缓存预热，提交后后台 25-VIP 扩温与定期保活。
  - 保留 `DefaultMaxHotGarageMirrorBytes`（`3 GiB`）自动淘汰的本地 Garage 热备副本专供客户端 `?proxy=1` 紧急兜底，`r2` 模式主预览与下载直指 CDN、不占用 VPS 带宽；复用 OSS/Garage 连接池（`Proxy: nil`）并优化 `RenderPreview256` 单遍渲染。

- **云端涂装市场、双向反馈与审核系统**（`0018_liveries.sql`–`0024_livery_v3.sql`、`constant/livery.go`、`model/livery.go`、`service/livery_*.go`、`controller/*liveries*.go`、`web/src/features/liveries/`、`web/src/routes/_authenticated/liveries-manage.tsx`）：
  - 覆盖 1950–2026 官方 F1 赛历（含「季前涂装」）与虚构涂装创作；统一 `1:1` PNG 自动规范化（1024/2048、`≤2MB`）、`256×256` 预览图、`.aliv`（AES-256-GCM）密文存储，以及 ETag / 304 与同内容增量复用。
  - 支持草稿自动保存与编辑事务快照（`begin-edit` / `commit-edit` / `revert-edit` / `?discard=1`）、市场变更后关联草稿自动失效（`draft_expired`）、同包单活跃更新请求互斥约束，以及车队名全盘统一为「红牛二队」（保留旧名搜索别名）。
  - 提供指定审核员 `1h` 限时单人认领、后台超时自动释放、违规历史追溯与分级处罚（默认 3 天冷却 / 永久封禁），以及用户—审核员—原作者双向问题反馈中心与 `/liveries-manage` Web 管理台。
- **层级公共文档中心与后台 Markdown 编辑器**（`0015_docs.sql`–`0017_docs_hierarchy.sql`、`model/doc*.go`、`service/doc_storage.go`、`controller/docs.go`、`web/src/features/docs/`、`web/src/routes/docs/`、`web/src/routes/_authenticated/docs-manage.tsx`）：
  - 公共访客端 `/docs` 与 `/docs/*` 多级路径路由，提供纯文件夹展开、树状目录筛选、左侧抽屉移动端目录、右侧/悬浮本页目录、回顶按钮及 `.md` 导出；独立标签页标题为 `<站点名> 文档中心`。
  - 后台管理端 `/docs-manage`（与访客端完全隔离）提供 Tiptap 所见即所得与源码双模编辑（支持表格、KaTeX 数学公式、Mermaid 图表与代码高亮）、吸顶工具栏（含快捷保存）、实时大纲导航、同级排序、非空删除保护（`409`）与 S3/OSS 图床媒体管理。
- **CAMDA 纯矢量品牌字标与自适应 Favicon**（`controller/camda_logo.svg`、`controller/admin_auth.go`、`web/src/components/layout/components/camda-wordmark-logo.tsx`、`web/src/hooks/use-system-config.ts`）：以紧裁切纯 SVG `<path>` 轮廓替代原 `@font-face` `<text>` 实现并适配浅/深色模式，精简页签标题为站点品牌名，并修复加载态图标竞态覆写问题。
- **Ala Mobile 8.1.0（`200151`）与 20 条官方赛道支持**（`constant/paddock.go`、`web/src/features/{home,dashboard,laps}/`）：新增 `16–19` 四条赛道（滨海湾市街赛道、阿尔伯特公园赛道（新）、加泰罗尼亚赛道（新）、迈阿密国际赛道）并重命名旧版 `0`/`4` 赛道展示名，管理端补录版本默认切为 `200151`。

### Fixed
- **统一「单踏板」展示名**（`model/score.go`、`web/src/features/laps/index.tsx`）：将管理端与 API 中 `"single"` 的中文展示名从「单线性」修正为「单踏板」。
- **零辅助 / 金标判据同步加入线性踏板条件**（`model/score.go`、`controller/mobile_laps.go`、`controller/admin_paddock.go`、`service/bot_core.go`）：`DerivedBooleans`、`ScoredBestLapsCTE`、赛道榜、`assist=zero` 筛选、仪表盘统计与破纪录金标播报均对齐为 `pedal_linear && tc_off && abs_off`（与模块端《围场指南》v5 一致）。
- **修复车手主页全服最快圈数量与排名仅算当前版本的回归**（`controller/mobile_laps.go`）：`record_count` 与 `record_rank` 移出 `latestVer` 分支并取消 `version_code` 过滤，回归为全版本 `records(kind='version')` 累加统计。
- **恢复管理端成绩增改删的破纪录播报**（`service/bot_core.go`、`controller/admin_paddock.go`）：补齐 `POST /api/paddock/laps`、`PUT /api/paddock/laps/:id`、`DELETE /api/paddock/laps/:id` 的 `BroadcastLapChange` / `BroadcastLapChangeIfChanged` 触发链路（与 2.0.0 前 Rust 行为一致），并新增真实 PostgreSQL 集成测试 `TestAdminLapBroadcastParityPostgres` 覆盖 QQ / Telegram 双端出站。

## [2.0.0] - 2026-11-27

全栈重构版：参照 NewAPI 架构将 Paddock 服务端与管理控制台重写为 **Go 1.26 + React 19 + TypeScript + Rsbuild + Tailwind CSS 4**，在保持移动端 `/v1/*` 契约、Bot Webhook 与既有 PostgreSQL 数据 100% 兼容的前提下实现零感升级。

### Added
- **Go 1.26 后端架构**（`constant/`、`common/`、`dto/`、`model/`、`service/`、`middleware/`、`controller/`、`router/`）：Gin + `pgx/v5` 连接池 + 嵌入式 SQL 迁移 + 内嵌预压缩 React SPA（`embeds.go`）。
- **NewAPI 风格多端安全会话**（`0014_admin_sessions_v2.sql`）：15 分钟 HS256 JWT 访问令牌 + `HttpOnly` 轮换 Refresh Cookie（`paddock_refresh_token`）+ `admin_auth_sessions` 多设备管理与单端/全端吊销。
- **React 19 控制台**：公开排行榜首页、`/sign-in` 登录页（兼顾 `/admin*` 遗留路由跳转）、Recharts 仪表盘概览、车手与圈速/辅助/13 项调教管理、业务事件 + 2000 行实时运行日志终端、个人资料与安全页、站点/QQ/Telegram/规则引擎（元数据驱动）/OSS 迁移进度系统设置。
- **旧库零感迁移引擎**（`model/migrate.go`）：自动识别历史 Rust `_sqlx_migrations` 记录跳过 `0001`–`0013` 并执行 `0014`，兼容现有 `$argon2id$` 管理员密码与自定义 `configs.bot_message_rules`。

### Changed
- **多阶段容器构建**（`Dockerfile`）：Stage 1 `oven/bun:1-alpine` 构建前端 → Stage 2 `golang:1.26-alpine` 编译无 CGO 静态二进制 → Stage 3 `alpine:latest` 最小运行镜像（约 55.3 MB）。
- 移除旧版 Rust / Cargo / askama SSR 代码与依赖（`Cargo.toml`、`paddock-api/`）。

## [1.0.1-post] - 2026-09-12 ~ 11-18（Rust 版后期增量）

### Added
- bot 内置动作 **`query_username`（查询用户名）**：群内发「查询用户名」严格匹配 → 按发言者群身份反查账号回复用户名（单聊引导回群）；预设规则 `preset-query-name`；模块端围场页新增「忘记用户名？」弹窗
- `qq_bot::action_metas()` —— 内置动作元数据（触发语义/匹配方式/失败字段/内置默认文案）**单一事实源**，经管理端设置页整表注入前端渲染，前端不再维护镜像

### Fixed
- **普通回复身份依赖兜底**：模板含 `{{paddock_name}}/{{paddock_id}}/{{at_me}}` 而发言者账号查不到时，改走 `no_user_template`（未注册）/`no_identity_template`（无群身份），不再把空串渲染进模板（旧行为回「用户名是「」」）
- 管理端动作选择器**静默发起**：切动作时动作值未写回 `_editingRule`，`onOk` 读的是 select 现值而非编辑中对象，导致动作切换可能不落库
- 管理端播报规则 `action` 脏值：旧前端无条件写入 `action:'reply'`，播报规则展示成「播报 · 普通回复」；保存侧归零 + `load_rules` 一次修复
- `load_rules` 播报文案迁移改用 **id 查预设**（原按下标 `preset_rules()[2]/[3]`，preset 追加条目后下标漂移会取错模板）

### Changed
- 管理端规则编辑器去镜像化：`ACTIONS`/`FAIL_FIELDS`/`PRESET_FAIL`/`isActionRule`/`keywordHint` 全部由 `ACTIONS_META` 派生；动作下拉附语义说明、触发词附按 `match_mode` 差异化的提示文案
- 失败字段键改为 x-template 通用清空（按动作元数据全表遍历），避免切动作残留旧字段
- bot 失败文案内置默认统一以 `action_metas()` 为准（`fail_default`），用户 2026-09-12 在管理端编辑的版本已设为默认基线

## [1.0.1] - 2026-09-05

### Fixed
- 积分公式 off-by-one：v39 实现为 `round((N−rank)×100/N)`，与定案例句「2 人 → 100/50/虚位0」矛盾（2 人榜给出 50/0，全体偏低 100/N）。修正为 `round((N+1−rank)×100/N)`（第一名 100、每名次递减 100/N、虚位 0、N=1 自然 100）。契约源 PADDOCK_PLAN.md 同步为 v40 定案。已入库历史成绩的展示积分随重算自动修正（best_laps 明细不动）

## [1.0.0] - 2026-09-04

服务端首个语义化版本发布，功能水位 = 部署批次 v39（8.0.6 全面适配）。

### Added
- 模块 API（`/v1`）：通行证注册（申请即设密，bot 校验幂等恢复）、登录（Argon2id + 90 天滑动 token）、按码重置密码、`/v1/me`（个人资料 + 计时赛总积分）、头像上传/查询（手写 S3 SigV4，404 → 302 客户端占位图降级）
- 计时赛排行榜：总榜（版本=独立赛季，各版本独立计分后累加）+ 赛道榜，积分公式 `round((N−rank)×100/N)`（第一名 100、每名次递减 100/N、N=1 给 100），SQL CTE 实现
- 圈速上报 `/v1/laps`：事务内写 laps 留档 → upsert best_laps → Toast 四条件判定 → 更新 records
- QQ 官方开放平台 webhook bot：Ed25519 验签 + op=13 回调验证、消息规则引擎（JSON 规则 + AND/OR 条件 + 每类失败独立文案，用户数据永不回落预设）、注册/重置流、破纪录主动播报（总榜/版本榜分立）、播报群自动登记 + 群名三层优先级、发送队列串行 + 被动窗频控
- Web 管理端（askama SSR）：登录/用户/成绩/日志/设置五页 + 16 个 JSON 端点，页内写操作全 fetch 化；成绩四筛选 + 输入跳页 + 补录可选游戏版本；双日志视图（业务事件筛选 + 运行日志终端风游标轮询）
- 完整日志系统：业务事件 app_logs 表（90 天保留，fire-and-forget 与事务内双路径）+ 运行日志内存环形缓冲 2000 行（tracing MakeWriter 双写）
- 双日志之外的三容器部署：app + postgres 17 + garage (S3)，musl 静态单二进制（opt-level=z + LTO），2GB 内存 VPS 友好

### Changed
- 8.0.6 (200150) 全面适配：`version_display` 映射、管理端补录版本下拉、排行榜版本筛选与版本键
- 成绩页筛选改造：赛道 + 版本 + 空串 `empty_str_as_none` 修复 400
- 规则防覆盖：`load_rules` key 存在即用户数据永不回落预设；`save_rules` 覆盖审计记改前后 diff
- 注册流 v3：幂等恢复 + 建号时发车手号（最小空缺分配）
- bot 指令防误触发：重置口令严格匹配、裸关键词静默

## [0.x] — 2026-08-31 ~ 09-04（部署批次 v1 ~ v38）

早期快速迭代期，未采用语义化版本。关键里程碑（按部署批次）：
- v1：三容器上线（app/postgres/garage，openresty 反代 443）
- v2：管理端 SSR 首版（登录/代绑 openid/用户列表/成绩删除重算）
- v13~v28：管理端 v2 重做（fetch JSON 化）、消息规则引擎、双日志系统、头像后端（手写 SigV4）、`GET /v1/me`
- v29~v31：运行日志终端风视图（环形缓冲 + 游标轮询）
- v33~v35：注册流 v3、车手号最小空缺分配、成绩页三组筛选、bot 指令防误触发
- v36~v39：8.0.6 适配、成绩页四筛选 + 跳页、积分 v39 线性递减 + 版本独立赛季、规则防覆盖
