# 仓库指南

## 项目概述

**OmniGate** 是用 Go 编写的 OpenAI 兼容 AI 网关。它将多个模型提供商聚合为统一端点，提供加权负载均衡、模型内密钥权重、熔断保护和多维统计。打包为单个约 34MB 的静态二进制文件，内嵌 React 18 管理界面，默认 SQLite 存储（可配 MySQL/Postgres 共享库），零外部依赖。

**核心定位**：本地优先的模型代理，面向需要跨多个 LLM 提供商（智谱、OpenAI 兼容端点、Anthropic）路由请求的开发者，具备自动故障转移、密钥管理和隐私默认的请求日志。

**分发方式**：发布到 npm 为 `@cloudomni/omnigate`（封装平台二进制）；也提供独立的 GitHub releases 跨平台 tarball。

---

## 架构与数据流

### 高层结构

```
客户端(任意 OpenAI SDK) → OmniGate 代理 → 提供商选择 → 上游 API
                              ↓
                         SQLite 存储 ← 管理 REST API ← React UI
```

**第一级 HTTP 路由**：
- `/v1/*` — 模型调用
- `/api/*` — 管理台前端请求后端
- `/portal/*` — 虚拟密钥持有者的只读门户（`/portal/api/*` 用密钥鉴权；`/portal/*` 复用同一份内嵌前端）
- `/manage/*` — 管理台页面（`GET /` 302 到 `/manage/`）

**三级路由**：
1. **逻辑路由**（如 `glm`）→ 加权选择物理模型；`provider/model`（仅第一个 `/`）在路由未命中时直达对应物理模型
2. **物理模型** → 模型内绑定密钥按权重分配（等权轮询）
3. **熔断器**在选择前过滤不可用的模型/密钥

### 核心模块

| 模块 | 路径 | 职责 |
|--------|------|----------------|
| **Proxy** | `internal/proxy/` | `/v1/*` 处理器、SSE 流式传输、协议适配器（OpenAI/Anthropic/Responses）、重试逻辑 |
| **Router** | `internal/router/` | 加权模型选择、密钥权重/轮询游标、会话亲和、基于快照的路由 |
| **Breaker** | `internal/breaker/` | 熔断器状态机（模型级 30s→1m→3m 阶梯，密钥级 401/403/429 处理）|
| **Store** | `internal/store/` | GORM 模型、迁移、多后端访问：SQLite（`modernc.org/sqlite` 纯 Go 无 CGO）/ MySQL / Postgres；方言差异收口在 `dialect.go`（`Dialect`）|
| **InitSQL** | `internal/store/initsql.go` | 启动层初始化 SQL：按方言切分语句（引号/注释/`$$` 函数体感知）、逐条执行、失败中止启动 |
| **Config** | `internal/config/` | 两层配置：启动层（YAML）+ 运行层（SQLite，`atomic.Pointer` 热更新）|
| **Notify** | `internal/notify/` | 软配额告警 + 站内通知中心：Webhook/IM 报文适配（飞书/钉钉/企业微信/Slack）、周期扫描（配额档位 + 模型健康）、站内通知渲染 |
| **Update** | `internal/update/` | 版本自检与自更新：查询 GitHub 最新 Release（API + 302 双通道）、semver 比较、下载归档校验 sha256 后原地替换可执行文件（npm 安装则走 npm 全局升级）、后台模式重启助手 |
| **API** | `internal/api/` | 管理 REST（实体 CRUD、统计聚合、健康检查、版本与更新）、鉴权中间件 |
| **Portal** | `internal/api/portal.go` + `web/src/portal/` | 虚拟密钥只读门户：密钥自身信息、模型广场（可调用的路由与模型，含加权价格与用量）、MCP 页（可调用的 MCP 路由与工具清单）、按密钥限定的用量统计与请求日志 |

### 数据流

**请求路径**：
1. 客户端 → `/v1/chat/completions`，逻辑 `model="glm"` 或直达 `model="zhipu/glm-4.6"`
2. `proxy.Handler` 加载配置快照（`atomic.Pointer`）
3. `router.Selector.Pick()` → 加权模型 + 模型内密钥按权重分配（直达路径只有一个目标；失败重试按模型 hop 耗尽密钥后再换模型）
4. 适配器将请求转换为上游协议（OpenAI/Anthropic/Responses）
5. 使用提供商专用 `http.Client` 转发（每提供商缓存，支持代理）
6. SSE 流式或完整响应 → 客户端
7. `breaker.Recorder` 更新熔断器状态
8. 统计写入 `request_log` + `request_attempt` 表

**配置热更新**：
- 管理 UI → REST API → SQLite `app_config` 表 → 发出事件 → `config.RuntimeManager.NotifyUpdate()` → 所有处理器原子交换快照

---

## 关键目录

```
cmd/omnigate/          # 入口：flag 解析、守护进程模式（Unix/Windows）、信号处理
internal/
  ├── api/             # 管理 REST + 代理 HTTP 处理器、CORS、鉴权中间件
  ├── breaker/         # 熔断器状态机（模型 + 密钥级别）
  ├── config/          # 启动层（YAML）+ 运行层配置（SQLite 快照）
  ├── proxy/           # 核心转发：协议适配器、SSE、重试、费用计算
  ├── router/          # 两级选择：模型加权 + 密钥权重/轮询、亲和缓存
  ├── store/           # GORM 模型（Provider、Model、ApiKey、Route、RequestLog 等）
  └── webui/           # go:embed 封装 React 构建产物
web/                   # React 18 + Ant Design 5 + ECharts 前端
  ├── src/
  │   ├── pages/       # 管理台：Dashboard、Stats、Routes、Models、Keys、Logs、Settings
  │   ├── portal/      # 只读门户：PortalApp 外壳 + Login/Dashboard/Models/Mcp/Logs + PlazaCard
  │   ├── components/  # StatusTag、Chart、ModelTestModal、NotifyChannelsPanel、NotificationBell、UpdateChecker
  │   └── utils/       # format.ts（数字、费用、计数）、storage.ts（localStorage 容错封装）
  └── vite.config.ts   # 构建到 internal/webui/dist/，代理 /api、/v1 到 :27777
docs/                  # 文档站源（同步到 cludix-doc/docs/projects/omnigate）
  ├── index.md         # 项目总览
  ├── getting-started/ # 安装、五分钟上手、接入客户端
  ├── guide/           # 配置中心、路由、虚拟密钥、调用、门户
  ├── operations/      # 部署、数据库、自启、更新、通知、排障
  ├── design/          # 架构、数据模型、熔断、协议转换
  ├── development/     # 本地开发、测试、发布、调试
  ├── reference/       # CLI、环境变量、配置、HTTP API、术语
  └── images/
publish/cludix-doc/    # 文档站侧边栏源（CI 一起同步）
scripts/sync-docs.sh   # 本地同步/预览文档站
npm/                   # npm 封装包，平台专用 postinstall
```

---

## 文档站同步

`docs/` 是文档站 cludix-doc 的唯一来源。同步方向是 **OmniGate → cludix-doc**：

```text
docs/**                                          -> cludix-doc/docs/projects/omnigate/**
publish/cludix-doc/sidebars/projects/omnigate.ts -> cludix-doc/sidebars/projects/omnigate.ts
```

- CI：`.github/workflows/sync-docs.yml`，`main` 上 `docs/**` 或 `publish/cludix-doc/**` 变化时触发，用 `CLUDIX_DOCS_TOKEN` 推送到 cludix-doc 的 `master`
- 本地：`./scripts/sync-docs.sh`；`--dry-run` 预览，`--build` 同步后跑 `check-doc-tags` + `build`
- 目标目录是覆盖式同步，**不要在 cludix-doc 里直接改 `docs/projects/omnigate/` 或那份侧边栏**
- 新增、改名、移动、删除文档后，同步修改 `publish/cludix-doc/sidebars/projects/omnigate.ts`
- 每篇文档必须有 frontmatter（`title`、`date`、`tags`），tag 从 cludix-doc 的 `allowed-tags.json` 白名单里选
- 内链用相对路径、不带 `.md`；图片用相对路径（例如 `./images/banner.png`）
- 文档会公开部署：不要写入密钥、内部地址或未定稿的敏感决策

前端导航入口（`docusaurus.config.ts`、`DocsSection`）与 cludix-doc 仓库同属站点侧，文档路径不变时不需要改。

---

## 开发命令

### 前置要求

- **Go 1.27+**（使用 Go 1.27 特性；`go.mod` 声明 `go 1.27.0`）
- **Node 18+**（仅用于 web 构建）
- **无配置的 linter**（不存在 golangci-lint；依赖 `go vet`）

### 构建

```bash
# 完整构建（后端 + 内嵌前端）
go build -o omnigate ./cmd/omnigate

# 仅后端（复用已有 web/dist）
go build -o omnigate ./cmd/omnigate

# 仅前端（输出到 internal/webui/dist/）
cd web && npm ci && npm run build
```

### 开发模式

```bash
# 热重载：后端 :27777 + Vite 开发服务器 :27778（与用户实例隔离，见下）
./start.sh

# 生产模式：后端 :17777 内嵌前端
./start.sh --prod
```

**`start.sh` 行为**：
- 构建后端，启动在 `:27777`（dev 端口与用户实例的 `:17777` 分开，可同时运行）
- 启动 Vite 开发服务器在 `:27778`，管理台在 `/manage`，代理后端 `/api` 和 `/v1`
- 两者日志输出到 `logs/backend.log` 和 `logs/frontend.log`
- `Ctrl+C` 杀死整个进程树
- 使用本地 `./data/omnigate.db` 和 `./config.yaml`
- **dev 实例完全独立**：数据库在仓库内 `data/`（已 gitignore），`--host`/`--port` 固定 dev 端口，PID 文件随数据库落在 `data/omnigate.pid`，不读 `~/.omnigate/` 下的任何状态
- 操作 dev 实例：`./omnigate stop --db ./data/omnigate.db`、`./omnigate restart --db ./data/omnigate.db`、`./omnigate status --db ./data/omnigate.db`

### 测试

```bash
# 运行所有测试
go test ./...

# 特定包
go test ./internal/router

# 带覆盖率
go test -cover ./...
```

**测试模式**：
- 表驱动测试配合 `t.Run(name, func(t *testing.T))`
- 辅助函数 `t.TempDir()` 为每个测试创建 SQLite 数据库
- `httptest.NewServer()` 模拟上游提供商
- 种子函数返回 fixture ID：`seed(t, st) (routeName string)`

### Lint / 格式化

**无配置的 linter**。使用内置 Go 工具：

```bash
go fmt ./...
go vet ./...
```

### 本地运行

```bash
# 前台模式（日志到 stdout，Ctrl+C 停止）
./omnigate start --foreground

# 后台守护进程（默认）
./omnigate start
./omnigate status
./omnigate stop
./omnigate restart          # 先停止再用相同参数启动（旧 PID 交给 start --wait-pid 等端口释放）

# 检查并更新到最新版本（--check 只看不装；更新后需重启服务）
./omnigate update
./omnigate update --check

# 自定义 config/db/log 路径
./omnigate start --config ./my-config.yaml --db ./data/test.db --log stdout
```

**默认路径**：`~/.omnigate/`（首次运行自动创建）
- `omnigate.db` – SQLite 数据库
- `config.yaml` – 启动层配置（监听地址、管理鉴权）
- `omnigate.log` – 结构化日志（slog）
- `omnigate.pid` – 守护进程 PID 文件

---

## 代码约定与常见模式

### 语言与格式化

- **Go 1.27** 标准库风格
- 4 空格制表符（Go 默认）
- import 分组：stdlib → 第三方 → internal
- **错误处理**：显式 `if err != nil` 检查，用 `fmt.Errorf("context: %w", err)` 包装
- **日志**：`log/slog` 结构化日志（`slog.Info`、`slog.Error` 配合键值对）

### 命名

- **包名**：小写，尽可能单词（`proxy`、`router`、`breaker`）
- **类型**：PascalCase（`Provider`、`ApiKey`、`RouteTarget`）
- **函数**：camelCase，导出以大写开头
- **常量**：PascalCase 或 SCREAMING_SNAKE_CASE（包级常量）
- **数据库表**：snake_case（GORM 自动转换或使用 `TableName()` 覆盖）

### 错误处理

- **客户端错误（4xx）**：返回 `writeJSON(w, http.StatusBadRequest, errResp{...})`
- **服务器错误（5xx）**：用 `slog.Error` 记录，返回通用消息给客户端
- **上游错误**：捕获在 `error_body` 字段（截断至 2KB），不记录到 stdout

### 异步模式

- **并发**：最小化（单进程设计）
- **原子操作**：`atomic.Pointer[T]` 用于热配置重载
- **互斥锁**：`sync.RWMutex` 用于熔断器状态，`sync.Mutex` 用于路由亲和映射
- **Context**：`context.Context` 贯穿 HTTP 处理器，SSE 流中尊重取消

### 状态管理

**两层配置**：
1. **启动层**（`config.yaml`）：启动时读取一次，更改需要重启
2. **运行层**（`app_config` SQLite 表）：通过 `atomic.Pointer[Snapshot]` 热重载

**熔断器状态**：存储在 SQLite（`model_key_ban`，模型×密钥组合行），每次请求通过快照检查

**请求隔离**：每个请求在开始时加载不可变配置快照，不受并发配置更改影响

### 数据库约定

- **GORM 模型**在 `internal/store/models.go`
- **迁移**：启动时自动迁移（`store.Open()`）
- **时间**：Unix 时间戳（`int64`），GORM 标签 `autoCreateTime`、`autoUpdateTime`
- **级联删除**：外键使用 `ON DELETE CASCADE`
- **索引**：在迁移注释中显式 `CREATE INDEX`（design.md §3.2）
- **事务**：多表写入使用显式 `tx := db.Begin()`

### 测试约定

- **表驱动测试**：`tests := []struct{ name, input, want }{...}`
- **辅助函数**：`newStore(t) *store.Store` 创建临时 SQLite，注册 `t.Cleanup()`
- **断言**：`if got != want { t.Errorf(...) }`
- **无测试框架**：纯 `testing` 包，无 testify/ginkgo
- **模拟上游**：`httptest.NewServer()` 配合自定义处理器

---

## 重要文件

### 入口点

- `cmd/omnigate/main.go` – CLI 入口、守护进程生命周期（`start`、`stop`、`status`）、信号处理
- `web/src/main.tsx` – React 应用入口、React Router 设置

### 核心配置

- `config.yaml.example` – 启动层配置模板（监听地址、管理鉴权）
- `internal/config/runtime.go` – 运行层配置 schema + 原子快照管理器
- `internal/config/bootstrap.go` – YAML 解析、环境变量覆盖、默认值

### 关键模块

- `internal/proxy/proxy.go` – 主代理处理器、请求生命周期
- `internal/proxy/adapter.go` – 协议转换（OpenAI ↔ Anthropic ↔ Responses）
- `internal/router/router.go` – 加权选择 + 轮询、快照加载
- `internal/breaker/breaker.go` – 熔断器 FSM、冷却阶梯
- `internal/store/store.go` – 数据库连接（`OpenWith(Config)` 按驱动选 dialector）、迁移、清理任务
- `internal/store/dialect.go` – 方言抽象：冲突子句/拼接/时间桶/回填日表达式/DDL/实例锚（Anchor）
- `internal/api/api.go` – 管理 REST 服务器、实体 CRUD、统计聚合
- `internal/notify/checker.go` – 告警扫描循环：配额档位（按 `quota.check_interval_s`）+ 模型健康（每 30s）
- `internal/notify/feed.go` – 事件 → 站内通知行的文案渲染
- `internal/store/quota_alert.go` – 告警档位判定（`AlertLevelOf` / `EffectiveWarnPct`）
- `internal/store/notification.go` – 站内通知读写（列表/已读/未读/剪枝）
- `internal/store/model_health.go` – 模型健康派生判定（`ModelHealth`，与 `/api/health` 共用）
- `internal/api/notifications.go` – 通知中心 REST（只读 + 标记/删除，无创建入口）
- `internal/update/update.go` – 最新版本查询（GitHub API → 302 双通道）+ 结果缓存 + 安装方式判定
- `internal/update/apply.go` – 一键更新：下载归档 → 校验 sha256 → `rename` 原子替换（旧版留 `.bak`）、npm 全局升级、重启助手
- `internal/api/update.go` – `GET /api/version`、`POST /api/update/apply`
- `web/src/components/UpdateChecker.tsx` – 顶栏版本区（当前版本 + 新版本红点）+ 版本弹窗
- `internal/api/portal.go` – 门户只读 REST（`/portal/api/*`：`me`、`models`、`stats/*`、`logs`），全部按鉴权密钥的范围取数
- `web/src/main.tsx` – 按 `location.pathname` 分流：`/portal*` 渲染门户，其余渲染管理台（同一份构建产物）
- `web/src/portal/portalApi.ts` – 门户专用 fetch 包装（密钥存 `localStorage['portal_key']`，401/403 回登录页）
- `web/src/portal/PortalApp.tsx` – 门户外壳：门禁探测、顶部导航、`/login` 独立渲染
- `web/src/portal/PortalModels.tsx` – 模型广场：路由与模型（卡片上分别标「路由」「模型」）统一成卡片（可点开详情）+ 提供商/端点筛选 + 搜索
- `web/src/portal/PortalMcp.tsx` – MCP 页：把广场数据里 `endpoint=mcp` 的路由单独列出（工具清单 + 详情/一键测试）
- `web/src/portal/PlazaCard.tsx` – 广场与 MCP 页共用的卡片组件（含提供商头像）
- `web/src/portal/plaza.ts` – 广场视图模型：路由多目标按权重加权平均价格、流量占比、用量聚合、MCP 工具口径文案（只在这里推导）
- `web/src/portal/PortalModelDetail.tsx` – 详情弹窗：提供商占比（MCP 路由没有，不画）、我的用量、curl 示例 + 一键测试（真实调 `/v1`）
- `web/src/helpers/requestSamples.tsx` – curl/Python 示例与示例请求体生成，管理台路由页与门户共用同一份

### 构建与发布

- `.goreleaser.yaml` – 跨平台二进制构建（linux/darwin/windows × amd64/arm64）
- `npm/package.json` – npm 封装包，平台专用 `postinstall` 脚本
- `.github/workflows/release.yaml` – GitHub Actions CI/CD

---

## 运行时/工具链偏好

### 运行时要求

- **Go 1.27+**（必需；使用 Go 1.27 stdlib 特性）
- **CGO 禁用**（goreleaser 中 `CGO_ENABLED=0`）– 纯 Go SQLite 驱动
- **单二进制**：无运行时依赖，所有资源通过 `go:embed` 内嵌

### 包管理器

- **后端**：Go modules（`go.mod`、`go.sum`）
- **前端**：npm（`web/package-lock.json`，npm ci 确保可重现构建）
- **未使用 pnpm/yarn/bun**

### 数据库

- **SQLite** 通过 `modernc.org/sqlite`（纯 Go，无 CGO）
- **GORM** ORM 配合自动迁移
- **WAL 模式**：默认启用以支持并发

### HTTP

- **路由器**：`github.com/go-chi/chi/v5`（轻量级，stdlib 兼容）
- **客户端**：stdlib `net/http` 配合连接池
- **SSE**：手工实现 `data: ...\n\n` 流式传输，`text/event-stream` 内容类型

### 前端

- **React 18** + **Ant Design 5** + **@ant-design/x 1.x**（对话组件 Bubble）+ **@ant-design/x-markdown**（流式 Markdown 渲染）+ **ECharts 5**
- **Playground 对话输出**：`Bubble`（`variant="outlined"`）内嵌 `XMarkdown`，流式期间传 `streaming={{ hasNextChunk: true, tail: true }}`，结束后传 `undefined` 完成整体渲染；注意 @ant-design/x 2.x 要求 antd 6，本仓库锁定 1.x
- **TypeScript 5.5**（strict 模式）
- **构建目标**：ES2020，输出到 `internal/webui/dist/`

### 工具链约束

- **无配置的 linter**：依赖 `go vet` 和编辑器集成
- **无 pre-commit 钩子**：提交前手动 `go fmt`
- **无 Docker**：单二进制分发模式
- **无 Makefile**：开发用 `start.sh`，生产用 `go build`

---

## 测试与 QA

### 测试框架

- **纯 `testing` 包**（无 testify、ginkgo 或其他框架）
- **表驱动测试**用于多用例逻辑
- **`httptest`** 用于 HTTP 处理器和上游模拟

### 运行测试

```bash
# 所有测试
go test ./...

# 特定包
go test ./internal/router -v

# 带覆盖率
go test -cover ./internal/...

# 竞态检测器（耗时较长）
go test -race ./...
```

### 测试组织

- **同位置**：`*_test.go` 文件与生产代码并列
- **包级别**：测试在同一包（白盒），或 `_test` 后缀包（黑盒）
- **Fixtures**：`internal/store/models.go` 定义种子辅助函数如 `seed(t, st)`

### 覆盖率预期

- **无正式覆盖率目标**
- **关键路径覆盖**：路由选择、熔断器 FSM、协议适配器
- **集成测试**：代理重试逻辑、SSE 流式传输、上游错误处理
- **无前端测试**：React UI 依赖手工 QA

### 测试模式

```go
func TestWeightedPick(t *testing.T) {
    tests := []struct {
        name    string
        weights []int
        want    int
    }{
        {"single", []int{10}, 0},
        {"zero", []int{0, 10}, 1},
    }
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            got := weightedPick(tt.weights)
            if got != tt.want {
                t.Errorf("got %d, want %d", got, tt.want)
            }
        })
    }
}
```

### 提交前检查清单

**每次提交代码前必须完整运行一次测试用例，确保所有测试通过**：

```bash
# 必须：运行全部测试
go test ./...

# 必须：检查代码问题
go vet ./...

# 推荐：检查竞态条件（耗时较长）
go test -race ./...
```

**PR 前额外检查**：
1. ✅ **所有测试通过**：`go test ./...` 无失败
2. ✅ **代码检查通过**：`go vet ./...` 无问题
3. ✅ 构建成功：`go build -o omnigate ./cmd/omnigate`
4. ✅ 前端构建成功：`cd web && npm run build`
5. ✅ 冒烟测试：启动守护进程，访问 `/v1/models` 与 `/manage/`，检查 UI 加载

**不要提交**：
- `internal/webui/dist/*`（构建时重新生成；唯一例外是 `.gitkeep`，`go:embed all:dist` 不接受空目录，`npm run build` 的 `postbuild` 会自动补回，勿删勿提交其删除）
- 本地 `omnigate.db`、`config.yaml`、`logs/`
- 二进制 `./omnigate`
---

## 附加说明

### 协议支持

通过协议适配器（`internal/proxy/adapter.go`）支持三种协议族：
1. **OpenAI**（`/v1/chat/completions`）– 默认，与其他协议互转
2. **Anthropic**（`/v1/messages`）– 直通到 Anthropic 模型，保留 `thinking` 块
3. **OpenAI Responses**（`/v1/responses`）– 为 o1/o3 模型保留 `reasoning_content`

详见 `docs/protocol-conversion.md` 获取字段映射细节和已知限制。

**适配器入参的类型契约**：`ProtocolAdapter.buildBody` 收的 `map[string]any` 只认 JSON 反序列化出来的形状——`messages`/`tools`/`tool_calls` 一律按 `[]any` 断言，元素再断言 `map[string]any`。自己构造请求体的地方（`probe.go` 的探测载荷、未来的批量/预检逻辑）必须写成 `[]any{map[string]any{...}}`；写成 `[]map[string]any` 时 `req["messages"].([]any)` 断言失败，消息被静默丢弃，上游只会看到空 `messages`/缺 `input`（responses 报 `Missing required parameter: 'input'`，anthropic 报 messages 不能为空）。`TestProbeModelBuildsBodyPerProtocol` 锁定四种协议的上游请求体。

### 隐私默认

- **请求元数据始终记录**：路由、模型、token、延迟、错误码
- **请求内容**：成功请求需显式开启全局开关；关闭时默认记录转发失败（全部实例无效除外）。白名单对成功/失败同样生效
- **密钥值**：明文存储（本地工具假设），UI 中掩码，显式"显示"按钮

### 熔断器调优

禁用/熔断只发生在「模型×密钥」组合这一粒度（`model_key_ban`），模型级与密钥级独立状态机已退役。默认阶梯（可在管理 UI 中配置）：
- 可重试失败（超时/5xx/连接）：30s → 1m → 3m 阶梯冷却，连续 3 次失败 → 永久禁用
- 401/403 → 立即永久禁用，429 → 短冷却（`retry.cooldown_s`，有 Retry-After 时优先）

手动覆盖：管理 UI "解禁"按钮强制模型/密钥回到活跃状态。

### 定时探测与自动解禁

可选功能（**默认关闭**，`probe.recover_enabled`）：定时用最小真实请求探测被自动禁用的组合，成功则解除该组合的禁用。实现位于 `internal/recovery`，与 `notify.Checker` 并行启动。

几条容易踩的设计约束：

- **只有 `origin='auto'` 允许自动恢复**。手动禁用（模型级/组合级）写 `origin=manual`，探测与 CAS 删除都排除它；旧库在启动时按固定 reason 回填。`RecordModelKeySuccess` 也只清自动行，避免请求在途时把刚下达的手动禁用抹掉。
- **探测失败绝不能改熔断字段**。只写 `last_probe_*` / `probe_fail_count` / `next_probe_at`；`status`、`banned_until`、`fail_count`、`last_error` 保持真实流量的结论。退避是 `min(interval × 2^failCount, max_interval)`。
- **解禁是 CAS，不是无条件删除**。`UnbanModelKeyIfAuto` 带 `status='perm_banned' AND origin='auto'`，探测期间管理员改成手动禁用时删除落空、保持现状。
- **401/403 与昂贵类型默认不探**。认证错误不会自愈，高频 401 可能触发上游风控；`image`/`tts`/`stt` 会产生真实费用，`video` 会真实提交渲染，固定排除。`disabled_only` 模式只探“模型全部组合被禁”，代价是部分禁用组合可能永远卡住（默认 `banned_any` + 降级倍数避免）。
- **多实例按组合租约去重**。`probe_lease_until` 抢到才探，租约随超时过期；SQLite 单进程下也保留该列。
- **探测走真实请求且有严格响应校验**。`probeModelKey` 支持 context 与超时覆盖；自动恢复用 `Strict` 要求响应包含协议特征字段（choices/output/content/candidates/usage 等），避免 200 维护页被当成恢复。
- **换 key 值会清掉该 key 的自动禁用**（手动行保留）。旧值触发的 401/永久禁用已经失效，不清掉会让用户误以为换了 key 没生效。

### 会话亲和

可选功能（**默认关闭**，`affinity.enabled`）：记住会话上次成功的模型，下次请求优先使用该模型以最小化对话中的模型切换。

**会话识别**：按序检查 `affinity.headers`（默认 `["X-Session-ID"]`）里的请求头，取第一个有值的；都没有时按 messages 前缀（第一条 assistant 消息之前的全部消息）哈希自动识别。亲和记忆时长 `affinity.ttl_s` 默认 3600s。

### 软配额告警

虚拟密钥的美元预算是**两个硬限窗口**（日限额 `daily_budget_usd`、月限额 `monthly_budget_usd`，超限入口返回 402）；告警是叠加其上的软提醒，默认阈值 80%（`quota.warn_pct`，密钥可用 `warn_threshold_pct` 覆盖），任一窗口跨过阈值或用满额度时向启用的通知渠道推送。已用金额只记当前窗口（`daily_used_usd` / `monthly_used_usd` + 窗口键），历史消耗从 `request_log` 按密钥汇总（`GET /api/virtual-keys/{id}/spend` 与门户 `/portal/api/stats/spend`），不在密钥行上留累计额。

限流另有两道，都是进程内计数、不落库：每小时请求数（`rph_limit`，对齐墙钟，被拒绝的不计数）与并发上限（`concurrency_limit`，进入时占槽，流式请求占到结束）。

四条容易踩的设计约束：

- **当前档位不落库**。`alert_level` 取日窗口与月窗口里更高的那一档（`store.AlertLevelOf`），落库的 `notified_level` 只表示「已通知到哪一档」，用于抑制重复通知。因此改配额后管理台立刻正确，不需要后台补偿。过期窗口的已用金额在比较前按 0 计（入口 `CheckVKBudget` 会顺手落库清零），否则昨天用满的额度会让今天一直报超限。
- **换桶与入账必须在同一条更新里**。`creditVKUsage` 用 `CASE WHEN window = 当前 THEN used ELSE 0 END + cost`：先读出昨天的已用金额再另写一笔，会把昨天的账带进今天。日与月必须一起成功，超出任一侧限额则整笔不入账。
- **超限必须用 `used >= limit` 直接比较**，不能按百分比判 100%——费用是浮点累加，`CheckVKBudget` 用的也是 `>=`，两处口径不一致会导致通知文案与实际放行行为打架（`TestAlertLevelMatchesBudgetGate` 锁定该性质）。
- **额度必须 ≥ 0，0 表示该窗口不限额**。`POST/PUT /api/virtual-keys` 走 `validateBudget` 拒绝负数与 NaN/Inf：硬限是 `used >= limit`，负额度会让该密钥的每个请求都 402，而告警侧把 `limit <= 0` 当「无限制」永不提醒——两边结论相反，且都不给提示。

重新武装（`notified_level` 归零）只发生在 `UpdateVirtualKey`（日限额、月限额或阈值**实际变化**时）与 `ResetVirtualKeyBudget`（清今日与本月已用）两处写路径；派生档位下降时**不写库**。只改每小时请求数或并发上限不重新武装。

### 通知中心（站内通知）

顶栏铃铛 + 未读角标，抽屉内查看/标记/删除。事件类型：`model.disabled`、`model.recovered`、`quota.warn`、`quota.exceeded`、`quota.delivery_failed`（`type` 是自由字符串，新增类型不用改表）。

四条容易踩的设计约束：

- **门户看见的通知按密钥收窄，已读按受众分开**。事实仍是一份（`notification`），谁能看见由 `subject` 决定：`vk:<id>` 只给这把密钥的门户和管理台；`model:<id>` 只给白名单路由（含兜底模型）实际用得到该模型的密钥，不限路由等于全部路由；`channel:*` 等其余类型只给管理台。已读不在事实行上，落在 `notification_read`（受众 `"admin"` 或 `"vk:<id>"`）——一把密钥标已读不能把管理台或其他密钥的同一条也标掉。门户路由不挂标记与删除。旧库事实行上的 `read_at` 在启动时搬到管理台受众再删列（`migrateNotificationReads`），否则升级一次就把管理员已读过的通知全部重新点亮。
- **告警去重状态不能放在通知表里**。通知行可由用户删除；若靠「查最近一条同 subject 的通知」判断是否需要再通知，删掉即复活、永远删不干净。去重态一律落在被监控实体自己的列上（`virtual_key.notified_level`、`model.notified_status`），通知表只存事实。
- **模型级 `disabled` 是派生结论**，没有单一写入点：熔断粒度是 模型×密钥 组合，模型不可用 = 绑定密钥全部 `perm_banned`（`store.ModelHealth`，与 `/api/health` 共用）。所以检测放在周期扫描里，只在 `disabled` 与其**真正恢复（`active`）**两个跃迁上记通知；`cooldown`/`no_key` 会自愈或无需处理，记了只会刷屏。恢复判定必须收窄到 `active`——`disabled → cooldown/no_key` 只是换了一种不可用，算作恢复会发出「模型已恢复……0 个密钥可用」这种自相矛盾的通知。绑定关系还要按 `key.ProviderID == model.ProviderID` 过滤（`LoadModelHealthAt`），与 `router.Selector` 同口径：跨提供商的 `model_key` 行路由那边根本不收，这里若收了就会得出「模型可用」而实际一个密钥都选不出来。
- **全局 `quota.warn_pct` 也是档位输入，改它要重新武装**。重新武装（`notified_level` 归零）发生在三处写路径：`UpdateVirtualKey`（该密钥配额/阈值实际变化）、`ResetVirtualKeyBudget`、以及 `PUT /api/settings` 里全局阈值**上调**时（`store.RearmInheritedQuotaAlerts`，只清继承全局阈值的密钥）。阈值上调会让派生档位下降且刻意不落库，漏掉这一处，继承全局阈值的密钥再次越线时会永久静默；下调不需要（档位只会上升，会自然通知）。

配额类事件受 `quota.alert_enabled` 管（关掉后站内与外发一起停）；模型类受 `notify.model_health_enabled` 管。通知表按 `store.NotificationKeepRows`（500 条）在每小时清理循环里剪枝，不单独开保留期配置。

四条容易踩的细节：

- **剪枝的「已读」只认管理台受众**。`PruneNotifications` 用 `notification_read` 里 `audience='admin'` 的行区分已读与未读；门户的已读不参与分类，否则一把密钥把旧通知标读会改变全局的剪枝窗口。
- **去重态的写入是 CAS，不是覆盖**。扫描器用 `SetVKNotifiedLevelIf(id, 读到的档位, 读到的时刻, 新档位, 新时刻)`（`WHERE notified_level=? AND notified_at=?`）：扫描读到 `notified_level=2` 后、回写之前，管理员提额触发的重新武装可能已经把它归零，无条件回写等于用一份陈旧读数把刚归零的密钥重新压住、此后永不通知。三条重新武装路径都会改这一对值，所以 CAS 不需要给表加版本列；写入落空只跳过推进（通知已落库），下轮按需重发。
- **剪枝按已读/未读分别计数**。按总行数一刀切时，较早的未读通知会被较新的已读通知挤出窗口，用户还没打开抽屉就没了；分开后未读只有在自身积压超过 keep 时才丢最旧的，总量上限 2×keep。这里的「已读」只认管理台受众（见上）。
- **停机中断的投递不算失败**。`notify.Checker.deliver` 在 `ctx.Err() != nil` 时直接返回，不写渠道结果、也不记 `quota.delivery_failed`——否则每次正常重启都会留下一批假告警，渠道行的「最近一次结果」也被无端涂成失败。

### 版本自检与自更新

顶栏版本区显示当前版本，发现新版本打红点；弹窗里可看更新说明、一键更新或跳 GitHub 发布页。CLI 侧对应 `omnigate update [--check]`。

三条容易踩的设计约束：

- **一键更新是"替换运行中的可执行文件"，安全性靠 fail-closed 校验**。顺序固定为：下载归档 → 校 sha256 → 解压 → 写同目录临时文件 → 旧版改名 `.bak` → `rename` 上位（同文件系统内原子，运行中的进程仍持有旧 inode）。校验条目缺失或哈希不符一律拒绝写入，绝不"先装上再说"。临时文件走 `writeFileSync`：先 `fsync` 再让 rename 上位（否则断电后可能改名已生效而内容还在页缓存），任一步失败都删掉半成品，并顺手清理 1 小时以上、进程被杀的残留 `.new-*`（同目录可能另有实例在更新，新的不动）。Windows 直接不提供（运行中的 exe 不可替换），`update.Info.ApplyHint` 给替代命令。
- **自动重启分两种运行方式**。后台守护进程拉一个 `start --wait-pid <旧PID>` 的助手进程，等旧进程释放端口后再起服务；`--child` 派生出的真正守护进程会继承该参数，所以那个等待必须用 `!isChild` 关掉，否则会白等一轮。开机自启托管的进程走另一条：单元文件注入 `OMNIGATE_SUPERVISED`（见下），更新后以非零码退出，由 systemd `Restart=on-failure` / launchd `KeepAlive(SuccessfulExit=false)` 拉起新二进制。两者都不是的手动前台进程（`start.sh` 开发实例）不做自动重启，只提示用户自己重启。
- **本地构建的 `dev` 版本不可比，因此不亮红点**。semver 解析失败的当前版本一律 `UpdateAvailable=false`，否则开发期会被常驻红点骚扰；但 `CanApply` 仍为 true，保留"手动装最新发布版"的能力。同号预发布（`v1.1.0-rc.1` vs `1.1.0-rc.1`）也不视为升级目标。

查询结果在服务端缓存（成功 1 小时、失败 5 分钟），因为未认证的 GitHub API 只有 60 次/小时；GitHub API 与 `github.com/releases/latest` 的 302 是两条独立通道，API 被限流时靠后者拿 tag（拿不到说明）。默认会自动查询，受 `update.auto_check` 约束（本工具唯一默认开启的出站"打卡"请求）；管理台的「重新检查」按钮用 `?force=1`，不受该开关限制。归档下载沿用 npm postinstall 的双源策略（GitHub ↔ `cdn.yunke.icu` R2，`OMNIGATE_USE_CDN=1` / `OMNIGATE_GH_PROXY` 可控）；**校验和只认官方源、不回退镜像**——归档与哈希若同出一个镜像，sha256 只挡传输损坏、挡不住镜像投毒，所以官方不可达时宁可更新失败。

三条容易踩的细节：

- **发布路径段必须用带 `v` 的 tag 原文**。归档文件名里的版本号要去 `v`（`assetName` 走 `normVersion`），但 GitHub 的 `/releases/download/<tag>/` 与 `/releases/tag/<tag>` 要求与 tag 完全一致（本仓库一律 `v0.7.2`），拼 URL 要用 `tagSegment`。写错会 404，而双源回退会把它悄悄掩盖成「CDN 能用」。
- **归档下载不能用查询用的 8s 客户端**。`requestTimeout` 只给 API/302 元数据查询，几十 MB 的归档走 `downloadClient`（`downloadTimeout`），最终上限是 API 层的 `applyTimeout`（5 分钟）。
- **`Local()` 不声称 `CanApply`**。它不触网、不知道目标版本，若返回 true，关掉 `update.auto_check` 时管理台会凭空出现一个点了必然失败的「一键更新」按钮。`CanApply` 只在 `Info` 拿到 `Latest` 后置位。

### 开机自启（三端用户级）

`omnigate autostart <install|uninstall|status>` 与管理台「设置 → 开机自启」两条通道共用 `internal/autostart`：Linux 写 systemd user unit，macOS 写 LaunchAgent plist，Windows 写 HKCU Run 键。三条容易踩的设计约束：

- **注册内容必须带本实例的真实参数（绝对路径）**。自启进程的工作目录由管理器决定（`$HOME` / `/` / `System32`），所以 `--db/--config/--log` 一律 `filepath.Abs` 后嵌入，否则开机时会解析到别处、打开另一个数据库；实例名由 db 路径派生，参数缺失会让「注册的单元」与「实际运行的实例」对不上。API 通道通过 `api.WithAutostartCommand` 拿到 main 注入的构造器，与 CLI 产出一致的 ExecStart。
- **托管的进程与已有实例撞 PID 时必须以退出码 0 结束**。单元带 `Restart=on-failure`（launchd 是 `KeepAlive(SuccessfulExit=false)`），若在服务运行中点「开启自启」，被拉起的进程发现 PID 已被占用后按错误退出，会被管理器每 3 秒重拉一次，形成重启风暴。因此单元注入 `OMNIGATE_SUPERVISED`，`main` 据此在这个分支 `os.Exit(0)`（手动 `omnigate start` 仍非零退出，脚本可据此判断）；同一个标记也让更新后能非零退出交给管理器重启。
- **写进单元的每一个参数都要过 systemd 自己的语法**。路径里的空格只是分词问题，引号能解决；`%`（说明符前缀，`%i`/`%h`）、`$`（变量展开）在引号内同样生效，字面量只能翻倍写。`systemdEscape` 两层都处理，漏了第二种会写出一个「能加载、开机起不来」的单元。

两处容易踩的细节：

- **只读子命令不读可写配置**。`status`/`uninstall` 用 `config.LoadBootstrapExisting`：`LoadBootstrap` 在文件缺失时会生成默认模板，查一眼状态不该在用户主目录里顺手写下 `config.yaml` 与它的目录。
- **macOS 的 uninstall 不做 `bootout`**（改为 `launchctl disable` + 删 plist）。`bootout` 会立刻杀掉该 label 下的进程，而在服务里点「关闭自启」时那正是当前应答的进程——响应还没写完就被自己杀掉。`disable` 写的是持久禁用记录，下次登录不再加载，当前实例继续运行，与 Linux 侧「删单元不 --now」一致；因此 `State` 也只认 plist 判断 `Enabled`（作业会留在本次登录的 launchd 里直到注销）。

### 统计口径：模型维度的「未选中模型」行

仪表盘「模型调用详情」、统计页「模型」维度与门户仪表盘共用 `/api/stats/breakdown?dim=model`，`dim` 是 `provider || '/' || model` 的拼接。逻辑路由在选出任何模型之前就失败的请求（`all_backends_unavailable`、进程中断的 `interrupted`）根本没有落点模型，provider/model 都是空串，拼出来就是一行孤零零的 `/`，用户看不出是哪个路由出了问题。

- **这类行必须按 route 拆开，并回传 `unresolved_route`**。`breakdownFromRollup` 与 `breakdownFromRaw` 的 model 分支都要 `GROUP BY provider, model, CASE WHEN provider='' AND model='' THEN route ELSE '' END`，并多选一列同名 `CASE ... ELSE '' END AS unresolved_route`；非 model 维度补 `'' AS unresolved_route` 保持 Scan 列序一致。不拆开时 deepseek / glm / gpt-5.6 的失败会合并成同一行 `/`。`TestModelBreakdownSplitsUnresolvedByRoute` 同时锁原始表与日聚合两条路径（该用例靠 `rollupHasData` 切换路径：先查、再回填、再查）。
- **展示口径只在 `web/src/helpers/modelDim.tsx` 里推导**。`isUnresolvedModel` 认 `unresolved_route` 非空，兜底再认 `dim === '/'`（provider/model 都不可能含 `/`，两者等价，因此老响应也能识别）；表格用 `ModelDimCell`（橙标「未选中模型」+ 路由名 + 悬停解释成因），图表坐标轴用 `modelDimText`（纯文本为「未选中模型 {路由名}」），表格 key 用 `modelDimRowKey`（这类行 dim 恒为 `/`，不带路由名会撞 key）。管理台仪表盘、统计页、门户仪表盘三处共用这一份，勿各写一套。界面文案对用户说「模型」，不要说「后端」。
- **模型筛选下拉要按 `isUnresolvedModel` 剔掉这类行**。它们的 dim 是 `/`，选中后按模型名精确匹配，一条也筛不到。

### 密钥门户（只读）

管理员在管理台新建虚拟密钥后把密钥交给使用者，使用者访问 `/portal` 用它登录，只能查看：该密钥的仪表盘、**模型广场**（可调用的路由与模型，卡片 + 提供商/端点筛选 + 搜索，详情弹窗里有 curl 与一键测试）、**MCP**（该密钥可调用的 MCP 路由与工具清单，卡片与详情弹窗复用广场那一套）、该密钥自己的请求日志。全站无任何写入口。前端与管理台共用同一份构建产物，`web/src/main.tsx` 按 `location.pathname` 分流（`/portal*` → `PortalApp`，其余 → 管理台）。

八条容易踩的设计约束：

- **门户只挂 `VKAuthMiddleware`，不挂限流与配额中间件**。用密钥原文直接作 Bearer（`localStorage['portal_key']`），不新增会话存储；`/v1` 上的 `VKRateLimitMiddleware`/`VKBudgetMiddleware` 刻意不加，否则被限流或超额时用户连自己的用量和配额都看不到——门户恰恰要在那时能打开。同理，`TestPortalNotBlockedByBudgetOrRateLimit` 锁定该性质，而超额密钥在 `/v1` 上仍是 402。
- **模型广场的加权价格只在 `web/src/portal/plaza.ts` 里算，接口只给原始权重**。`/portal/api/models` 的 `targets[].weight` 是配置的流量分布，卡片价格 = 各目标价格按 weight 归一化后的加权平均（权重全 0 退化等权，不能算成 0）；计费模式不一致时只在占流量主导的模式内加权，并置 `mixed` 让界面说明。卡片与详情弹窗共用同一份推导，避免两处口径不一。
- **一键测试是真实调用，不是探针**。前端拿门户密钥直接 POST `/v1`（与用户复制 curl 手跑同一条链路），因此会被限流/配额拦截、会计入用量——测试按钮旁的说明与 curl 里的 `max_tokens` 都是为这件事存在的（`messages` 端点必须带 max_tokens，chat 端点由示例生成器补小值压住输出长度，防止点一下就被扣掉一整段长回答）。非 chat 端点走各自的请求体（向量 `input`、重排 `query/documents`、MCP 是 JSON-RPC `tools/list`），把对话体的 `messages` 套到它们身上真实上游必 400。
- **按密钥的统计必须走原始 `request_log` 表**。预聚合表 `request_log_daily` 没有 `vk_id` 列，所以 `statsFilter.vkID>0` 时 `writeStatsOverview`/`writeStatsBreakdown` 强制跳过 rollup；`vkID` 只由服务端从鉴权上下文注入，绝不从查询串解析（否则可拿别人的 `vk_id` 查用量）。`TestPortalStatsIgnoresQueryVKID` 同时锁这两条：它在聚合表里放一个明显偏大的数，先验证管理面同区间确实读到它（证明 rollup 通道可用），再验证门户既不受查询串里的 `vk_id` 影响、也没走聚合表。模型广场卡片上的 `usage`（近 30 天该密钥的调用数/失败数/平均延迟/TPS）同属按密钥取数，`provider/model` 各自成组；`TestPortalModelsUsageScopedToVK` 锁定「漏掉 `vk_id` 条件」与「多目标混成一个数」两种退化。
- **门户日志与模型列表刻意收窄投影**。日志不返回上游密钥身份（`key_id`/`key_name`/`key_value_masked`）与 `vk_name`，但保留 `error_body`（调用方在失败响应里本来就看得到上游报错）；`breakdown` 维度白名单排除了 `key`（会暴露上游密钥身份）。模型列表按 `allowed_routes` 真实生效口径过滤：受限密钥不列 `provider/model` 直达 id，因为直达在路由解析里是合成 `Route.ID=0`，受限必被 403，列出来就是骗人。
- **密钥值一律脱敏，白名单损坏要显式提示**。`toVKResponse(includeFullKey=false)` 走 `maskVKValue`：短密钥不能沿用「截断 12 位 + 省略号」，值本身不足长度时会原样输出，脱敏等于失效（不足 13 位全遮）。`allowed_routes` 解析失败时响应置 `allowed_routes_invalid`——此时 `allowed_routes` 为空但**不是**不限路由（`/v1` 上 `CheckVKRouteAccess` 解析失败会拒绝该密钥的全部逻辑路由），显示成「全部路由」正好说反；管理台列表与门户仪表盘据此都渲染「配置异常」。
- **MCP 入口复用广场那一套，只是按端点过滤**。`/portal/mcp` 从同一个 `/portal/api/models` 里筛 `endpoint=mcp`，卡片与详情弹窗与广场共用（`PlazaCard.tsx`）；MCP 路由没有物理模型目标，所以详情里刻意不画「提供商占比」——那块会得出「0 个目标模型 / 该路由未配置目标模型」，把正常的 MCP 路由说成配错了。
- **MCP 的工具清单在「没配白名单」时要靠后端同步快照补齐**。`route_mcp_target.exposed_tools` 为空表示暴露全部，存储里没有名单，门户得拿 `mcp_backend.tools_json` 回填（`TestPortalModelsExpandsExposedAllMcpTools`），否则卡片显示「0 个工具（全部）」而实际 `tools/list` 能问出一堆。工具名本身不是内部信息（调用方一问就有），后端地址与密钥仍然不外发；「暴露全部」与「白名单」在文案上要分开讲，二者对调用方是不同的承诺。

### 数据库后端（SQLite / MySQL / Postgres）与初始化 SQL

启动层 `database.driver` 决定后端：`sqlite`（默认，`path` 指向本地文件）| `mysql` / `postgres`（`dsn` 连接）。多入口部署要共用状态时换远程库——SQLite 是单文件本地库，多进程各持一份文件。

五条容易踩的设计约束：

- **方言差异只收口在 `Dialect`（`internal/store/dialect.go`）**，业务代码不得再写方言分支。已收口的差异：冲突子句（MySQL 用 `ON DUPLICATE KEY UPDATE`，且刻意不用 `INSERT IGNORE`——后者把「数据超长」也吞成警告）、字符串拼接（`CONCAT()` vs `||`）、时间桶（`col - (col % ?)`，MySQL 的 `/` 是小数除法）、回填日聚合的本地日历日表达式（远程库没有「进程本地时区」概念，用启动时刻固定偏移平移）、`PRAGMA wal_checkpoint`（仅 SQLite）、`content_log` 手工 DDL（MySQL 的 TEXT 不能带 DEFAULT 也不能进索引，索引内联进建表语句）。
- **跨方言 upsert 用「参数拼两遍」的生成 SQL，不用 `clause.OnConflict`**。GORM 的 `Create` 会把带默认值的列从 INSERT 列清单里剔除（`callbacks/create.go`），`excluded.<col>` 就没得引用；而 `request_log_daily` 有 60 列。参数顺序由列清单派生（`dailyUpsertArgs` / `contentLogUpsertArgs` 与 `dailySumCols` / `contentLogCols` 严格对齐），测试用离线 DryRun（`SkipInitializeWithVersion` + `DisableAutomaticPing`，不连服务器）核对各方言渲染出的占位符个数与参数个数一致（`TestUpsertDailySQLPlaceholderAlignment` 等）——列名与取值错位只有真实后端才会报错，本地 sqlite 跑得再绿也发现不了。
- **初始化 SQL 先于迁移执行、失败立即中止**。它负责的正是「迁移之前就该存在的东西」（建库、装扩展、Schema）；吞掉错误继续跑，会让「建表脚本半途而废」变成运行期更难定位的错误。语句按方言切分（`SplitStatements`：字符串/引号/行注释/块注释/MySQL `#` 注释/PG `$$` 函数体内的分号都不是边界；反斜杠转义只在 MySQL 开启——PG 默认 `standard_conforming_strings=on`，把它当转义会吞掉后一个引号、把两条语句并成一条；只剩注释的片段要丢弃，MySQL 对空语句报 ER_EMPTY_QUERY）。
- **实例标识（anchor）= 数据库目标，绝不带凭据**。SQLite 用数据库文件绝对路径（PID 文件落数据库同目录）；远程库用 `driver://host:port/dbname`（MySQL 走 `ParseDSN`，PG 认 URL 与 keyword/value 两种 DSN；解析不出退回 DSN 的 sha256 前缀）。anchor 进入 PID 文件名与自启实例名；远程 PID 文件落 `~/.omnigate/`（数据库目录不可写）。`InstanceName` 对含 `://` 的锚不再做 `absPath`——远程标识本就与 cwd 无关，拼上 cwd 会算出另一个实例名、认不出已注册的自启项。
- **连接串不进自启注册、不走命令行嵌入**。systemd unit / launchd plist / Windows 注册表都是明文；远程库实例注册自启必须把 `database.dsn` 落在 config.yaml 里经 `--config` 给出（`autostart.NewCommand` 在 `DSN != "" && CfgPath == ""` 时拒绝注册并说明原因）。`restartArgs` 也只在 CLI 显式给了 `--db-driver`/`--db-dsn` 时才把它们传给子进程。

`Validate` 拒绝两件静默错配：driver=sqlite 却配了 dsn（会按本地文件悄悄跑起来）、远程驱动没有 dsn；连接池参数为负也拒绝。连接池默认按驱动区分：SQLite 4/2（单文件写串行），远程库 20/10。

---

## 快速参考

### 常见文件路径

| 用途 | 路径 |
|---------|------|
| 主入口 | `cmd/omnigate/main.go` |
| 代理处理器 | `internal/proxy/proxy.go` |
| 路由逻辑 | `internal/router/router.go` |
| 熔断器 | `internal/breaker/breaker.go` |
| 数据库模型 | `internal/store/models.go` |
| 管理 API | `internal/api/api.go` |
| 门户 API | `internal/api/portal.go` |
| 前端入口 | `web/src/main.tsx` |

### 常用命令

```bash
# 开发模式（热重载）
./start.sh

# 测试所有
go test ./...

# 构建发布二进制
go build -o omnigate ./cmd/omnigate

# 前端构建
cd web && npm ci && npm run build

# 格式化所有 Go 代码
go fmt ./...
```

### 环境变量

通过环境变量覆盖启动层配置：
- `SERVER_HOST` – 监听地址（默认 `127.0.0.1`）
- `SERVER_PORT` – 监听端口（默认 `17777`）
- `ADMIN_USERNAME` – 管理登录用户名
- `ADMIN_PASSWORD` – 管理登录密码
- `DATABASE_PATH` – SQLite 文件路径
- `DATABASE_DRIVER` – 数据库类型（sqlite/mysql/postgres）
- `DATABASE_DSN` – 远程库连接串（mysql/postgres）
- `DATABASE_INIT_SQL` – 初始化 SQL 文件列表（`filepath.SplitList` 分隔，PATH 同款语法）
- `LOG_PATH` – 日志输出路径（或 `stdout`、`stderr`、`off`）

更新检查相关的环境变量（与 npm postinstall 同名同义，便于内网自建镜像）：
- `OMNIGATE_UPDATE_API_BASE` – GitHub API 基址（默认 `https://api.github.com`）
- `OMNIGATE_UPDATE_GITHUB_BASE` – GitHub 网页基址（默认 `https://github.com`）
- `OMNIGATE_UPDATE_CDN_BASE` – R2 镜像基址（默认 `https://cdn.yunke.icu/omnigate`）
- `OMNIGATE_USE_CDN` – `1` 时归档优先走 CDN（中国大陆推荐）
- `OMNIGATE_GH_PROXY` – GitHub 加速前缀（只作用于归档地址，格式 `https://镜像前缀`）

### 实用技巧

- **调试 SSE 流**：在运行时配置中设置 `debug_stream_log: true`（记录每个 SSE 块）
- **手动数据库检查**：`sqlite3 ~/.omnigate/omnigate.db`（纯 Go 驱动与 sqlite3 CLI 兼容）
- **配置热重载测试**：在 UI 中更改运行时配置，立即影响下一个请求（无需重启）
- **用 curl 测试**：`/v1/models` 端点列出可用路由（默认配置无需鉴权）
