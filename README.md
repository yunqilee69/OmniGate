# OmniGate

**OpenAI 兼容的 AI 网关。** 本地优先,单二进制,零外部依赖。

[![Go](https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](./LICENSE)
[![Release](https://img.shields.io/github/v/release/yunqilee69/OmniGate)](https://github.com/yunqilee69/OmniGate/releases)
[![MCP](https://img.shields.io/badge/MCP-已支持-brightgreen)](#路线图)

OmniGate 把多个模型提供方聚合成一个 OpenAI 兼容端点,提供加权负载均衡、模型内密钥权重、阶梯熔断和多维统计,内嵌管理控制台——全部打包在一个 34 MB 的静态二进制里。

![banner](docs/images/banner.png)

---

## 特性

| | |
|---|---|
| **OpenAI 兼容代理** | `/v1/chat/completions`(SSE 流式)、`/v1/embeddings`、`/v1/rerank`、`/v1/images/generations`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/videos`(异步视频生成)、`/v1/models` |
| **混合协议端点** | `/v1/messages`(Anthropic 原生)、`/v1/responses`(OpenAI Responses 原生)、`/v1/gemini:generateContent`(Google Gemini 原生) — 直通模式,零损耗;跨协议转换时 `thinking` 以 `reasoning_content` 透出 |
| **MCP 工具网关** | `/v1/mcp/<路由>` 聚合多个 MCP Server:一个会话集中管理,tools/list 自动汇总,tools/call 按工具路由到后端;对话测试页可把 MCP 工具直接注入模型自动调用 |
| **虚拟密钥** | 消费者凭证体系:每小时请求数与并发上限限流、日/月美元限额(超限返回 402)、按路由授权;管理台独立用量统计与预算重置 |
| **密钥门户** | 把密钥交给使用者后,他们访问 `/portal` 用密钥登录自助查看:用量仪表盘、模型广场(可调用的路由与模型、加权价格、curl 示例与一键测试)、MCP(可调用的 MCP 路由与工具清单)、自己的请求日志;全站只读 |
| **配额告警** | 用量跨阈值（默认 80%，可按密钥覆盖）与用满额度时推送通知:通用 Webhook 与飞书/钉钉/企业微信/Slack 预设;无渠道时管理台内仍以进度条与预警标签展示 |
| **通知中心** | 顶栏铃铛 + 未读角标:模型全部密钥被禁用/恢复、配额预警/超限、告警外发失败各记一条站内通知,支持已读/未读/删除;告警去重状态存在被监控实体上,删掉通知不会复活 |
| **两级路由** | 逻辑模型 → 加权选模型 → 模型内密钥按权重分配（等权轮询）。请求 `glm`,落地到背后任意真实模型;也可直接用 `provider/model` 锁定某个物理模型 |
| **路由兜底** | 每条路由可配兜底模型:目标模型全部不可用时单次尝试兜底,命中统计记 `is_fallback` |
| **组合熔断** | 禁用粒度精确到 模型×key 组合:可重试失败走 30s → 1m → 3m 阶梯冷却,连续 3 次永久禁用;401/403 立即禁用,429 短冷却;可开启定时探测,自动恢复被自动禁用的组合 |
| **多维统计** | 次数 / token / 首字延迟 / 总耗时 / 费用,按 路由·模型·提供方·key·虚拟密钥·状态·时间 聚合;含逐次尝试明细(request_attempt) |
| **对话测试页** | 管理台内置 Playground:对话(流式 Markdown 渲染、思考过程折叠面板)、Embedding、Rerank、生图 四面板,挂载 MCP 路由即自动工具调用 |
| **隐私默认** | 元数据始终记录。成功请求内容捕获默认关闭；关闭时仍记转发失败（全部实例无效除外） |
| **内嵌管理台** | React 18 + Ant Design 5 + Ant Design X,`go:embed` 嵌入二进制,无独立前端部署 |
| **客户端模拟请求头** | 提供商级出站请求头覆盖(如模拟浏览器/客户端 UA),模板库一键插入,fetch-models 预览同样生效 |
| **两层配置** | 启动层(监听地址、账号密码鉴权)走 `config.yaml`;运行层(熔断/捕获/限流等)走 SQLite,管理界面保存即热生效 |
| **单二进制** | 纯 Go SQLite(`modernc.org/sqlite`,无 CGO),一处构建,处处运行 |
| **零配置启动** | 首次运行自动创建 `~/.omnigate/`,落盘 db / config / log 三件套 |

---

## 快速开始

### 安装

```bash
npm install -g @cloudomni/omnigate
```

### 基本命令

```bash
omnigate                   # 后台启动服务（默认）
omnigate start             # 后台启动服务
omnigate stop              # 停止服务
omnigate restart           # 重启服务（先停止，再用相同参数启动）
omnigate status            # 查看服务状态
omnigate help              # 显示帮助信息
```

浏览器打开 <http://127.0.0.1:17777/manage> 进入管理台。

> 首次运行会在 `~/.omnigate/` 下自动创建数据目录、初始化 SQLite、生成默认 `config.yaml`、开始记录日志，**完全无需手工准备**。
> 
> **Windows 用户注意**：服务以真正的后台模式运行，关闭 CMD 窗口不影响服务。

### 启动选项

```bash
omnigate start --foreground          # 前台运行（按 Ctrl+C 停止）
omnigate start --host 0.0.0.0 --port 8080 # 自定义监听地址/端口
omnigate start --db ~/work/og.db     # 覆盖 db 路径（支持 ~ 展开，仅 sqlite）
omnigate start --log stdout          # 仅输出到 stdout
omnigate start --config ~/my.yaml    # 指定配置文件
```

### 多实例 / 共享数据库（MySQL / Postgres）

默认 SQLite 是单文件本地库：多个入口各持一份文件，配置、熔断、用量、日志互不共享。
要部署多个入口共用一套状态时，把启动层配置换成远程库：

```yaml
database:
  driver: postgres                      # 或 mysql
  dsn: postgres://user:pass@db.internal:5432/omnigate?sslmode=disable
  init_sql: ["/etc/omnigate/init.sql"]  # 初始化 SQL：连接后、建表迁移前按序自动执行
  init_sql_inline: ""                   # 内联初始化 SQL，在 init_sql 文件之后执行
```

- 初始化 SQL 建议写成幂等语句（`IF NOT EXISTS` / `ON CONFLICT`）；任一条执行失败会中止启动。
- 也可用环境变量覆盖：`DATABASE_DRIVER`、`DATABASE_DSN`、`DATABASE_INIT_SQL`（文件路径列表，PATH 同款分隔符）。
- 实例标识随之变为「一个数据库 = 一个实例」：PID 文件与开机自启实例名按数据库目标派生
  （SQLite 用文件路径，远程库用不含凭据的 `driver://host:port/db`）。
- **远程库实例配置开机自启必须把 `database.dsn` 写在 config.yaml 里**（通过 `--config` 给出）：
  连接串不写进 systemd unit / launchd plist / Windows 注册表——它们都是明文。
- 注意：内容捕获（content_log）、WAL checkpoint 等 SQLite 专有行为在远程库自动跳过；
  空间回收（binlog / autovacuum）交给数据库自身。

### 数据布局

```
~/.omnigate/
├── omnigate.db           # SQLite(实体、运行层配置、请求日志、可选内容日志)
├── omnigate.db-wal       # SQLite WAL(写入中,正常关闭后会被清理)
├── omnigate.db-shm       # SQLite 共享内存
├── omnigate.pid          # 后台进程 PID 文件
├── config.yaml           # 启动层:监听地址 / 账号密码(自动生成,含注释)
└── omnigate.log          # 结构化日志(slog,stderr 同写)
```

### 卸载

```bash
omnigate stop             # 先停止服务
npm uninstall -g @cloudomni/omnigate
rm -rf ~/.omnigate        # 数据一并清理(可选)
```

---

## 架构

```
客户端(任意 OpenAI SDK)
       │  POST /v1/chat/completions  model="glm"
       ▼
┌────────────────────────── OmniGate(单进程) ──────────────────────────┐
│                                                                       │
│  代理面                    核心引擎                  管理面             │
│  ┌────────────┐   ┌──────────────────────────┐   ┌─────────────────┐  │
│  │ /v1/chat/  │──▶│ 解析逻辑 modelId          │   │  REST API       │  │
│  │ completions│   │ → 加权选模型目标          │   │  实体 CRUD / 统计│  │
│  │ /v1/models │   │ → key 轮询(按模型)        │   └─────────┬───────┘  │
│  └────────────┘   │ → 熔断态 key 跳过         │             │ 写库+事件 │
│        │          │ → 转发 + SSE 透传         │             ▼           │
│        ▼          │ → 失败转移重试            │   ┌─────────────────┐   │
│  ┌────────────┐   └──────────┬───────────────┘   │ 配置快照        │   │
│  │  统计埋点  │◀─────────────┘                   │ (atomic.Pointer)│   │
│  └─────┬──────┘                                  └─────────────────┘   │
│        ▼                                            ▲                  │
│  ┌────────────────────────────────────┐             │                  │
│  │ SQLite(纯 Go,无 CGO)               │◀── 熔断(模型×key 组合粒度)        │
│  │ 实体 / 配置 / 请求日志 / (可选内容)│                                   │
│  └────────────────────────────────────┘                                   │
│  管理台 UI(React + AntD,go:embed)                                       │
└───────────────────────────────────────────────────────────────────────────┘
       │                                │
       ▼                                ▼
  提供方 A(智谱)                提供方 B(任意 OpenAI 兼容)
  ├─ 密钥 [k1..kN]               ├─ 密钥 [k1..kM]
  └─ ...                         └─ ...
```

完整设计见 [`docs/design/`](./docs/design/)(总体架构、实体模型、熔断状态机、重试策略、Schema)。面向使用者的完整文档在 [`docs/`](./docs/)：从 [快速开始](./docs/getting-started/index.md) 开始。

### 混合协议方案

OmniGate 提供三种协议端点，满足不同使用场景：

| 端点 | 协议 | 使用场景 | 特点 |
|---|---|---|---|
| **`/v1/chat/completions`** | OpenAI | **推荐：日常使用** | 统一接口，自动转换，可路由到任意协议的模型 |
| **`/v1/messages`** | Anthropic | 需要 `thinking` 等特性 | 直通模式，保留厂商独有参数，仅路由到 `protocol=messages` 的模型 |
| **`/v1/responses`** | OpenAI Responses | 需要 `reasoning_content` | 直通模式，保留推理过程，仅路由到 `protocol=responses` 的模型 |
| **`/v1/gemini:generateContent`** | Gemini 原生 | 需要 Gemini 独有参数（thinkingConfig 等） | 直通模式，仅路由到 `protocol=gemini` 的模型 |

**推荐用法**：
- **80% 场景**：使用 `/v1/chat/completions` — 简单、统一、负载均衡灵活
- **特殊需求**：需要厂商独有参数时，使用原生端点 — 零损耗、参数完整

**示例**：
```bash
# 标准 OpenAI 格式（推荐）- 可路由到任意协议的模型
curl http://localhost:17777/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model": "claude", "messages": [{"role": "user", "content": "Hi"}]}'

# Anthropic 原生格式 - 仅路由到 protocol=anthropic 的模型
curl http://localhost:17777/v1/messages \
  -H "Content-Type: application/json" \
  -d '{"model": "claude", "messages": [{"role": "user", "content": "Hi"}], "thinking": {"type": "enabled"}}'
```

> **协议转换详情**: 完整的字段映射、已知限制和最佳实践见 [`docs/design/协议转换.md`](./docs/design/协议转换.md)。

### provider/model 直达

除逻辑路由名外,`model` 参数还支持 `提供商名/模型名` 直接锁定某个物理模型,跳过加权选择:

```bash
# 直达 OpenRouter 下的 claude-3.5-sonnet(绕开路由池,固定用该模型)
curl http://localhost:17777/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer vk-xxxx" \
  -d '{"model": "openrouter/anthropic/claude-3.5-sonnet", "messages": [{"role": "user", "content": "Hi"}]}'
```

规则:
- **仅在逻辑路由未命中时生效**:若存在与输入完全同名的路由(如 `zhipu/glm-4.6` 也是路由名),仍然走路由池
- **仅用第一个 `/` 分割**:模型名里可以再含 `/`(`openrouter/anthropic/claude-3.5-sonnet` 中 provider=`openrouter`、model=`anthropic/claude-3.5-sonnet`);提供商名本身不能含 `/`
- **`/v1/models`** 会把所有物理模型以 `provider/model` 形式一并列出,可直接使用
- **虚拟密钥授权**:配置了授权路由的受限密钥无法用该语法绕过白名单;未受限密钥(空授权)不受影响
- **管理台模型测试**:模型测试页用提供商 → 模型两级下拉锁定物理模型，对话请求走 `provider/model` 直达

---

## 截图

| 仪表盘 | 统计 |
|---|---|
| ![dashboard](docs/images/dashboard.png) | ![stats](docs/images/stats.png) |

---

## 配置:两层分离

**启动层** — `config.yaml`,进程启动时读取。决定"进程怎么起来"。

```yaml
server:
  host: 127.0.0.1   # 局域网访问改成 0.0.0.0
  port: 17777
admin:
  username: ""              # 登录账号: 设置后 Web 管理台需登录
  password: ""              # 与 username 配套; 留空 = 本地免登录
```

**运行层** — 管理界面改、SQLite 存、`atomic.Pointer` 快照无锁热替换。

| 配置项 | 默认 | 说明 |
|---|---|---|
| 模型×key 组合熔断 | 开启 | 30s → 1m → 3m 阶梯退避 |
| key 失效处置 | 开启 | 401/403 立即禁用,429 短冷却 |
| 请求内容捕获 | **成功关闭** | 开关只控制成功请求；关闭时默认记转发失败；全部实例无效不记 |
| 日志保留期 | 0（永久） | >0 时每小时自动清理；管理台"危险操作"支持手动清理与清空统计 |
| Token / 费用定价 | 按模型 | 输入/输出/缓存命中三价随模型元数据持久化（USD）；缓存价留空按输入价计费 |

启动层和运行层刻意分开:改 `config.yaml` 要重启;在 UI 调熔断/捕获/限流对下一个请求立即生效,无需重启。

---

## 开发

前置:Go 1.27+、Node 18+(仅 web 构建需要)。

```bash
git clone https://github.com/yunqilee69/OmniGate
cd omnigate

./start.sh             # 开发模式:后端 :17777 + Vite 热更新 :17778
./start.sh --prod      # 生产模式:后端 + 内嵌前端 :17777
```

只编后端:

```bash
go build -o omnigate ./cmd/omnigate
```

只编前端(产物落到 `internal/webui/dist/`,由 Go 嵌入):

```bash
cd web && npm ci && npm run build
```

跑测试:

```bash
go test ./...
```

---

## 目录结构

```
.
├── cmd/omnigate/             # 入口(flag 解析、信号处理、装配)
├── internal/
│   ├── api/                  # 管理 REST + /v1/* 代理 handler
│   ├── breaker/              # 模型×key 组合粒度状态机
│   ├── config/               # 启动层(YAML) + 运行层(SQLite 快照)
│   ├── proxy/                # 转发、SSE 透传、重试策略
│   ├── router/               # 三级选择算法
│   ├── store/                # GORM 模型、迁移
│   └── webui/                # 内嵌 React 产物(go:embed)
├── web/                      # React + Ant Design 源码
├── docs/                     # 文档站源（同步到 cludix-doc/docs/projects/omnigate）
│   ├── index.md              # 项目总览
│   ├── getting-started/      # 安装、五分钟上手、接入客户端
│   ├── guide/                # 配置中心、路由、虚拟密钥、调用、门户
│   ├── operations/           # 部署、数据库、自启、更新、通知、排障
│   ├── design/               # 架构、数据模型、熔断、协议转换
│   ├── development/          # 本地开发、测试、发布、调试
│   ├── reference/            # CLI、环境变量、配置、HTTP API
│   └── images/
├── publish/cludix-doc/       # 文档站侧边栏源（CI 一起同步）
├── scripts/sync-docs.sh      # 本地同步/预览文档站
├── .goreleaser.yaml
└── .github/workflows/        # CI + 发布 + 文档同步
```

---

## 与同类项目对比

| | OmniGate | one-api / new-api | OpenRouter | LiteLLM |
|---|---|---|---|---|
| **运行时** | Go 单二进制 | Go 二进制 | 托管 SaaS | Python 服务 |
| **存储** | SQLite(单文件) | SQLite / MySQL / PG | 云端 | 配置文件 |
| **协议** | MIT | AGPL-3.0 | 专有 | MIT |
| **自部署** | ✅ 丢上去就跑 | ✅ | ❌ | ✅ |
| **管理 UI** | 内嵌 | 独立前端 | 云端 | 无 |
| **MCP 网关** | ✅ 多后端会话聚合 + 工具注入 | ❌ | ❌ | 实验性 |
| **密钥门户** | ✅ 虚拟密钥持有者只读自助页 | ❌ | ❌ | ❌ |

`one-api` / `new-api` 仅作**行为参考,零行拷贝**——详见 [`docs/design/总体架构.md`](./docs/design/总体架构.md) 的协议合规说明。

---

## 路线图

- [x] **v1.0** — 设计定稿(实体模型、路由、熔断、统计、UI)
- [x] **MCP 网关** — `/v1/mcp/<路由>` 多后端聚合、工具自动注入对话(v0.2.x 起交付)
- [x] **Anthropic 原生协议** — `/v1/messages` 直通 + `thinking` 思考过程跨协议贯通
- [x] **虚拟密钥** — 每小时请求数/并发限流、日/月美元限额、按路由授权、独立用量统计
- [x] **密钥门户** — `/portal` 只读自助页:用量仪表盘、模型广场、MCP、请求日志
- [x] **生图 / Embedding / Rerank / 语音 / 视频端点** — `/v1/images/generations`、`/v1/audio/*`、`/v1/videos`(异步提交→轮询→下载) 等类型化端点族
- [x] **Gemini 原生协议** — `/v1/gemini:*` 直通 + OpenAI ↔ generateContent 双向转换（工具调用/thinking/图像）
- [x] **软配额告警** — 用量跨阈值通知（通用 Webhook + 飞书/钉钉/企业微信/Slack），管理台内同步展示预警档位
- [x] **通知中心** — 站内系统通知（模型被禁用/恢复、配额预警/超限、告警外发失败），已读/未读/删除
- [ ] **多实例集群模式** — 读写分离、配置共享

实时待办见 [issues](https://github.com/yunqilee69/OmniGate/issues)。

---

## 技术栈

| 层 | 选型 | 理由 |
|---|---|---|
| 语言 | Go 1.27+ | 单静态二进制、低内存、冷启动快 |
| HTTP | `net/http` + `chi` | 标准库够用;chi 中间件顺手 |
| ORM / 存储 | GORM + `modernc.org/sqlite` | 纯 Go 无 CGO,交叉编译零摩擦 |
| 热更新 | `atomic.Pointer[Snapshot]` | 读路径无锁,进行中请求不受影响 |
| SDK 复用 | `anthropic-sdk-go`(MIT)+ `sashabaranov/go-openai`(Apache-2.0) | 直接复用 wire/SSE 类型 |
| UI | React 18 + Ant Design 5 + @ant-design/x(Bubble 对话组件、x-markdown 流式渲染)+ ECharts | `go:embed` 内嵌 |
| 日志 | `log/slog`(结构化) | 标准库 |

---

## 贡献

欢迎 PR。两条约定:

1. **`go test ./...` 必须通过**才进 review。新逻辑带表驱动单测。
2. **`internal/webui/dist/` 不要进特性 commit**——它由 `npm run build` 重新生成。push 前 `git status` 检查,如有改动 revert。

较大改动先开 issue 讨论,PR 关联 issue 号。

---

## 协议

[MIT](./LICENSE) — Copyright (c) 2026 CloudOmni。

---

## 致谢

设计参考:[`one-api`](https://github.com/songquanpeng/one-api)(MIT)、[`Bifrost`](https://github.com/maximhq/bifrost)(MIT)、[`BricksLLM`](https://github.com/bricks-cloud/bricksllm)(Apache-2.0)。协议类型适配自 [`anthropic-sdk-go`](https://github.com/anthropics/anthropic-sdk-go) 与 [`sashabaranov/go-openai`](https://github.com/sashabaranov/go-openai)。
