# Ala Mobile Paddock（围场）

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Version](https://img.shields.io/badge/version-2.0.0-green)](CHANGELOG.md)
![Go](https://img.shields.io/badge/Go-1.26-00ADD8)
![React](https://img.shields.io/badge/React-19-61DAFB)

[F1 手游 Ala Mobile](https://github.com/TakotsuboChen/ala-mobile-tool) 的围场（Paddock）私有服后端与控制台：为同名 LSPosed 模块提供**计时赛圈速排行榜**、**账号体系**、**QQ / Telegram 群 Bot 播报**，以及一套参照 [NewAPI](https://github.com/QuantumNous/new-api) 架构重构的现代化 Web 管理控制台。

> **契约源**：[ala-mobile-tool/docs/design/PADDOCK_PLAN.md](https://github.com/TakotsuboChen/ala-mobile-tool/blob/main/docs/design/PADDOCK_PLAN.md) —— 服务端与模块端共用该设计文档（API 形状、赛道表、积分公式、调教字段），任何一侧契约变更须两边同步。

## 功能

- **模块 API（`/v1`）** —— 通行证注册（申请即设密，群内校验即建号/幂等恢复）、Argon2id 登录（token 90 天滑动）、按码重置密码、车手主页与总积分、头像上传与直连（Garage S3 / 阿里云 OSS）。
- **计时赛排行榜** —— 总榜（版本 = 独立赛季，各版本独立计分后累加）+ 赛道榜；积分公式 `round((N+1−rank)×100/N)`（第一名 100、每名次递减 100/N、虚位 0），叠加踏板/TC/ABS 辅助加成与零辅助金牌判定。
- **圈速与调教上报** —— 事务内写 `laps`、刷新 `best_laps`、`records` 与四条件 Toast；完整记录 5 维辅助与 13 项调教浮点参数。
- **QQ & Telegram Bot（`/qq/*` · `/tg/*`）** —— 共用规则引擎（触发词/条件 AND/OR/独立失败模板/快捷变量含 `{{at_me}}`）、Ed25519 / Secret 鉴权、破纪录主动播报与发送队列频控。
- **涂装市场与审核系统（`/v1/liveries/*` · `/liveries-manage`）** —— 覆盖 1950–2026 年官方 F1 赛历与虚构创作，提供 `256×256` 预览图、`1:1` PNG 自动规范化（1024/2048、`≤2MB`）、`.aliv`（AES-256-GCM）密文存储、Cloudflare R2 私有源站与 EdgeOne CDN 分域分发（审批流重叠 Core Shield 预热、后台 25-VIP 扩温与 `3 GiB` 本地热备 `?proxy=1` 兜底）、草稿编辑事务与失效保护、`1h` 限时单人认领裁决，以及用户—审核员—原作者双向反馈中心。
- **Web 管理控制台与公共文档（`/` · `/docs` · `/docs-manage` · `/sign-in` · `/dashboard`）** —— 采用 React 19 + TypeScript + Rsbuild + Tailwind CSS 4 构建，提供公开排行榜首页、访客只读层级文档中心（支持多级路径 `/docs/*`、纯文件夹展开、目录/搜索、KaTeX 公式、Mermaid 图表与页内目录）、后台所见即所得/源码双模文档编辑器与 S3/OSS 媒体资源管理、仪表盘图表、车手与调教管理、实时运行日志终端、多端 JWT+Refresh 会话页，以及纯矢量品牌 Logo/Favicon、QQ Bot、Telegram Bot、规则引擎与 OSS 迁移设置页。

## 架构

```
                    ┌─ HTTPS 443（宿主机 openresty/1Panel 反代）
                    ▼
  ┌───────── 127.0.0.1:8080 ──────────┐
  │  paddock-api 单二进制（Go 1.26）    │
  │  ├─ /v1/*       模块 API           │
  │  ├─ /qq/*,/tg/* 群 Bot Webhook     │
  │  ├─ /api/*      管理控制台 API     │
  │  └─ /*          内嵌 React SPA     │
  └──────────┬──────────────┬──────────┘
             ▼              ▼
      postgres:17      Garage (S3) / 阿里云 OSS / Cloudflare R2 + EdgeOne CDN
      用户/成绩/       头像/文档/涂装暂存热备      涂装密文与预览源站及边缘分发
      会话/配置
```

- **单二进制部署**：Go `1.26`（Gin + pgx/v5 + JWT/Refresh）编译期经 `embeds.go` 嵌入 SQL `migrations/` 与 `web/dist/` 预压缩 SPA 产物，基于 `alpine:latest` 运行，镜像体积 ~55 MB。
- **零感升级兼容**：检测历史 Rust `_sqlx_migrations` 表与现有 `admins`/`configs`/`users` 数据自动跳过已应用迁移并补充 `0014_admin_sessions_v2.sql`，兼容历史 `$argon2id$` 管理员密码与移动端全部旧接口。

## 快速开始

### Docker Compose

```bash
git clone https://github.com/TakotsuboChen/ala-mobile-paddock.git
cd ala-mobile-paddock
cp .env.example .env        # 填写 POSTGRES_PASSWORD + PADDOCK_ADMIN_PASS（仅空库首次播种使用）
docker compose up -d        # 栈内含 Caddy；若宿主机已有 openresty/1Panel 反代，使用 deploy/docker-compose.vps.yml
```

### 本地开发

```bash
# 前端（web/ 自带代理将 /api /v1 /qq /tg 转发到 127.0.0.1:8080）
cd web && bun install && bun run dev

# 后端（需本地 PostgreSQL 17）
export DATABASE_URL="postgres://paddock:testpw@127.0.0.1:5432/paddock?sslmode=disable"
export PADDOCK_ADMIN_USER=admin PADDOCK_ADMIN_PASS=devpass
go run .
```

### 校验与测试

```bash
cd web && bun run typecheck && bun run lint && bun run build
go vet ./...
TEST_DATABASE_URL="postgres://paddock:testpw@127.0.0.1:55432/paddock_test?sslmode=disable" go test -p 1 -count=1 ./...
```

## 环境变量

| 变量 | 必填 | 说明 |
|---|---|---|
| `DATABASE_URL` | ✅ | PostgreSQL 连接串 |
| `BIND_ADDR` | — | HTTP 监听地址，默认 `0.0.0.0:8080` |
| `PADDOCK_ADMIN_USER` / `PADDOCK_ADMIN_PASS` | 仅空库 | 仅在 `admins` 表为空时用于首次播种初始管理员 |
| `JWT_SECRET` | — | 管理员访问令牌签名密钥（留空则自动生成并持久化至 `configs.admin_jwt_secret`） |
| `GARAGE_ENDPOINT` / `GARAGE_KEY_ID` / `GARAGE_SECRET` | — | Garage S3 头像存储配置 |
| `HTTPS_PROXY` / `HTTP_PROXY` / `NO_PROXY` | — | Telegram 出口代理（`NO_PROXY` 须排除 `garage`/`postgres`/内网网段/`aliyuncs.com`） |

## 部署与发版

线上 VPS 资源有限，采用本地多阶段构建镜像 → 导出压缩传输 → VPS 载入：

```bash
# 1. 本地多阶段构建（先 build 前端 dist，再编静态 Go 二进制）
DOCKER_BUILDKIT=1 docker build -t paddock-api:2.0.0 -f Dockerfile .

# 2. 导出并传输到 VPS
docker save paddock-api:2.0.0 | gzip > /tmp/paddock-api-2.0.0.tar.gz
scp /tmp/paddock-api-2.0.0.tar.gz user@vps:~/
ssh user@vps 'sudo docker load < ~/paddock-api-2.0.0.tar.gz && rm -f ~/paddock-api-2.0.0.tar.gz'

# 3. 备份 Postgres 后仅更新 ~/paddock/.env 的 PADDOCK_IMAGE，再重启 app（不要修改 docker-compose.vps.yml）
ssh user@vps "sed -i 's|^PADDOCK_IMAGE=.*|PADDOCK_IMAGE=paddock-api:2.0.0|' ~/paddock/.env && cd ~/paddock && sudo docker compose -f docker-compose.vps.yml up -d app"
```

> ⚠️ **镜像 tag 只写在服务端 `.env` 的 `PADDOCK_IMAGE`**，`deploy/docker-compose.vps.yml` 通过 `${PADDOCK_IMAGE:-...}` 引用，部署时禁止直接修改 `docker-compose.vps.yml`。

版本规则：版本号以 `VERSION` 与 `constant/paddock.go`（`-ldflags` 注入）为单一事实源，可通过 `GET /v1/health` 与 `GET /api/status` 核验。变更历史见 [CHANGELOG.md](CHANGELOG.md)。

## License

[Apache-2.0](LICENSE)
