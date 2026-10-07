# OmniGate 设计文档

> 本地大模型代理：聚合多个模型提供商，提供加权负载均衡、模型内密钥权重、阶梯熔断与多维统计。
> 单进程 + 单二进制 + SQLite，零外部依赖，默认不记录任何请求内容。

- 版本：v1.0（设计定稿）
- 日期：2026-08-27
- 技术栈：Go + SQLite（纯 Go 驱动）+ GORM + React 18 / Ant Design 5（go:embed 内嵌）

---

## 1. 目标与非目标

### 1.1 目标

| # | 能力 | 说明 |
|---|------|------|
| G1 | OpenAI 兼容代理 | 对下游暴露 `/v1/chat/completions`（含 SSE 流式）、`/v1/embeddings`、`/v1/rerank`、`/v1/images/generations`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/videos`（异步提交 + 轮询 + 下载）、`/v1/models` |
| G2 | 逻辑模型路由 | 请求一个逻辑 modelId（如 `glm`），按权重分发到 N 个真实模型（可以是不同模型）；也可直接用 `provider/model` 锁定物理模型 |
| G3 | 提供商/密钥/模型实体 | Provider → ApiKey；模型与密钥多对多绑定（须同提供商）；模型内 key 按权重分配（等权轮询） |
| G4 | 阶梯熔断 | 模型×密钥组合粒度：可重试失败 30s → 1m → 3m 阶梯冷却、连续 3 次永久禁用并明确报错；401/403 立即禁用，429 短冷却 |
| G5 | 多维统计 | 次数 / token / 首字延迟 / 总耗时 / 费用，按 路由·模型·提供商·key·状态·时间 聚合 |
| G6 | 隐私默认 | 成功请求内容捕获为显式开关（默认关）；关闭时默认记录转发失败；全部实例无效不记 |
| G7 | Web 管理界面 | 实体 CRUD、健康状态、手动解禁、统计报表、请求日志查询 |
| G8 | 分层配置 + 热生效 | 启动层（监听地址、管理鉴权）在本地 config.yaml/命令行；运行层（熔断、限流、捕获等）全存 SQLite，管理面保存即生效 |

### 1.2 非目标（v1 明确不做）

- 多实例集群 / 高可用（单机单进程）
- 多用户 / RBAC / 多租户组织层级（v1 仅单管理员 + 虚拟密钥凭证体系：限流、限额、按路由授权）
- 协议转换仅覆盖 chat/completions（openai ↔ responses ↔ anthropic ↔ gemini，见 `model.protocol`）；embeddings/rerank/images/tts/stt 按业界事实格式**直通**（仅重写 model 字段），不做跨厂商转换；完整字段映射与限制见 [`protocol-conversion.md`](./protocol-conversion.md)
- 虚拟密钥仅进程内限流（每小时请求数、并发上限，不落库）与日/月美元限额；无 TPM、模型级限流与周期自动重置

---

## 2. 总体架构

```
客户端（OpenAI SDK / 任意工具）
   │  OpenAI 兼容协议
   ▼
┌─────────────────────────── OmniGate 单进程 ───────────────────────────┐
│                                                                          │
│  代理面                     核心引擎                    管理面            │
│  ┌────────────┐   ┌──────────────────────────┐   ┌────────────────────┐  │
│  │ /v1/chat/  │──▶│ 路由解析(逻辑modelId)      │   │ Admin REST API     │  │
│  │ completions│   │  → 加权选模型目标          │   │  实体CRUD/统计/健康 │  │
│  │ /v1/models │   │  → key轮询(按模型)        │   └─────────┬──────────┘  │
│  └────────────┘   │  → 熔断态key跳过          │             │ 写库后事件    │
│        │          │  → 转发+SSE透传           │             ▼             │
│        ▼          │  → 失败转移重试            │   ┌────────────────────┐  │
│  ┌────────────┐   └──────────┬───────────────┘   │ 配置快照原子替换     │  │
│  │ 统计记录器  │◀─────────────┘  生命周期埋点      │ (RWMutex/atomic)   │  │
│  └─────┬──────┘                                  └────────────────────┘  │
│        ▼                                            │ 读快照              │
│  ┌────────────────────────────────────┐             ▼                     │
│  │ SQLite (modernc.org/sqlite 纯Go)   │◀── 熔断(模型×key 组合粒度)       │
│  │ 实体/配置/请求日志/(可选内容日志)    │                                   │
│  └────────────────────────────────────┘                                   │
│  Web UI（React+AntD，go:embed 内嵌，随二进制分发）                            │
└──────────────────────────────────────────────────────────────────────────┘
          │                          │
          ▼                          ▼
   提供商 A（智谱）              提供商 B（任意 OpenAI 兼容）
   ├─ 密钥[key1..keyN]           ├─ 密钥[key1..keyM]
   └─ ...                        └─ ...
```

---

## 3. 数据模型

### 3.1 实体关系

```
Provider(提供商) 1──N ApiKey(密钥)
Provider 1──N Model(真实模型)
Model M──N ApiKey             ← model_key 关联表（带权重，须同提供商）
Model M──N ApiKey             ← model_key_ban 组合禁用记录（细粒度熔断）
Route(逻辑modelId) 1──N RouteTarget ──N──1 Model（带 weight）
```

> **熔断粒度是「模型 × 密钥」组合（`model_key_ban`）**：某个上游密钥对某个模型失效不等于整个
> 模型对所有密钥失效。模型的可用性是派生结论（绑定密钥是否全部被禁用，`store.ModelHealth`），
> 因此没有单一写入点，也不与路由（RouteTarget）绑定。

### 3.2 建表 DDL（SQLite 为基准，MySQL / Postgres 由 GORM AutoMigrate 翻译）

> **多后端口径**：schema 仍以 SQLite DDL 为基准文档。切换 `database.driver` 到
> mysql / postgres 时，实体表由 GORM AutoMigrate 按方言翻译（TEXT 列的 `DEFAULT ''`
> 与 TEXT 索引在 MySQL 非法，模型层已去除 text 列默认值、`virtual_key.key_value`
> 定长 varchar(191) 承载唯一索引）；`content_log` 因体积大不走 AutoMigrate，由
> `Dialect.contentLogDDL()` 按方言手写建表（MySQL 把 `idx_cl_time` 内联进建表语句）。
> 上面的 DDL 摘要仅供理解实体关系，实际列类型以运行时迁移为准。

```sql
-- 提供商
CREATE TABLE provider (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  name        TEXT NOT NULL UNIQUE,
  base_url    TEXT NOT NULL,                      -- 如 https://open.bigmodel.cn/api/paas/v4
  proxy_url   TEXT NOT NULL DEFAULT '',
  timeout_ms  INTEGER NOT NULL DEFAULT 120000,    -- 单次尝试的"首字节超时"
  remark      TEXT NOT NULL DEFAULT '',
  header_profile TEXT NOT NULL DEFAULT '',        -- 客户端模拟请求头 JSON 对象
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

-- 密钥
CREATE TABLE api_key (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id INTEGER NOT NULL REFERENCES provider(id) ON DELETE CASCADE,
  key_value   TEXT NOT NULL,                      -- 明文存储（本地工具），UI 脱敏展示 + 显式明文查看按钮
  name        TEXT NOT NULL DEFAULT '',            -- 名称（新增必填、同提供商内唯一）：日志/统计/模型绑定处的回显标识
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

-- 真实模型（type 决定端点家族，protocol 决定上游调用格式；禁用粒度在 model_key_ban）
CREATE TABLE model (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  provider_id    INTEGER NOT NULL REFERENCES provider(id) ON DELETE CASCADE,
  name           TEXT NOT NULL,                   -- 真实模型名，如 glm-4.6
  type           TEXT NOT NULL DEFAULT 'chat',    -- chat | embedding | rerank | image | tts | stt | video；非 chat 仅支持 completions 协议
  protocol       TEXT NOT NULL DEFAULT 'completions', -- completions(/chat/completions) | responses(/responses) | messages(/v1/messages) | gemini(generateContent)
  input_price    REAL NOT NULL DEFAULT 0,         -- 每 1M prompt token 价格（billing_mode=token）
  cached_price   REAL NOT NULL DEFAULT 0,         -- 每 1M 命中缓存输入 token 价格；<=0 回退输入价
  output_price   REAL NOT NULL DEFAULT 0,         -- 每 1M completion token 价格（billing_mode=token）
  per_call_price REAL NOT NULL DEFAULT 0,         -- 每次调用价格（billing_mode=per_call）
  billing_mode   TEXT NOT NULL DEFAULT 'token',   -- token | per_call
  price_currency TEXT NOT NULL DEFAULT 'USD',     -- 价格币种：仅 USD
  api_path       TEXT NOT NULL DEFAULT '',        -- 自定义 API 路径覆盖（空=按协议默认路径拼接）
  body_override  TEXT NOT NULL,                   -- 请求体覆盖 JSON（合并进出站请求体）
  notified_status TEXT NOT NULL DEFAULT '',       -- 通知去重：'' 或 'disabled'
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL,
  UNIQUE(provider_id, name)
);

-- 模型 × 密钥 多对多（密钥须与模型同提供商）
CREATE TABLE model_key (
  model_id INTEGER NOT NULL REFERENCES model(id) ON DELETE CASCADE,
  key_id   INTEGER NOT NULL REFERENCES api_key(id) ON DELETE CASCADE,
  weight   INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (model_id, key_id)
);

-- 逻辑路由
CREATE TABLE route (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  name       TEXT NOT NULL UNIQUE,                -- 逻辑 modelId，如 glm
  remark     TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

-- 路由目标
CREATE TABLE route_target (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  route_id INTEGER NOT NULL REFERENCES route(id) ON DELETE CASCADE,
  model_id INTEGER NOT NULL REFERENCES model(id) ON DELETE CASCADE,
  weight   INTEGER NOT NULL DEFAULT 1,
  UNIQUE(route_id, model_id)
);

-- 运行配置（key-value，全热生效；见 §9 配置清单）
CREATE TABLE app_config (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL                             -- JSON 编码
);

-- 请求日志（统计事实表，只增不改；无任何请求内容字段）
CREATE TABLE request_log (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id         TEXT NOT NULL,
  route              TEXT NOT NULL,               -- 逻辑 modelId
  model              TEXT NOT NULL,               -- 真实模型名
  provider           TEXT NOT NULL,
  key_id             INTEGER NOT NULL DEFAULT 0,  -- 命中的密钥 id（脱敏，不存 key 值）
  status             TEXT NOT NULL,               -- success | error | client_error
  error_code         TEXT NOT NULL DEFAULT '',    -- http 状态码 / timeout / connection_failed / all_backends_unavailable / ...
  error_body         TEXT NOT NULL DEFAULT '',    -- 上游错误体截断（≤2KB），诊断用；不含请求正文
  is_stream          INTEGER NOT NULL DEFAULT 0,
  prompt_tokens      INTEGER NOT NULL DEFAULT 0,
  completion_tokens  INTEGER NOT NULL DEFAULT 0,
  tokens_estimated   INTEGER NOT NULL DEFAULT 0,  -- 1=上游未返回 usage，为估算值
  audio_seconds      REAL NOT NULL DEFAULT 0,     -- STT 输入音频时长（秒）
  input_chars        INTEGER NOT NULL DEFAULT 0,  -- TTS 输入字符数
  ttft_ms            INTEGER NOT NULL DEFAULT 0,  -- 首 token 延迟（非流式=总耗时）
  total_ms           INTEGER NOT NULL DEFAULT 0,
  tps                REAL NOT NULL DEFAULT 0,     -- 流式输出速度 tok/s = completion/(total-ttft)；仅流式成功、非估算且生成窗口≥500ms 时记录，否则 0
  cost               REAL NOT NULL DEFAULT 0,     -- 按 model 价格计算
  retries            INTEGER NOT NULL DEFAULT 0,  -- 本次请求发生的目标/key 转移次数
  created_at         INTEGER NOT NULL
);
CREATE INDEX idx_rl_time       ON request_log(created_at);
CREATE INDEX idx_rl_route      ON request_log(route, created_at);
CREATE INDEX idx_rl_model      ON request_log(model, created_at);
CREATE INDEX idx_rl_provider   ON request_log(provider, created_at);
CREATE INDEX idx_rl_key        ON request_log(key_id, created_at);

-- 单次尝试日志（一次客户端请求可含多跳重试，每跳一行；最终落客户端的结果在 request_log）
CREATE TABLE request_attempt (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  request_id        TEXT NOT NULL,
  attempt           INTEGER NOT NULL,               -- 从 1 起
  route             TEXT NOT NULL,
  model             TEXT NOT NULL,
  provider          TEXT NOT NULL,
  key_id            INTEGER NOT NULL DEFAULT 0,
  status            TEXT NOT NULL,                  -- success | error | client_error
  http_status       INTEGER NOT NULL DEFAULT 0,
  error_code        TEXT NOT NULL DEFAULT '',
  error_body        TEXT NOT NULL DEFAULT '',       -- 上游错误体截断（≤2KB）
  latency_ms        INTEGER NOT NULL DEFAULT 0,
  ttft_ms           INTEGER NOT NULL DEFAULT 0,
  tps               REAL NOT NULL DEFAULT 0,      -- 该次尝试的流式输出速度（口径同 request_log.tps）
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  created_at        INTEGER NOT NULL
);
CREATE INDEX idx_ra_request ON request_attempt(request_id, attempt);

-- 每日统计预聚合（写入路径同步 UPSERT；查询优先走此表，当日/特殊维度回退 request_log 现算）
CREATE TABLE request_log_daily (
  day               INTEGER NOT NULL,               -- YYYYMMDD
  route             TEXT NOT NULL DEFAULT '',
  model             TEXT NOT NULL DEFAULT '',
  provider          TEXT NOT NULL DEFAULT '',
  status            TEXT NOT NULL DEFAULT '',
  total             INTEGER NOT NULL DEFAULT 0,
  success           INTEGER NOT NULL DEFAULT 0,
  errors            INTEGER NOT NULL DEFAULT 0,
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cached_tokens     INTEGER NOT NULL DEFAULT 0,
  audio_seconds     REAL NOT NULL DEFAULT 0,
  input_chars       INTEGER NOT NULL DEFAULT 0,
  cost              REAL NOT NULL DEFAULT 0,
  retries_sum       INTEGER NOT NULL DEFAULT 0,
  ttftb0..ttftb9    INTEGER NOT NULL DEFAULT 0,      -- TTFT 10 桶直方图（桶边界见 store.TTFTBucketBounds）
  totalb0..totalb9  INTEGER NOT NULL DEFAULT 0,      -- 总耗时 10 桶直方图（桶边界见 store.TotalBucketBounds）
  tpsb0..tpsb9      INTEGER NOT NULL DEFAULT 0,      -- 流式生成速度 10 桶直方图（tok/s，边界见 store.TPSBucketBounds；无有效样本的请求不入桶）
  updated_at        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, route, model, provider, status)
);

-- 内容日志（可选；成功捕获需全局开关；关闭时仅记转发失败；独立短保留期）
CREATE TABLE content_log (
  request_id             TEXT PRIMARY KEY,
  route                  TEXT NOT NULL,
  client_request_headers TEXT NOT NULL DEFAULT '',
  client_request_body    TEXT NOT NULL DEFAULT '',
  request_url            TEXT NOT NULL DEFAULT '',   -- 出站请求完整 URL（含 path/query；query 密钥参数值脱敏）
  request_headers        TEXT NOT NULL DEFAULT '',
  request_body           TEXT NOT NULL,
  response_headers       TEXT NOT NULL DEFAULT '',
  response_body          TEXT NOT NULL,              -- 非流式=完整body；流式=拼接的文本增量
  created_at             INTEGER NOT NULL
);
CREATE INDEX idx_cl_time ON content_log(created_at);

-- 视频生成任务映射（POST /v1/videos 提交成功后登记；轮询/下载按 video_id 回查上游）
CREATE TABLE video_task (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  video_id    TEXT NOT NULL UNIQUE,             -- 上游返回的任务 id
  route       TEXT NOT NULL,                    -- 提交时的逻辑路由名（诊断用）
  model_id    INTEGER NOT NULL,
  provider_id INTEGER NOT NULL,
  key_id      INTEGER NOT NULL DEFAULT 0,       -- 提交时命中的密钥
  created_at  INTEGER NOT NULL
);
```

---

## 4. 路由与负载均衡

### 4.1 选择算法（单次尝试的决策链）

```
① 解析客户端 model：
   先按逻辑路由名精确匹配 Route.Name；
   未命中且含 `/` 时，仅用第一个 `/` 拆成 provider/model，直达该提供商下的物理模型
   （模型名可含后续 `/`，如 openrouter/anthropic/claude-3.5-sonnet）。
   直达快照只有这一个目标，无加权、无路由级兜底。

② 命中后取候选 route_target 列表（直达路径即该物理模型）
   过滤：model.status == disabled 或 处于 cooldown 的目标 → 权重临时归零
   加权随机：r = rand(Σw)，顺序累减命中
   （LiteLLM simple-shuffle 同款语义；全被过滤 → §5.4 全不可用流程）

③ 命中 model → 取其绑定的候选 api_key 列表（模型与密钥须同提供商）
   过滤：disabled / cooldown 中的 key

④ 模型内密钥选择：等权轮询（每模型独立原子游标）；权重不等则加权随机
   该模型全部可用密钥失败后视为 hop 耗尽，回到②换目标
```

进行中请求持有当前配置快照（atomic.Pointer 加载的不可变视图），配置热替换不影响已开始的请求。

### 4.2 权重语义示例

路由 `glm`：

| 目标模型 | 权重 | 期望流量 |
|---|---|---|
| 智谱 / glm-4.6 | 7 | 70% |
| 智谱 / glm-4.5-flash | 3 | 30% |

glm-4.6 绑定 3 个企业 key，glm-4.5-flash 绑定 2 个轻量 key（各自模型内按权重分配；等权则轮询）。
glm-4.6 的 key 全部冷却时，glm-4.6 临时不可用，流量自然全部落到 glm-4.5-flash 上。

---

## 5. 失败处理与熔断

### 5.1 失败分类

| 上游表现 | 归因层级 | 处理 | 计入熔断 |
|---|---|---|---|
| 401 / 403 | key（密钥失效） | **立即禁用该 key**，`disable_reason` 记录，UI 告警 | 否（key 已禁用，无需阶梯） |
| 429 | key（限流） | key 短冷却：优先 `Retry-After`，缺省 60s | **否** |
| 超时 / 连接错误 / 5xx | 模型（上游故障） | **阶梯熔断**（5.2） | 是 |
| 4xx 其他（400 等） | 调用方 | 不重试不转移，直接透传给客户端，记 `client_error` | 否 |

### 5.2 模型×密钥组合的阶梯熔断状态机

> **粒度口径**：模型级与密钥级独立状态机已退役，禁用/熔断只发生在「模型+密钥」组合
> （`model_key_ban`）这一粒度上：可重试失败走阶梯冷却、连续失败达阈值转永久禁用；
> 组合成功即清零。下文沿用「模型级」的说法描述该组合状态机的阶梯行为。
> 密钥侧的 401/403 立即禁用、429 短冷却同样落在组合行上（见 §5.1）。

默认配置：阶梯 `30s, 1m, 3m`；禁用阈值 3（均可改，见 §9）。

```
             失败(超时/5xx/connection_failed)         失败                失败
  ┌──────┐ ──────────────────▶ ┌──────┐ ─────▶ ┌──────┐ ─────▶ ┌──────────┐
  │active│                     │cool30│         │cool60│         │ DISABLED │
  └──────┘ ◀─────────────────  └──────┘         └──────┘         └──────────┘
     ▲        半开探测成功          │   到期半开     │                │
     └────────────────(计数清零)────┴───探测────────┘          手动解禁(Web UI)
```

- 第 N 次连续失败 → 冷却 `ladder[min(N, len)-1]`；**连续失败 ≥ 阈值(3) → disabled**
  （默认参数下的实际序列：失败1→30s，失败2→1m，失败3→禁用；若把阈值调大，3m 档生效，末档自动重复）
- **冷却到期 = 半开**：恢复正常候选，下一次真实流量即探测；探测成功 → `fail_count` 清零回归 active；探测失败 → 阶梯继续升级
- **disabled 仅能手动恢复**：Web UI / `POST /api/models/{id}/enable`；重启不丢（状态在 DB）
- 状态转移即时落库（本地 SQLite 写放大可忽略）

### 5.3 模型可达性（组合禁用的派生口径）

模型可达性 = 其绑定密钥中是否存在可用 key（组合行未禁用）。全部不可用 → 路由选择时跳过该模型。派生态不落库、不告警，组合行状态即事实来源；模型级 `disabled` 的派生判定与通知见 §8.4。

### 5.4 全部不可用（防阻断兜底）

某路由所有目标模型均 disabled/cooldown 且无可用 key 时，返回：

```json
HTTP 503
{
  "error": {
    "code": "all_backends_unavailable",
    "message": "路由 'glm' 无可用后端：glm-4.6 已禁用（连续3次超时，最近错误: dial tcp ...）；glm-4.5-flash 冷却中（剩余42s）",
    "backends": [
      {"model": "glm-4.6", "status": "disabled", "reason": "连续3次超时，最近错误: dial tcp ..."},
      {"model": "glm-4.5-flash", "status": "cooldown", "retry_after_s": 42}
    ]
  }
}
```

明确告诉调用方**哪个后端因什么不可用**，而非无限挂起或含糊报错。记一条 `error_code=all_backends_unavailable` 的请求日志。

**路由级兜底模型**（`route.fallback_model_id`，路由 CRUD 各自配置，无全局开关）：

- 触发条件：路由模型 hop 全部耗尽（入口即无候选，或已尝试模型达到 `max_hops` / 没有更多目标）。兜底不计入 hop
- 兜底模型必须与路由端点协议/类型匹配（创建/更新时校验，口径同目标模型）；mcp 路由不支持兜底
- 兜底为单次尝试、不重试：`PickFallback` 按该模型密钥权重选一把未禁用组合（等权轮询），失败就地终结
- 命中时记 `request_log.is_fallback=1`（统计口径：fallback_count / fallback_rate 不变）
- 兜底下沉到路由级（`routes.fallback_model_id`），不存在全局 fallback 配置项

---

## 6. 请求生命周期与重试

```
收到请求
  ├─ 解析逻辑 modelId（body.model）→ 未配置 → 404 model_not_found
  ├─ 转移预算检查（max_hops 默认 3 个路由模型）
  ├─ 【尝试】选目标模型 → 耗尽该模型全部可用 key → 改写 body.model 为真实模型名 → 转发
  │    ├─ 首字节前失败（超时/connection_failed/5xx/429/401/403）
  │    │     ├─ 按 §5 归因更新状态
  │    │     ├─ 429/401/403/5xx/超时 → 先换同模型下一把 key；该模型密钥全部失败后才消耗一个模型 hop
  │    │     │    转移顺序：同模型全部 key → 下一个目标模型
  │    │     └─ 4xx 其他 → 透传错误给客户端，结束
  │    ├─ 首字节到达（流式：首个 SSE data；非流式：响应完整）
  │    │     ├─ 记录 ttft_ms —— ⚠️ 从此不可再换后端重试
  │    │     └─ SSE 逐块透传给客户端，边转发边累计 token
  │    │        收尾按 completion/(total-ttft) 计算流式速度 tps
  │    └─ 流中途上游断开：无法重试，记 error(stream_broken)。成功必须看到结束信号（OpenAI `[DONE]`/最终 usage、Anthropic `message_delta.stop_reason`、Responses `completed`）；仅有 token（如 Anthropic `message_start.usage`）不够。客户端取消未完成的流记 `client_disconnected`，不计入熔断。
  └─ 收尾：写 request_log（成功/失败均写），更新 key.last_used_at、成本计算
```

要点：

- **重试窗口 = 收到首字节之前**。一旦开始向客户端吐流，错误只能就地终结（LLM 代理标准做法）
- 每次尝试独立计时：`provider.timeout_ms` 约束"建连 + 首字节"；流式读取阶段设 300s 空闲超时兜底
- token 统计：流式请求自动注入 `stream_options.include_usage=true` 获取上游精确 usage（可按提供商关闭）；上游不给则按 字符数/4 估算并标记 `tokens_estimated=1`
- `retries` 字段记录本次请求消耗的失败尝试次数（不含最终成功那一跳），用于报表观察后端质量；`breaker.max_hops` 限制的是尝试过的不同路由模型数，不是 attempt 次数

---

## 7. API 设计

第一级 HTTP 命名空间：

| 前缀 | 用途 |
|---|---|
| `/v1/*` | 模型调用（OpenAI 兼容代理，虚拟密钥鉴权） |
| `/api/*` | 管理台前端请求后端的 REST |
| `/portal/*` | 虚拟密钥只读门户（页面 + `/portal/api/*` 按密钥鉴权的只读 REST） |
| `/manage/*` | 管理台页面（React SPA）；`GET /` 302 到 `/manage/` |

### 7.1 代理面（OpenAI 兼容，虚拟密钥鉴权）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v1/chat/completions` | 聊天补全，支持 `stream:true` SSE |
| POST | `/v1/embeddings` | 文本向量化（OpenAI embeddings 格式） |
| POST | `/v1/rerank` | 文档重排（Cohere rerank 骨架） |
| POST | `/v1/images/generations` | 生图（OpenAI Images 格式，缓冲式直通，`stream` 原样透传） |
| POST | `/v1/audio/speech` | 语音合成 TTS（OpenAI Audio Speech；二进制或 SSE 流式透传） |
| POST | `/v1/audio/transcriptions` | 语音识别 STT（OpenAI Audio Transcriptions；multipart 入站） |
| POST | `/v1/videos` | 视频生成提交（OpenAI Videos/Sora 格式，直通；异步任务，见下） |
| GET  | `/v1/videos/{id}` | 轮询任务状态（按 `video_task` 回查，不落新日志） |
| GET  | `/v1/videos/{id}/content` | 下载成片（按 `video_task` 回查，流式透传字节） |
| GET  | `/v1/models` | 返回所有逻辑路由名（客户端模型列表） |

上游鉴权：代理替换 `Authorization: Bearer <选中的key>`，客户端无需带真实 key。

**端点协议标准说明**（各端点家族跟随的业界事实标准）：

| 端点 | 标准 | 出站路径（baseURL 已含版本前缀，如 `https://api.openai.com/v1`） |
|---|---|---|
| `/v1/chat/completions` | OpenAI Chat Completions —— 官方规范，全行业事实标准 | `baseURL + /chat/completions`（anthropic/responses 协议模型走各自路径） |
| `/v1/embeddings` | OpenAI Embeddings —— 请求/响应格式被 OpenAI/vLLM/Ollama/硅基流动等广泛复制的的事实标准 | `baseURL + /embeddings` |
| `/v1/rerank` | Cohere Rerank 骨架（`{model, query, documents, top_n}` → `results[].relevance_score`）—— OpenAI 无此 API，无官方标准；Jina/硅基流动/vLLM/HF TEI 均近似该形状但字段细节不一 | `baseURL + /rerank` |
| `/v1/images/generations` | OpenAI Images API —— 事实标准，智谱 CogView、Azure OpenAI、硅基流动、OpenRouter Unified Image API 同形状 | `baseURL + /images/generations` |
| `/v1/audio/speech` | OpenAI Audio Speech —— JSON 入、音频字节或 SSE 出；兼容端点（Groq/OpenRouter/SiliconFlow）同形状 | `baseURL + /audio/speech` |
| `/v1/audio/transcriptions` | OpenAI Audio Transcriptions —— multipart `file`+`model` 入、JSON/文本出 | `baseURL + /audio/transcriptions` |
| `/v1/videos` | OpenAI Videos（Sora）—— `{prompt, size, seconds}` 入、任务对象 `{id, status}` 出；跨厂商无标准（Runway/Gemini 路径与字段均不同），故直通不转换 | `baseURL + /videos` |
| `/v1/videos/{id}` | 任务回查：按提交时登记的 `video_task` 定位提供商×密钥，GET 透传 JSON | `baseURL + /videos/{id}` |
| `/v1/videos/{id}/content` | 成片下载：同上，透传 `Content-Type` 与字节流 | `baseURL + /videos/{id}/content` |

实现约定：

- **模型按 `type` 归属端点**：路由内只有同类型后端会被选中（embedding 请求绝不落到 chat 模型上）；请求体仅重写 `model` 字段（逻辑路由名 → 物理模型名），其余字段与响应体**原样直通**——rerank 无标准可归一，改写必踩厂商字段差异（vLLM 另有 `/v2/rerank`、Jina 多 `instruction`、`top_n`/`top_k` 混用），故不做任何转换。音频与视频端点同样只改 `model` + 合并 `body_override`。
- **usage 提取（尽力而为）**：embeddings 读 `usage.prompt_tokens/total_tokens`；rerank 依次尝试 `meta.tokens` → `meta.billed_units` → `usage.total_tokens`；images 读 `usage.input_tokens/output_tokens`（OpenRouter 形状 `prompt_tokens/completion_tokens` 兜底；按图计费的厂商如 CogView 无 token 用量记 0）。TTS 按输入字符数记录（`input_chars`，仅统计用）；STT 优先读上游 `usage.seconds` / `duration`，否则解析 WAV/MP3/FLAC/M4A/Ogg 容器头。视频读任意形态的 `seconds`（字符串或数字）记入 `audio_seconds`（仅统计用）。
- **流式**：embeddings/rerank 忽略 `stream` 字段（业界均无流式语义）；images 将 `stream` 原样透传（上游 gpt-image 系可能返回 SSE 渐进预览），网关为缓冲式转发，响应体与 Content-Type 原样回写，流式响应 usage 记 0。TTS 出站按上游 `Content-Type` 流式透传（`audio/*` 或 `text/event-stream`）；STT 入站全缓冲（`file` 是 multipart 首 part，目标 URL 依赖 `model`）。视频提交为缓冲式 JSON；下载为字节流透传。typed 端点同样走失败转移/熔断/统计/request_log 全链路（视频轮询/下载除外：它们是任务回查，不走选择器、不落 `request_log`），网关自身错误统一以 OpenAI error envelope 返回。
- **视频任务映射**：`GET /v1/videos/{id}` 无法携带 `model`，故提交 2xx 且响应含 `id` 时写入 `video_task`（`video_id` 唯一，重复提交覆盖落点、不改 `created_at`）。未知 id 一律 404，绝不带密钥转发（否则网关退化为开放代理）。`video_task` 跟随 `log.retention_days` 清理，也随 `POST /api/maintenance/clear-logs` 清空。
- **出站路径版本段**：base 由用户填写且必须自带版本前缀（OpenAI 式 `/v1`、智谱 `/v4`），出站一律 `baseURL + /<resource>`：chat `/chat/completions`、messages `/messages`、responses `/responses`、typed `/embeddings` `/rerank` `/images/generations` `/audio/speech` `/audio/transcriptions` `/videos`。网关不推断版本段，故 base 填 `https://api.anthropic.com/v1` 得到 `.../v1/messages`，填 `https://api.anthropic.com` 得到 `.../messages`。

### 7.2 管理面（`/api/*`，按启动层鉴权配置受保护，见 §9.1）

```
# 鉴权（公开端点，引导登录页）
GET   /api/auth-info                    # {"mode":"password"|"open"}，登录页据此渲染表单
POST  /api/login                        # {username,password} → 签发 7 天滑动会话 {token,expires_at}
POST  /api/logout                       # 撤销当前 Bearer 会话
# 管理面放行凭据：Authorization: Bearer <会话令牌> | Basic base64(账号:密码)
# 代理面 /v1/* 一律虚拟密钥鉴权：Authorization: Bearer vk-xxx（管理台"虚拟密钥"页创建），
#   401 附 WWW-Authenticate；虚拟密钥是 /v1 唯一凭据，管理账号密码不用于调用

# 实体 CRUD（均为标准 REST，保存后配置快照原子重建、即时生效）
GET/POST         /api/providers            PUT/DELETE /api/providers/{id}
GET/POST         /api/keys                 PUT/DELETE /api/keys/{id}     # 新增单个 key（名称必填、同提供商内唯一）；GET ?reveal=1 返回明文
GET/POST         /api/models               PUT/DELETE /api/models/{id}
GET/POST         /api/routes               PUT/DELETE /api/routes/{id}

# 配额告警渠道（软告警，见 §8.3）
GET/POST         /api/notify-channels      PUT/DELETE /api/notify-channels/{id}
POST             /api/notify-channels/test            # 未保存草稿的发送测试，返回 {ok,status_code,latency_ms,error}
POST             /api/notify-channels/{id}/test       # 已保存渠道的发送测试，结果写回渠道的 last_*

	# 通知中心（站内通知，见 §8.4）。只读 + 标记/删除，没有创建入口——通知由系统产生
	GET              /api/notifications?unread=1&page=1&size=20   # {total, unread, items}；size 上限 200、默认 20；管理台看见全部
	GET              /api/notifications/unread-count              # {unread}，顶栏角标轮询用
	POST             /api/notifications/{id}/read                 # 单条已读（只标记管理台）；id 不存在返回 404
	POST             /api/notifications/{id}/unread
	POST             /api/notifications/read-all                  # {updated}
	DELETE           /api/notifications/read                      # 清空管理台已读的事实，未读不动
	DELETE           /api/notifications/{id}
	# 门户只读（VK 鉴权，见 §8.4）：配额只看自己的，模型只看白名单路由用得到的；不提供标记与删除
	GET              /portal/api/notifications
	GET              /portal/api/notifications/unread-count

# 健康与恢复
GET              /api/health               # 全量状态：模型熔断态、key 态、冷却倒计时
POST             /api/models/{id}/enable   # 手动解禁（重置 fail_count/status）
POST             /api/models/{id}/disable
POST             /api/models/{id}/test-keys  # 逐密钥并发探测：返回绑定全部 key 的成功/耗时/错误/当前状态
# 密钥启停无独立端点：PUT /api/keys/{id} 可改 name/key_value/status（回传脱敏值则不修改 key_value）

# 统计查询（费用统一为 USD）
GET  /api/stats/overview?from=&to=            # 总次数/成功率/token/费用/平均TTFT/平均耗时/p95（优先走每日预聚合）
GET  /api/stats/timeseries?dim=&from=&to=&bucket=1h   # 时间桶聚合；points 含 avg_ttft_ms/avg_total_ms/avg_tps
GET  /api/stats/breakdown?dim=&from=&to=     # 按维度分组聚合（含错误率、token、费用、延迟分位）；dim: route|model|provider|key|status|error_code

# 请求日志
GET  /api/logs?route=&model=&status=&from=&to=&page=&size=
GET  /api/logs/{request_id}/content           # 查看捕获的请求/响应体与出站请求 URL（request_url）；关闭时失败请求仍可能有记录

# 配置
GET/PUT  /api/settings                        # §9 全部配置项；保存即热生效

# 维护
POST /api/maintenance/cleanup                 # 立即按保留期清理过期日志；返回 {"deleted":{"request_log":N,…}}
POST /api/maintenance/clear-logs              # body {"confirm":true}；清空请求日志/尝试日志/内容捕获/视频任务映射（每日统计保留）
POST /api/maintenance/clear-stats             # body {"confirm":true}；清空请求日志/尝试日志/每日统计（内容日志保留）
```

---

## 8. 统计与隐私

### 8.1 记录维度

每条 `request_log` = 一次**最终落到客户端的请求**（内部重试不单独立行，跳数记在 `retries`）。

| 维度 | 来源字段 |
|---|---|
| 时间 | created_at（支持任意时间窗、bucket 聚合） |
| 逻辑模型 | route |
| 真实模型 / 提供商 | model / provider |
| 密钥 | key_id（可算单 key 错误率、使用倾斜） |
| 成败 | status（success/error/client_error）+ error_code |
| token | prompt_tokens / completion_tokens / cached_tokens / tokens_estimated |
| 延迟 | ttft_ms（首 token）/ total_ms / tps（流式输出速度，tok/s） |
| 费用 | cost（按 model 价格表计算，未配价格则为 0） |
| 重试 | retries |

**计费模式**：`model.billing_mode` 为 `token`（缺省/历史行）或 `per_call`。按量：`cost = 未命中输入 × input_price + 命中输入 × cached_price + cache_creation × input_price×1.25 + 输出 × output_price`（单价均为每 1M token，USD）。按次：成功调用记 `per_call_price`，失败/客户端错误为 0，忽略 token 用量。估算 usage（上游未回 token）cost=0，且不结算虚拟密钥预算。虚拟密钥用量结算用「换桶与入账同一条更新」：日/月两个窗口各自 `CASE WHEN window = 当前 THEN used ELSE 0 END + cost`，任一侧超限则整笔不入账；崩溃遗留的 `pending` 行在 `store.Open` 改成 `error(interrupted)`，不入日聚合、不结算 VK。展示最多 4 位小数，超出直接截断。

**缓存命中计费**（仅 `billing_mode=token`）：`cached_tokens` 单价取 `model.cached_price`，未配置（0 或负值）回退 `input_price`。落库口径统一为 inclusive：`prompt_tokens` 含 cache_read 与 cache_creation，计费时先扣除再按各自单价。Anthropic `cache_creation_input_tokens` 默认按输入价 × 1.25（5m cache write 官方倍率）。

统计查询优先走每日预聚合表 `request_log_daily`（写入路径同步 UPSERT，`day × route × model × provider × status` 粒度 + 10 桶延迟直方图与 10 桶生成速度直方图，均值/p95 由桶反查）。仅当 `from`/`to` 覆盖完整本地自然日时走日聚合，否则（Dashboard「最近 24 小时」、任意子日窗）回退明细表，避免把滚动窗放大成昨天+今天两整天。`pending` 不入日聚合；`errors` 只计 `status='error'`（`client_error` 计入 total 但不计 errors）。延迟类指标只统计成功行。日键按进程本地时区（`strftime(..., 'localtime')`），fallback 计数用 `DayStartUnix`/`NextDayStartUnix` 换算半开区间，不能把 `yyyymmdd` 当 unix 秒。p95 自低桶累加定位所在桶后，按桶内均匀分布线性插值出具体值（开区间尾桶以末边界 ×2 作插值上界）；TPS p95 走浮点分位，不截成整数。总览/分布/时间序列均接受 `route`/`model`/`provider`/`status` 过滤。请求级 TPS 用最终成功那一跳的生成窗口（`attempt.latency - ttft`），不是端到端墙钟。


### 8.2 隐私设计

- `request_log` **表结构上不存在任何请求/响应正文**——错误场景仅落 `error_code` + `error_body`（上游错误体截断至 2KB），默认物理上无法泄露
- 内容捕获：`capture.enabled` 只控制成功请求。关闭时默认记录真正转发失败（入站/出站全文进独立 `content_log`）；`all_backends_unavailable`（未实际出站）无论开关都不记。路由白名单对成功和失败同样生效。
- 内容日志独立保留期（`capture.retention_days` 默认 3 天，独立于 `log.retention_days`）；保留期由后台任务每小时自动清理落实（启动 30 秒后先跑一轮），也可经 `POST /api/maintenance/cleanup` 手动触发
- key 值仅存 `api_key` 表，日志与统计中只出现 `key_id`；内容捕获的出站请求 URL（`request_url`）同理——query 中命中 key/token/auth 等片段的参数值脱敏后再落库

### 8.3 软配额告警（用量阈值通知）

虚拟密钥的美元预算是**两个硬限窗口**（日限额 `daily_budget_usd`、月限额 `monthly_budget_usd`，任一窗口 `used >= limit` 时入口中间件直接返回 402）；本节描述叠加在其上的**软告警**：跨过阈值时主动通知，让人在限额被撞满之前介入。已用金额只记当前窗口（`daily_used_usd`/`monthly_used_usd` + 窗口键），过期窗口在同一条入账更新里清零；历史消耗从 `request_log` 按密钥汇总。

**核心取舍：当前档位不落库。** 告警档位是 `(日窗口 used/limit, 月窗口 used/limit, 生效阈值)` 取更高一档的纯函数（`store.AlertLevelOf`），管理台每次读接口实时推导，不读任何缓存列。落库的只有「已通知到哪一档」：

```sql
-- virtual_key 的告警三列（避免动热路径上的其他列）
ALTER TABLE virtual_key ADD COLUMN warn_threshold_pct INTEGER NOT NULL DEFAULT 0; -- 0=继承全局
ALTER TABLE virtual_key ADD COLUMN notified_level    INTEGER NOT NULL DEFAULT 0; -- 已通知过的最高档位
ALTER TABLE virtual_key ADD COLUMN notified_at       INTEGER NOT NULL DEFAULT 0; -- 最近通知时间

-- 通知渠道（软告警的出站目标）
CREATE TABLE notify_channel (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  name         TEXT NOT NULL,
  type         TEXT NOT NULL DEFAULT 'webhook',   -- webhook | feishu | dingtalk | wecom | slack
  url          TEXT NOT NULL,
  secret       TEXT NOT NULL DEFAULT '',          -- 飞书/钉钉加签密钥
  headers      TEXT NOT NULL DEFAULT '',          -- 自定义请求头 JSON 对象文本
  enabled      INTEGER NOT NULL,                  -- 刻意无 SQL 默认值：GORM 对带默认值的字段会跳过零值插入
  last_status  TEXT NOT NULL DEFAULT '',          -- ok | error，最近一次投递结果
  last_error   TEXT NOT NULL DEFAULT '',
  last_sent_at INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER, updated_at INTEGER
);
```

档位定义与判定口径（日、月两个窗口各自判定，取更高档）：

| 档位 | 条件 | 含义 |
|---|---|---|
| 0 正常 | `used < limit × warnPct%` | — |
| 1 预警 | `used/limit ≥ warnPct%` | 接近上限 |
| 2 超限 | `used >= limit` | 硬限已生效，请求返回 402 |

超限用 `used >= limit` 直接比较而非按百分比判等：费用是浮点累加，`9.999999999999998/10` 这类值按百分比判 100% 会漏判；`CheckVKBudget` 的硬限判定用的就是 `>=`，**两处口径必须一致**，否则通知文案会与实际放行行为打架（有 `TestAlertLevelMatchesBudgetGate` 锁定）。额度 `<= 0` 表示该窗口不限额，两边都按无限制处理。

**扫描与去重**：`internal/notify.Checker` 常驻 goroutine，固定 30s 步长轮询、按 `quota.check_interval_s` 判断是否到点（不重建 ticker，故改配置即时生效）。每轮对每个有额度的密钥：派生档位 **高于** `notified_level` 才宣告，**低于**则什么都不做（派生值本就实时正确，写库只会引入不一致）；相等且 `quota.repeat_interval_h > 0` 时按间隔重复提醒。写库推进用 CAS（`SetVKNotifiedLevelIf`，`WHERE notified_level=? AND notified_at=?`）：读到旧档位之后、回写之前，管理员提额触发的重新武装可能已把它归零，无条件覆盖会永久压住该密钥。

**「宣告」= 写一条站内通知**（见 §8.4），写成功才推进档位；写失败不推进、下轮重试，事件不会静默丢失。外发渠道只是尽力而为的旁路：

| 情形 | 旧行为 | 现行为 | 理由 |
|---|---|---|---|
| 无启用渠道 | 什么都不做，档位不推进（配好渠道后补发） | 照常写站内通知并推进档位 | 站内通知是「记录」；没有外发目标时更该留下事实，否则用户永远看不到配额事件 |
| 渠道全部失败 | 不推进档位，下轮重试 | 已写站内通知即推进；失败另记一条 `quota.delivery_failed` | 一元状态无法同时表达「站内已记」与「外发待重试」，且重试收益（5 分钟后再 ping 一次）小于新增一套待投递状态的成本。失败可观测性由渠道行的 `last_status/last_error` 与 `delivery_failed` 通知共同保证 |

**重新武装**（回答「预警发过之后用户提额，还会不会再通知」）：窗口已用金额单调不减（结算只做加法，唯一归零路径是换桶/重置预算），所以占比回落只可能来自用户提额或重置预算——恰好就是该重新武装的动作。因此归零只发生在**显式写路径**：`UpdateVirtualKey`（仅当日限额、月限额或阈值实际变化时）与 `ResetVirtualKeyBudget`，另有 `PUT /api/settings` 全局阈值**上调**时清继承全局阈值的密钥（`store.RearmInheritedQuotaAlerts`）。只改名称/状态/路由授权不归零，避免无谓重发。由于走的是 API 写路径而非扫描，告警总开关关闭期间同样正常归零，不存在「关掉再打开后档位陈旧、该通知不通知」的坑。

**投递**：单次尝试不重试，10s 超时，非 2xx 记为失败；飞书/钉钉/企业微信在加签错误等情况下返回 **HTTP 200 + 业务错误码**，必须解析响应体判失败，否则「发送测试」按钮形同虚设。结果写回渠道行的 `last_*` 三列，让管理台一眼看出告警有没有真的发出去。

### 8.4 通知中心（站内系统通知）

管理台顶栏铃铛 + 未读角标，抽屉内查看系统事件，支持已读/未读/删除。事件类型是自由字符串，新增类型不用改表：

| type | 级别 | 触发 |
|---|---|---|
| `model.disabled` | error | 某模型**全部**绑定密钥都被永久禁用 |
| `model.recovered` | info | 该模型从「全禁用」回到可用 |
| `quota.warn` | warning | 虚拟密钥用量跨过预警阈值（§8.3） |
| `quota.exceeded` | error | 虚拟密钥用量用满额度（§8.3） |
| `quota.delivery_failed` | warning | 配额告警的外发渠道投递失败 |

```sql
CREATE TABLE notification (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  type       TEXT NOT NULL,                     -- 见上表
  level      TEXT NOT NULL DEFAULT 'info',      -- info | warning | error
  title      TEXT NOT NULL,
  body       TEXT NOT NULL DEFAULT '',
  subject    TEXT NOT NULL DEFAULT '',          -- "model:12" / "vk:3" / "channel:2"，也是可见范围的依据
  created_at INTEGER
);
CREATE INDEX idx_notification_type ON notification(type);
CREATE INDEX idx_notification_subject ON notification(subject);
CREATE INDEX idx_notification_created_at ON notification(created_at);

-- 已读按受众分开：同一条事实管理台与每把密钥各自已读，互不影响。没有行 = 未读。
CREATE TABLE notification_read (
  notification_id INTEGER NOT NULL,
  audience        TEXT NOT NULL,                -- "admin" 或 "vk:<id>"
  read_at         INTEGER NOT NULL,
  PRIMARY KEY (notification_id, audience)
);

-- model 的通知去重列
ALTER TABLE model ADD COLUMN notified_status TEXT NOT NULL DEFAULT ''; -- '' 或 'disabled'
```

**谁能看见。** 事实只有一份，按 `subject` 决定受众：`vk:<id>` 只给这把密钥的门户和管理台；`model:<id>` 给管理台，以及白名单路由（含兜底模型）实际用得到该模型的密钥门户——不限路由的密钥等于全部路由；`channel:*` 等其余类型只给管理台（渠道投递失败是管理员的事）。门户不提供标记已读与删除。

**核心不变量：告警去重状态不放在通知表里。** 通知表是用户可删除的；若靠「查最近一条同 subject 的通知」判断是否需要再通知，用户删掉那条通知，下一轮扫描就会把它重新创建出来——删不干净。所以去重状态一律落在**被监控实体自己**的列上：

| 用户动作 | 去重状态 | 通知表 | 是否重发 |
|---|---|---|---|
| 读 / 未读 / 删除通知 | 不动 | 少一行 | **不重发** |
| 模型恢复可用 | `model.notified_status` 清空 | 新增「已恢复」一条 | 恢复后再次全禁用才发 |
| 密钥提额 / 改阈值 / 重置预算 | `virtual_key.notified_level` 归零（§8.3） | 新增下一条 | 再次跨线才发 |

**模型健康态是派生值。** 熔断的禁用粒度是 **模型×密钥组合**（`model_key_ban`），模型级 `disabled` 没有单一写入点，它是「绑定密钥全部被永久禁用」的聚合结论（`store.ModelHealth`，与 `/api/health` 共用同一套判定，避免两处漂移）。因此检测放在周期扫描里而非熔断调用点：`CheckModelHealth` 每 30s 步长都跑（判定只是几张表的全量读），只在 `disabled` 与其恢复这两个跃迁上记通知；`cooldown`（30s→1m→3m 自愈阶梯）与 `no_key`（未绑定 / 全部冷却中）刻意不记，否则会刷屏。这条路径也顺带覆盖了「管理员手动禁用模型」——手动禁用同样是写 `model_key_ban`。

配额类事件受 `quota.alert_enabled` 总开关管（关掉后站内与外发一起停，避免「关了还在记」）；模型类事件受 `notify.model_health_enabled` 管（站内通知只写本地库、不外发，故默认开）。

**保留**：通知只由低频事件产生，用固定条数上限兜住增长（`store.NotificationKeepRows = 500`，在既有的每小时清理循环里剪枝），不单独开保留期配置。

---

## 9. 配置清单（分层）

### 9.1 启动层 —— 本地 `config.yaml` + 命令行参数（重启生效）

启动时就要确定、运行期不变的配置放本地文件；数据库路径存在鸡生蛋问题，只能走命令行。

| 来源 | 项 | 默认值 | 说明 |
|---|---|---|---|
| 命令行 `--db` | SQLite 数据库路径 | `./data/omnigate.db` | 路径无法存进数据库自身；仅 `driver=sqlite` 时生效 |
| 命令行 `--db-driver` | 数据库类型 | 空（不覆盖） | 覆盖 `database.driver`（sqlite/mysql/postgres） |
| 命令行 `--db-dsn` | 远程库连接串 | 空（不覆盖） | 覆盖 `database.dsn` |
| 命令行 `--config` | 配置文件路径 | `./config.yaml` | 文件不存在时自动生成含注释的默认模板 |
| 命令行 `--host` | 监听地址 | 空（不覆盖） | 覆盖 `server.host`，优先级最高 |
| 命令行 `--port` | 监听端口 | 0（不覆盖） | 覆盖 `server.port`，优先级最高 |
| `config.yaml` → `server.host` / `server.port` | 监听地址/端口 | `127.0.0.1` / `17777` | 启动即需确定；dev 模式下 `start.sh` 用 `--host`/`--port` 固定 27777，vite 独立前端跑 27778 反代到本端口 |
| `config.yaml` → `admin.username` / `admin.password` | 管理账号密码 | `""`（关闭） | Web 登录 + /api 保护；用户名禁冒号；重启生效 |
| `config.yaml` → `database.*` | 数据库目标 | `driver: sqlite` | `driver`（sqlite/mysql/postgres）、`path`（sqlite 文件）、`dsn`（远程连接串）、`init_sql`/`init_sql_inline`（初始化 SQL）、`max_open_conns`/`max_idle_conns`/`conn_max_lifetime_s`（连接池） |

优先级：`--db`/`--db-driver`/`--db-dsn` 与 `--host`/`--port` > 环境变量 `DATABASE_*`/`SERVER_*` > config.yaml > 内置默认值。

**数据库后端与多实例**（`database.driver`）：

- 默认 SQLite 是单文件本地库；部署多个入口共用一套状态（配置、熔断、用量、日志）时，
  换 `driver: mysql` 或 `postgres` 并给 `dsn`。`Validate` 拒绝两件静默错配：
  driver=sqlite 却配了 dsn（会按本地文件跑起来）、远程驱动却没有 dsn。
- **初始化 SQL**：`init_sql`（文件列表）+ `init_sql_inline`（内联）在连接建立后、
  建表迁移之前按序自动执行——它要负责的正是「迁移之前就该存在的东西」（建库、装扩展、
  预置数据）。语句按方言切分（字符串/引号/注释/`$$` 函数体内的分号不是边界），逐条执行、
  失败立即中止启动。建议幂等（`IF NOT EXISTS` / `ON CONFLICT`）。
- **方言差异收口在 `Dialect`**（`internal/store/dialect.go`）：冲突子句
  （`ON CONFLICT … DO UPDATE/NOTHING` vs `ON DUPLICATE KEY UPDATE`，后者吞不下数据超长
  错误所以不用 `INSERT IGNORE`）、字符串拼接（`CONCAT()` vs `||`）、时间桶
  （`col - (col % ?)`——MySQL `/` 是小数除法）、回填日聚合的本地日历日表达式、
  `PRAGMA wal_checkpoint`（仅 SQLite）等。日聚合 upsert 与 content_log upsert 用
  「参数拼两遍」的写法规避各方言的 excluded/VALUES() 伪表差异。
- **实例标识 = 数据库目标（anchor）**：一个数据库就是一个实例。SQLite 沿用数据库文件
  绝对路径；远程库用**不含凭据**的 `driver://host:port/dbname`（解析不出时退回 DSN 的
  sha256 前缀）——anchor 进入 PID 文件名与开机自启实例名（unit/plist 文件名），绝不带密码。
  远程库的 PID 文件落在 `~/.omnigate/` 下而非数据库目录（那里不可写）。
- **远程库实例配置开机自启必须把 `database.dsn` 写进 config.yaml** 并通过 `--config` 注册：
  连接串不写进 systemd unit / launchd plist / Windows 注册表（明文）；只给命令行或
  环境变量的话，开机进程拿不到 DSN。
- 连接池默认值按驱动区分：SQLite 4/2（单文件写串行，连接多了互相等锁），远程库 20/10。

### 9.2 运行层 —— `app_config` 表（保存即热生效）

| key | 默认值 | 说明 |
|---|---|---|
| `breaker.cooldown_ladder` | `["30s","1m","3m"]` | 阶梯序列，末档重复 |
| `breaker.disable_threshold` | `3` | 连续失败禁用阈值 |
| `breaker.max_hops` | `3` | 单请求最多尝试的不同路由模型数；每个模型会先耗尽其可用密钥 |
| `retry.cooldown_s` | `60` | 429 缺省冷却（有 Retry-After 时优先） |
| `retry.statuses` | `[401,403,429,500,502,503,504]` | 可重试/触发处置的 HTTP 状态码 |
| `stream.idle_timeout_s` | `300` | 流式读取空闲超时 |
| `stream.inject_usage` | `true` | 自动注入 include_usage 获取精确 token |
| `capture.enabled` | `false` | 是否捕获成功请求；关闭时仍记转发失败 |
| `capture.routes` | `[]` | 路由白名单（空=全路由；对成功和失败同样生效） |
| `capture.retention_days` | `3` | 内容日志保留期 |
| `log.retention_days` | `0`（永久） | 请求日志保留期，0=不清理；>0 时每小时自动清理 |
| `affinity.enabled` | `false` | 会话亲和开关（同会话粘住上次成功模型，最大化上游缓存命中） |
| `affinity.headers` | `["X-Session-ID"]` | 会话 ID 请求头候选列表（按顺序取第一个有值的；均未传时按消息前缀哈希自动识别会话） |
| `affinity.ttl_s` | `3600` | 亲和记忆时长（秒） |
| `header_profile_presets` | `[]` | 客户端模拟请求头模板库（管理台"模板库一键插入"的数据源） |
| `debug.stream_log` | `false` | 调试模式：记录每次出站请求与每个 SSE 块（见 `docs/debug-mode.md`） |
| `audio.max_upload_mb` | `25` | STT 上传上限（MB），范围 1–200 |
| `quota.alert_enabled` | `true` | 配额类事件总开关（站内通知 + 外发渠道）；关掉后配额类连站内也不记 |
| `quota.warn_pct` | `80` | 全局预警阈值（%），范围 1–99；密钥可用 `warn_threshold_pct` 覆盖 |
| `quota.check_interval_s` | `300` | 告警扫描间隔（秒），范围 30–86400 |
| `quota.repeat_interval_h` | `0` | 同档位重复提醒间隔（小时），0=只在跨档位时通知一次 |
| `notify.model_health_enabled` | `true` | 是否把模型健康事件（全部密钥被禁用/恢复）记入通知中心 |

**启动引导**：首次启动自动建表、为运行层写入全部默认值、生成默认 config.yaml 模板。

---

## 10. Web UI 页面清单（React 18 + Ant Design 5 + ECharts，go:embed 内嵌，挂在 `/manage`）

| 页面 | 内容 |
|---|---|
| Dashboard | 今日请求量/成功率/token/费用卡片；TTFT 与耗时趋势图；后端健康卡片（熔断态一目了然，禁用项红色+解禁按钮） |
| 配置中心 | 左右布局：左侧提供商卡片（选中高亮、编辑/删除）；右侧 Tab = 模型 / 密钥，内容随左侧选中过滤。模型表单含上游协议（completions/responses/messages/gemini）+ 绑定密钥及权重 |
| 路由管理 | 逻辑 modelId CRUD + 目标模型加权编辑器（可视化权重占比条） |
| MCP 后端 | MCP Server CRUD + 路由关联 + 暴露工具白名单 |
| 虚拟密钥 | 消费者凭证 CRUD：限流（每小时请求数/并发）、日/月限额、按路由授权、用量统计与预算重置 |
| 统计报表 | 维度切换（路由/模型/提供商/key/状态）+ 时间范围；分位数延迟；错误码分布 |
| 请求日志 | 筛选列表；详情抽屉（元数据 + 捕获内容查看；成功未开捕获 / 全部实例无效时明确提示） |
| Playground | 对话（流式 Markdown、思考过程折叠）、Embedding、Rerank、生图四面板；挂载 MCP 路由即自动工具调用 |
| 设置 | 全部配置项表单；通知渠道管理（配额告警分区）；开机自启；版本与更新；危险操作（清空统计）二次确认 |
| 通知中心 | 顶栏铃铛 + 未读角标（30s 轮询未读数）；抽屉内列表支持只看未读、单条已读/未读/删除、全部已读、清除已读、按 subject 跳转到对应页面 |

**只读门户**（`/portal`，与 `/manage` 共用同一份前端产物，`main.tsx` 按路径分流）：虚拟密钥持有者用密钥登录，可看自己的仪表盘、模型广场（可调用的路由与模型、加权价格、curl 示例与一键测试）、MCP 页（可调用的 MCP 路由与工具清单）、自己的请求日志与配额通知；全站无任何写入口。

---

## 11. 技术栈与项目结构

| 组件 | 选型 | 理由 |
|---|---|---|
| 语言 | Go | 本细分领域 5 个独立项目（one-api/new-api/Bifrost/glide/BricksLLM）的共同验证 |
| HTTP | `net/http` + chi | 标准库够用，chi 提供轻量中间件 |
| ORM/存储 | GORM + modernc.org/sqlite | 纯 Go 无 CGO，交叉编译单二进制 |
| 热更新 | 写库后事件 → atomic.Pointer 快照替换 | 无锁读路径，进行中请求不受影响 |
| 协议适配 | `anthropic-sdk-go`（MIT，wire 类型+SSE 事件解析）+ `sashabaranov/go-openai`（Apache-2.0，OpenAI/Responses 类型） | 复用 SDK 类型而非手写结构体；映射表参考 one-api（MIT）；new-api（AGPL）仅作行为参考零拷贝 |
| 前端 | React 18 + Ant Design 5 + ECharts | 团队技术栈一致；产物 embed 进二进制 |
| 日志 | slog（结构化） | 标准库 |

```
OmniGate/
├── cmd/omnigate/main.go          # 启动引导：--db/--host/--port、建表、装配
├── internal/
│   ├── store/                     # SQLite/MySQL/Postgres 初始化、GORM 模型、迁移、方言收口
│   ├── config/                    # 启动层 YAML + app_config 读写 + 快照构建 + 热更新事件
│   ├── router/                    # 两级选择算法（模型→key）+ 会话亲和
│   ├── breaker/                   # 模型×密钥组合粒度的阶梯状态机 + 永久禁用
│   ├── proxy/                     # OpenAI 兼容转发、SSE 透传、重试转移、协议适配
│   ├── notify/                    # 配额告警扫描循环 + 通知渠道投递 + 站内通知渲染
│   ├── update/                    # 版本自检与一键自更新
│   ├── autostart/                 # 开机自启（systemd/launchd/注册表）
│   └── api/                       # 管理面 REST handlers + /v1 代理挂载 + 门户 REST
├── web/                           # React 源码（构建产物 embed）
├── docs/design.md
└── go.mod
```

---

## 12. 实施里程碑

| 阶段 | 内容 | 验收标准 |
|---|---|---|
| M1 脚手架 | 项目结构、建表迁移、实体 CRUD API、配置快照机制 | curl 完成 provider/key/model/route 全链路配置，保存即生效 |
| M2 代理核心 | 两级加权选择、转发、SSE 透传、token/延迟统计落库 | 两个不同真实模型按 7:3 分流（100 次采样偏差 <10%），流式可用 |
| M3 熔断重试 | 阶梯状态机、失败转移、全不可用报错、手动恢复 | mock 上游注入 超时/429/401 验证全部路径与状态转移 |
| M4 Web UI | React+AntD 8 个页面全部完成 | 浏览器完成全部管理操作与统计查看 |
| M5 收尾 | 内容捕获、保留期清理、单元/集成测试 | 覆盖选择算法与状态机的测试通过 |

测试策略：加权选择与熔断状态机走单元测试（表驱动）；转发/重试用 httptest 模拟上游注入 429/401/5xx/超时/流断开做集成测试。
