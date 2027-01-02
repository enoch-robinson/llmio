# 管理接口

管理接口位于 `/api` 下，用于配置提供商、模型、关联、密钥、配额、峰谷日历，以及读取日志与分析数据。

## 鉴权

使用部署时设置的管理员 `TOKEN`，不要用客户端 AuthKey 访问管理接口：

```http
X-LLMIO-Admin-Token: <TOKEN>
```

仅在专用头不存在时回退到 `Authorization: Bearer <TOKEN>`。专用头为空、重复或错误都会失败。留空 `TOKEN` 会关闭管理和推理鉴权，不能用于公网部署；按需隐私分析和 ChatGPT 授权还要求设置 `TOKEN`。代理与失败限流见[管理鉴权与反向代理](../README_cn.md#管理鉴权与反向代理)。

`/api/v1/models` 和 `/api/v1/model/*` 是模型发现接口，使用[推理鉴权](API-Access.md#鉴权)，不接受管理专用头。以下示例假定已设置环境变量 `TOKEN`，示例 ID 和上游凭据须替换为实际值。

## 响应格式

大多数接口返回统一信封：

```json
{
  "code": 200,
  "message": "success",
  "data": {}
}
```

错误时：

```json
{
  "code": 400,
  "message": "错误说明"
}
```

或者：

```json
{
  "code": 500,
  "message": "错误说明",
  "error": "错误说明"
}
```

注意：

- 部分参数错误与资源不存在使用 HTTP 200 返回，`code` 为 400 或 404。
- 鉴权失败或权限不足返回 HTTP 401/403。触发管理鉴权限流时返回 HTTP 429，按 `Retry-After` 指定的秒数等待。
- 内部错误返回 HTTP 500。
- 调用方应优先检查响应体中的 `code`，不要只看 HTTP 状态码。

分页接口返回：

```json
{
  "code": 200,
  "message": "success",
  "data": {
    "data": [],
    "total": 0,
    "page": 1,
    "page_size": 20,
    "pages": 0
  }
}
```

分页参数：

| 参数 | 说明 |
|---|---|
| `page` | 页码，从 1 开始。 |
| `page_size` | 每页条数。超出允许范围时返回参数错误。 |

## 监控与分析

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/version` | GET | 当前版本。 |
| `/api/metrics/granularities` | GET | 可用分桶档位。 |
| `/api/metrics/stats` | GET | 一次返回分析所需的全部切片。 |

`/api/metrics/stats` 查询参数：

| 参数 | 说明 |
|---|---|
| `from` / `to` | 时间范围。支持 Unix 秒、Unix 毫秒、RFC3339、`YYYY-MM-DD`、`YYYY-MM-DD HH:MM:SS`。 |
| `granularity` | `5m`、`15m`、`30m`、`1h`、`2h`、`6h`、`12h`、`1d`、`7d` 或 `auto`。 |
| `provider` | 提供商名称，逗号分隔多值。 |
| `model` | 上游模型 ID，逗号分隔多值。 |
| `name` | 请求名，逗号分隔多值。 |
| `status` | 状态，逗号分隔多值。 |
| `ua` | User-Agent，逗号分隔多值。 |
| `key_id` | AuthKey ID，逗号分隔多值。 |

不传 `from` / `to` 时默认回看 7 天。查询区间为 `[from, to)`，响应的 `range.from`、`range.to` 和 `generatedAt` 都是 Unix 毫秒。

消费统计结果时请先检查：

- `liveInFlight`：响应时本网关实例内存中的在途请求数，不受历史时间范围或筛选条件影响，不要将它加进 `kpi.total`。旧版服务没有此字段，不能用历史统计 `kpi.running` 替代。
- `truncated`：为 `true` 时只统计了时间窗内最近一批请求，不要据此推算完整周期增减。
- `kpi.costByCurrency` 和 `trend[].costByCurrency`：按请求时的币种和价格快照分别累计，例如 `{"CNY":8,"USD":6}`。包含有币种的零费用请求；没有已知币种时省略该字段。若 KPI 提供此映射，某时间桶缺少该币种或整个映射时，该币种在该桶的费用为 0。
- `kpi.unassignedCostCount`：缺少币种且费用非零的请求数，零时省略。这些费用不计入任何币种的汇总或趋势。
- `kpi.mixedCurrency`：为 `true` 时该窗口没有统一计价单位。`kpi.currency` 及 KPI、趋势、分组中的 `cost` 保留原有接口值以兼容旧客户端，未进行汇率换算，不能用于展示、排序或计算总价。旧服务标记混币但未返回分币种数据时，不展示合计；更早版本缺少此标志，无法据此判断是否混币。
- `kpi.finished`：成功率的分母，不计在途请求。为 0 时成功率不可用；无成功请求时延迟分位数也不可用。

## 提供商

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/providers/template` | GET | 提供商类型与配置模板。 |
| `/api/providers` | GET | 列表，支持 `name`、`type` 筛选。 |
| `/api/providers/models/:id` | GET | 拉取该提供商返回的模型列表。 |
| `/api/providers` | POST | 创建。 |
| `/api/providers/:id` | PUT | 更新。 |
| `/api/providers/:id` | DELETE | 删除，并删除其关联。 |

创建示例：

```bash
curl -X POST http://localhost:7070/api/providers \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "OpenAI 主账号",
    "type": "openai",
    "config": "{\"base_url\":\"https://api.openai.com/v1\",\"api_key\":\"sk-...\"}",
    "console": "https://platform.openai.com/usage",
    "proxy": "",
    "error_matcher": ""
  }'
```

`config` 是 JSON 字符串，不是对象。

更新提供商时，省略 `console`、`proxy` 或 `error_matcher` 会保留原值，传空字符串可清空。模型和提供商各自的名称在创建和改名时不得与同类未删除记录重名。

## 模型

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/models` | GET | 列表，支持 `search`、`strategy` 筛选。 |
| `/api/models/select` | GET | 本地模型选项，可用 `type` 按提供商类型筛选。 |
| `/api/models/select?with_counts=1` | GET | 在 `data` 数组的每个模型项中增加 `association_count`（关联数），无关联时为 `0`。 |
| `/api/models` | POST | 创建。 |
| `/api/models/order` | PATCH | 调整展示顺序。 |
| `/api/models/:id` | PUT | 更新。 |
| `/api/models/:id` | DELETE | 删除。 |

`GET /api/models/select?with_counts=1` 保留原有字段和顺序。`association_count` 统计未删除的关联记录，包含停用和备用关联，不是可用线路数。默认请求、`with_counts=0` 或带 `type` 的请求都不返回该字段（`type` 优先）。缺少字段不表示关联数为 `0`。

创建示例：

```bash
curl -X POST http://localhost:7070/api/models \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "gpt-4o-mini",
    "remark": "主模型",
    "max_retry": 3,
    "time_out": 60,
    "strategy": "lottery",
    "breaker": false,
    "prefer_direct": true
  }'
```

要求：

- 创建与更新均须显式传入正整数 `max_retry`（最大尝试轮数，含首次）和 `time_out`（秒）。省略或小于 `1` 会返回业务错误 `code=400`。
- `strategy` 为 `lottery` 或 `rotor`。
- `prefer_direct` 省略时按开启处理。

更新模型时，省略 `remark` 会保留原备注，传空字符串可清空。删除模型不会自动删除该模型下的关联。

## 模型与提供商的关联

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/model-providers` | GET | 列表，必须提供 `model_id` 查询参数。 |
| `/api/model-providers/status` | GET | 传 `model_id` 批量查询，返回以关联 ID 为键的对象，如 `{"7":[true,false],"8":[]}`。单条查询仍传 `provider_id`、`model_name`、`provider_model`，直接返回数组。两种方式均取最近 10 条非运行中记录，按时间从早到晚排列。 |
| `/api/model-providers/metadata` | GET | 返回模型能力与价格建议。需要 `provider_id`、`provider_model`。 |
| `/api/model-providers` | POST | 创建。 |
| `/api/model-providers/:id` | PUT | 请提交完整配置。省略能力标记、`backup`、价格、请求头或额外请求体会重置相应值；省略 `peak` 或传 `null` 会清空条款。 |
| `/api/model-providers/:id/status` | PATCH | 启用或停用。 |
| `/api/model-providers/:id` | DELETE | 删除。 |

`GET /api/model-providers/metadata` 是只读建议。`matched` 表示匹配到模型，并不意味着可直接采用报价。`price_reference_only: true` 表示价格只供参考，客户端不应自动写入；该字段为假时可省略。`source` 表示实际使用的目录，`provider_match_rule` 和 `match_rule` 分别说明提供商和模型的匹配依据。`input_price`、`cache_read_price`、`output_price` 为每百万 Token 价格，`null` 表示缺失，不能用 0 替代。`candidates` 需要用户明确采用。

关联的 POST 和 PUT 可传 `cache_session_policy`，返回字段为 `CacheSessionPolicy`。POST 省略时，ChatGPT OAuth 新关联默认 `affinity`（自动关联会话），其他供应商默认 `passthrough`。快速配置遵循相同的新建策略，复用已有线路时保留设置。PUT 省略时保留原值，旧空串仍视为关闭；切换到非 ChatGPT OAuth 供应商时自动关闭 `affinity`。显式传 `""` 或 `"passthrough"` 关闭。传 `null`、非字符串、未知值或在普通供应商上显式启用 `affinity` 返回业务码 400。

**ChatGPT OAuth 并发设置**：管理员通过 `GET /api/chatgpt` 读取 `authorized_at` 和 `concurrency_settings`。后者是原始配置，顶层 `concurrency`、`fast_concurrency` 等为当前有效值；例如未单独设置 Fast 时，顶层 Fast 上限跟随总上限。`active`、`fast_active`、`queued` 为实时计数。

`PUT /api/chatgpt/concurrency` 将原始设置的五个字段与当前 `authorized_at` 放在同一层完整提交。`concurrency`、`fast_concurrency`、`device_concurrency` 为 0–1024 的整数，0 不额外限制；`queue_size` 和 `queue_seconds` 为 1–1024 的整数，总上限为 0 时仍保存这两项但不排队。成功返回五个设置值并立即生效。缺项、无效值、账号未连接或授权已变更返回业务码 400；写入失败返回业务码 500，原设置不变。若网络中断，请先重新读取状态，核对设置后再操作。

仅管理员可为已连接的 ChatGPT 供应商批量开启自动关联。先调用 `GET /api/chatgpt/session-affinity?authorized_at=…`，使用当前账号的授权时间，返回 `count`、`revision`。范围是该供应商下尚未开启的全部未删除关联（包括停用和手动关闭的线路，排除已删除模型）。数量大于零且管理员确认后，调用 `POST /api/chatgpt/session-affinity`，提交同一 `authorized_at`、预览的 `revision` 和 `confirm: true`，返回 `updated`。只改变会话策略，不改变启用状态、权重或其他配置。授权或预览失效、未确认时返回业务码 400；请重新预览再确认，不要自动重试。

创建示例：

```bash
curl -X POST http://localhost:7070/api/model-providers \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{
    "model_id": 1,
    "provider_id": 1,
    "provider_name": "gpt-4o-mini",
    "tool_call": true,
    "structured_output": true,
    "image": false,
    "with_header": false,
    "backup": false,
    "weight": 3,
    "input_price": 0.15,
    "cache_read_price": 0.075,
    "output_price": 0.6,
    "currency": "USD",
    "customer_headers": {},
    "extra_body": {}
  }'
```

字段说明：

- `provider_name` 是历史命名，实际含义是「提供商模型」，不是提供商名称。
- 显式传入的 `weight` 必须是正整数。省略时，创建（`POST`）默认值为 `1`，更新（`PUT`）保持原权重。`0`、负数、小数和 `null` 都不是省略，会返回 `code=400`。停用请用状态接口。
- `backup` 为 `true` 时进入备用池。
- `customer_headers` 是字符串到字符串的映射。POST 和 PUT 拒绝重名的自定义请求头（忽略大小写和首尾空白），返回 HTTP 400，不回显值。已有冲突配置需删去重复项再保存；实际转发跳过冲突关联，连通性和能力测试也会拒绝该配置。
- `extra_body` 是任意 JSON 对象，会合并进上游请求体。
- `peak` 可选，结构见[峰谷计费](Peak-Billing.md)。

启用/停用：

```bash
curl -X PATCH http://localhost:7070/api/model-providers/1/status \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"status": false}'
```

## 密钥

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/auth-keys` | GET | 分页列表，支持 `search`、`status`、`allow_all`。 |
| `/api/auth-keys/list` | GET | 轻量选项。 |
| `/api/auth-keys` | POST | 创建。 |
| `/api/auth-keys/:id` | PUT | 更新。 |
| `/api/auth-keys/:id/status` | PATCH | 启用或停用。 |
| `/api/auth-keys/:id` | DELETE | 删除。 |

创建示例：

```bash
curl -X POST http://localhost:7070/api/auth-keys \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "项目 A",
    "status": true,
    "io_log": false,
    "allow_all": false,
    "models": ["gpt-4o-mini"],
    "expires_at": "2027-01-01T00:00:00Z"
  }'
```

`expires_at` 使用 RFC3339，执行前把示例日期换成未来的到期时间。省略或传 `null` 表示不设到期时间，更新时会清除原有到期时间。

建议显式提供 `status`、`allow_all`、`io_log`：

- `status`：创建时省略则默认停用（`false`），更新时省略则保留原状态。只有 `status=true` 的密钥才能通过鉴权。
- `allow_all`：创建时省略则按受限密钥鉴权，更新时省略则保留原设置。显式传 `false` 时必须提供非空 `models`。
- `models`：更新时省略或传 `null` 则保留原列表，传数组则替换原列表。要清空列表可传 `[]`，但不能同时传 `allow_all=false`。
- `io_log`：创建或更新时省略均按 `false` 处理。

创建响应中的 `data.Key` 是服务端生成的完整密钥。分页列表也会返回完整密钥，请按敏感信息处理。只需要选项时用 `GET /api/auth-keys/list`。全模型权限包含已发布的 ChatGPT 订阅模型，既有密钥也会生效。

## 日志

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/logs` | GET | 日志列表。 |
| `/api/logs/:id/chat-io` | GET | 单条日志的请求与响应正文。 |
| `/api/logs/cleanup` | POST | 手动清理。 |
| `/api/logs/cleanup/history` | GET | 清理历史。 |
| `/api/user-agents` | GET | User-Agent 去重列表。 |
| `/api/provider-models` | GET | 上游模型名去重列表。 |

普通 Responses 与 ChatGPT 订阅日志的 `prompt_tokens_details` 中，`cache_unreported: true` 表示没有有效的读取计数，此时不能将 `cached_tokens: 0` 视为零命中。`cache_write_tokens` 与 `cache_write_tokens_details` 的 `ttl_30m_tokens`、`ttl_12h_tokens` 缺失时不补零。订阅日志的 `cache_diagnostic.key_changed` 仅在能比较时返回，表示本次转发是否增删或更改缓存键，不包含键值。

普通 Responses 日志在 `prompt_tokens_details` 内另有以下可选字段，旧日志缺失不表示否：

- `cache_invalid: true` 表示读取计数格式、范围或与写入量的关系异常，优先于 `cache_unreported` 显示，不用作零命中。完整计量快照可替换旧值；无效的补充读数不会覆盖此前有效的读数。
- `stream_terminal` 为 `completed`、`incomplete`、`failed` 或 `unconfirmed`。这是观察到的响应事件，不等于传输状态。无终态的正常 EOF 不推断完成，兼容线路的 HTTP 交付仍可能成功；传输失败时可能已有完成事件和可用计量。
- `responses_diagnostic` 的 `key_present`、`upstream_key_present`、`key_changed` 只描述本跳；`session_header_present`、`session_source`（`body`、`header`、`root`、`random`、`custom`、`mixed`、`none`）、`random_fallback` 描述已识别的出站会话头。`previous_key`、`previous_header`、`tools`、`instructions`、`reasoning` 比较同一范围的上次出站，可能为 `same`、`different`、`absent`（两次均无）或 `unknown`；`history` 还可为 `append`，不使用 `absent`。没有基准时省略比较字段。详见[诊断范围](Logs-and-Compare.md#无-io-的-responses-诊断)。

`GET /api/chatgpt/usage` 的每个 `periods[]` 返回 `cache_reported_input`（有效上报缓存读取量的输入 Token 总数）。`cached / cache_reported_input` 表示已计量部分的命中率，`cache_reported_input / input` 表示计量覆盖率。分母为零时对应比率未知。

`/api/logs` 查询参数：

| 参数 | 说明 |
|---|---|
| `provider_name` | 提供商名称，逗号分隔多值。 |
| `provider_model` | 上游模型 ID，逗号分隔多值。 |
| `name` | 请求名，逗号分隔多值。 |
| `status` | 状态，逗号分隔多值。 |
| `style` | 客户端协议，逗号分隔多值。 |
| `auth_key_id` | AuthKey ID，逗号分隔多值。 |
| `ua` | User-Agent，逗号分隔多值，精确匹配。 |
| `ua_exact` | 日志与 `/api/metrics/stats` 均支持。每个参数表示一个完整的 User-Agent，保留逗号和首尾空格。多选时重复传参，忽略空串；存在非空值时优先于 `ua`。 |
| `from` / `to` | 可分别指定，格式同 `/api/metrics/stats`，按 `created_at` 左闭右开筛选；不传则不限制时间。 |
| `trace_id` | 精确匹配。 |
| `session_id` | 精确匹配。 |
| `id` | 精确匹配。 |
| `page` / `page_size` | 分页。 |

`total`、`pages` 和 `page_size` 只描述已落库日志。任一时间边界存在时只返回已落库日志，与分析页口径一致。不带时间范围时，第一页在 `data` 数组开头额外附带至多 100 条匹配的在途请求（ID 降序），不占历史分页名额；`inflight_total` 是匹配的在途总数，其余页和指定时间范围时为 0。请按 `pages` 翻页，而不是按数组长度判断下一页。

手动清理：

```bash
curl -X POST http://localhost:7070/api/logs/cleanup \
  -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"type": "days", "value": 30}'
```

`value` 为正整数。`type: "count"` 按 ID 降序保留最新的 `value` 条日志；`type: "days"` 保留最近 `value` 天（最多 365000 天）。清理作用于所有项目，忽略列表筛选，并删除对应 IO，不可撤销。

## 按需隐私分析

`POST /api/privacy/analyze/:id` 是唯一的隐私接口。需要管理员 `TOKEN`，使用正整数请求日志 ID，不传请求体，响应设置 `Cache-Control: no-store`。旧策略、状态查询和审计接口已移除，请停止轮询，参见[升级影响](Deployment.md#升级前确认隐私保护已移除)。

仅在本地分析已保存的请求输入，不检查响应，不修改日志，不返回原值，不保存结果或反馈。只报告明确凭据和邮箱。已保存的输入必须是 UTF-8 JSON 对象，大小不超过 32 MiB。每个实例同时只处理一次分析。

成功响应的 `data` 包含：

- `detector_version`：检测版本。`partial` 为真表示有内容未检查。`omitted` 是超过 100 组明细上限后省略的命中次数，不是组数。
- `findings[]`：每组包含 `kind`、`rule`、`path`、`field_index`、`offset` 和 `count`。同一字段、原始文本块、类别和规则下的相同值合并计数。`offset` 是首次命中在解码后文本块中的 UTF-8 字节偏移，从 0 开始；跨块路径以 `…` 结尾。

无效 ID 返回 400，鉴权失败 401，未配置 `TOKEN` 403，没有可用输入 404，输入或扫描工作量超限 413，无法解析 422，分析繁忙 429，读取或服务异常 503。反馈和[复制给 Agent](Logs-and-Compare.md#按需隐私分析)由页面完成，不是接口返回字段。

## 数据库压缩

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/logs/compression` | GET | 状态与策略。 |
| `/api/logs/compression/policy` | PUT | 迁移策略。 |
| `/api/logs/compression/run` | POST | 开始迁移。 |
| `/api/logs/compression/pause` | POST | 暂停。 |
| `/api/logs/compression/decompress` | GET | 回滚进度。 |
| `/api/logs/compression/decompress` | POST | 回滚为明文。 |
| `/api/logs/compression/reclaim` | POST | 增量回收。 |
| `/api/logs/compression/reclaim/stop` | POST | 停止持续回收。 |
| `/api/logs/compression/reclaim/policy` | PUT | 回收策略。 |
| `/api/logs/compression/vacuum` | POST | 整库重整。 |

请求体与参数见[数据库维护](Database-Maintenance.md)。

## 系统配置

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/config/:key` | GET | 读取配置，值以字符串返回。 |
| `/api/config/:key` | PUT | 写入配置，请求体为 `{"value":"..."}`。 |

可用的键与默认值见[配置说明](Configuration.md)。

## 峰谷日历

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/peak-calendar` | GET | 读取全局日历。 |
| `/api/peak-calendar` | PUT | 保存日历。 |
| `/api/peak-calendar/preview` | POST | 预览条款。 |
| `/api/peak-calendar/holidays/sync` | POST | 同步指定年份节假日。 |

峰谷条款随关联创建/更新保存。

## 配额

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/quota/config` | GET | 读取配置与内置适配器。 |
| `/api/quota/config` | PUT | 修改刷新周期与告警阈值。 |
| `/api/quota/sources` | POST | 新增数据源。 |
| `/api/quota/sources` | PUT | 更新数据源。 |
| `/api/quota/sources/:id` | DELETE | 删除数据源。 |
| `/api/quota/run` | POST | 拉取全部启用数据源。 |
| `/api/quota/sources/:id/refresh` | POST | 刷新单个数据源。 |
| `/api/quota/test` | POST | 试跑未保存的数据源。 |

`LLMIO_QUOTA_ALLOW_WRITE=false` 时写接口返回 403；试跑不改变配置，不受此限制。详细字段见[套餐余量](Quota.md)。

## 测试

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/test/:id` | GET | 测试一条模型-提供商关联的连通性。 |
| `/api/test/react/:id` | GET | 运行 React Agent 能力测试，仅支持 OpenAI 类型。 |
| `/api/test/count_tokens` | GET | 测试 Anthropic Token 计数配置。 |

`id` 是关联 ID，不是提供商 ID 或模型 ID。
