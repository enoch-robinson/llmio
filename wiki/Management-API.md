# 管理接口

管理接口位于 `/api` 下，用于配置提供商、模型、关联、密钥、配额、峰谷日历，以及读取日志与分析数据。

## 鉴权

使用部署时设置的管理员 `TOKEN`，不要用客户端 AuthKey 访问管理接口：

```http
X-LLMIO-Admin-Token: <TOKEN>
```

仅在专用头不存在时回退到 `Authorization: Bearer <TOKEN>`。专用头为空、重复或错误都会失败。留空 `TOKEN` 会关闭管理和推理鉴权，不能用于公网部署；隐私策略和 ChatGPT 授权还要求设置 `TOKEN`。代理与失败限流见[管理鉴权与反向代理](../README_cn.md#管理鉴权与反向代理)。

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
- `kpi.mixedCurrency`：为 `true` 时该窗口没有统一计价单位。`kpi.currency` 及 KPI、趋势、分组中的 `cost` 保留原有接口值以兼容旧客户端，未进行汇率换算，不能用于展示或计算总价。可按模型与提供商进一步筛选。旧版服务缺少此标志，无法据此判断是否混币。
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

删除模型不会自动删除该模型下的关联。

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

关联的 POST 和 PUT 可传 `cache_session_policy`，返回字段为 `CacheSessionPolicy`。默认 `passthrough`，旧空串等价；仅 ChatGPT OAuth 关联可设 `affinity`。PUT 省略时保留原值，但切换到非 ChatGPT OAuth 供应商时自动关闭 `affinity`。显式传 `""` 或 `"passthrough"` 可重置。传 `null`、非字符串、未知值或在普通供应商上显式启用 `affinity` 返回业务码 400。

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
- `customer_headers` 是字符串到字符串的映射。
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

`expires_at` 使用 RFC3339，执行前把示例日期换成未来的到期时间。省略或为 `null` 表示永久有效。

建议显式提供 `status`、`allow_all`、`io_log`。`status` 省略时存为 NULL，鉴权查询只接受 `status=true` 的 Key，该 Key 将无法使用。`allow_all` 省略时按受限密钥鉴权；显式传 `false` 时必须提供非空 `models`。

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

以下接口需要管理员 `TOKEN`，响应不缓存。

- `GET /api/privacy/status` 返回 `data.version`。`0` 表示从未发布实时策略，正数表示保留原管理入口，不代表策略正在执行。
- `POST /api/privacy/analyze/:id` 使用请求日志 ID，无需请求体。仅分析已保存的输入。返回 `detector_version`、`partial`（存在未检查内容）、`omitted`（超出 100 组明细上限的命中次数）及 `findings[]`（`kind`、`rule`、`path`、`field_index`、`offset`、`count`）。仅报告明确凭据和邮箱。同一字段、原始文本块、类别和规则下的相同值合并计数，`offset` 为首次命中在解码后文本块中的 UTF-8 字节位置，从 0 开始；跨块路径以 `…` 结尾。不写入审计或反馈。没有可用输入返回 404，超限 413，无法解析 422，分析繁忙 429，读取或服务异常 503。

## 隐私策略与试算

以下接口使用管理员 `TOKEN`。`GET /api/privacy/policies` 读取配置和版本，`POST /api/privacy/validate` 校验 `{"config": ...}`。`PUT /api/privacy/policies/current` 带 `If-Match: "3"` 提交 `{"config": ...}` 或 `{"rollback": 2}`，版本冲突返回 409。校验通过只说明配置合法，不证明某种内容能被识别。

**兼容要求**：检查 GET 返回的 `data.config.policies`。只要当前已发布版本有任一非空 `unchecked_domains`（含关闭策略），发布和回滚均须在 PUT 请求体顶层声明 `supports_unchecked_domains: true`，例如 `{"rollback":2,"supports_unchecked_domains":true}`。以当前版本而非目标版本为准，首次引入限制时不强制。缺少有效 `If-Match` 或版本匹配但未声明支持时返回 428。请升级客户端、重新读取并核对域限制，不要盲目补标志；校验和试算请求不传此字段。旧二进制不能读取含该限制的修订，参见[安全降级](../docs/gateway-privacy.md#安全降级)。

每条策略分别配置：

- **发给谁**：保护模式的 `domains` 限制所有匹配流量，比依赖命中更可靠。`"allow_unchecked":["image"],"unchecked_domains":["internal"]` 允许未检查图片且仅在出现允许的缺口时追加域限制。所有匹配保护策略都须允许该类别，域须已登记，各项约束取交集。只列域不放行，只列类别不额外限域。
- **改什么**：默认关闭。新草稿推荐 `"secrets":true,"credential_scope":"focused"`，`personal`、`infrastructure` 按需开启。`focused` 不单凭 `token`、`seed`、`pwd`、`mnemonic`、`secret`、`credential` 等名称判断，也不向词内传播凭据副本，真实秘密可能原样发送。`password=synthetic-example` 不是带引号的字符串字面量，不保证遮盖。省略范围、空字符串或 `expanded` 保留扩展识别；同值若也被扩展保护要求遮盖，按扩展范围传播。
- **留下什么**：观察和保护模式的 IO 日志只留元数据。全局 `audit` 独立，`level: "original"` 可留存加密原文片段。历史 IO 不改写。

**新草稿不再接受 `retention`、`rules`、`unlabeled_credentials`、`hex_credential_fields`、`omit_names`、`omit_addresses`、`ner` 和 `threshold`。** 读取或恢复已存修订时忽略这些字段。请求仅由本地解析器识别凭据、个人信息和 IP。可选 OCR 只提取文字，仍按相同语法解析。精确例外 `allow`、`field_allow`、同值传播、还原授权和结构检查保留。完整范围和升级风险见[网关隐私保护](../docs/gateway-privacy.md#升级前先核对覆盖范围)。

`POST /api/privacy/preview` 使用传入的草稿，不访问模型供应商：

- `config`、`model`、可选的 `key_id` 与 `association_id` 指定策略和线路。`settings_only: true` 只查询合并配置，不检测样本。
- 试算时 `sample` 为字符串；`document: true` 表示按 JSON 请求体检查。例如传 `"sample":"{\"metadata\":{\"phone\":\"13800138000\"}}"` 并开启个人信息保护，区别于纯文本 `phone: 13800138000`。后者没有对应 JSON 字段，不会单凭标签命中 `PHONE`。
- 保持草稿、密钥、模型和合成样本不变，分别传主备 `association_id`，比较 `eligible`、`action`、`partial` 和模拟错误 `http_status`、`error_code`。管理请求成功不代表模拟转发成功。仅检查完整且成功时返回 `decisions`。试算不返回正文，已移除 `masked`、`sanitized_log_allowed` 和 `display_only` 动作。参见[HTTP 试算示例](../docs/gateway-privacy.md#用-http-确认已发布的配置)。
- 成功试算有改写时，`data.changes` 形如 `[{"path":"/messages/0/content","kind":"TOKEN","origin":"parsed","count":1}]`。`origin` 为 `parsed`（直接识别）、`copy`（同值副本）或 `image`（图片改写）。按脱敏路径、类别和来源最多列 32 组，不含原值或替换值。`sum(changes[].count) + changes_omitted = replacements`，缺省按空数组或 0 计。`changes_omitted` 是未列出的改写次数，不是组数。`counts` 是命中次数，重叠合并、同值传播均可使两者不同。

实际调用被拒时按 `error.type` 判断，`error.hint`、`error.reason` 可选。可将 `error.trace_id` 提供给管理员，不要提交原文。参见[拒绝指引](../docs/gateway-privacy.md#遇到拒绝怎么办)。

## 隐私审计原文

以下接口要求管理端鉴权，响应禁止缓存。普通事件列表不包含原文。

控制台复制单条、分类、全部、已标记或批量误报，默认只复制脱敏信息，不请求 `/originals`。显式选择「下次复制包含可用原文」仅对下一次复制生效。原文和前后文可能包含其他秘密，分享前请核对剪贴板内容。

`GET /api/privacy/events?trace=…` 的 `version` 是策略版本，不是程序版本。新记录的 `details[]` 还提供 `detector_version`（网关构建版本）、`field_index`（本次请求内的扫描字段序号）及可选的 `match_basis`（识别依据）、`context_type`（推测语境）。后两者只使用固定标识，不含用户输入。旧记录可能不含这些字段。

`field_index` 用于区分显示路径相同的不同字段，**不能用作原文或反馈接口的索引**。同处多类别命中仍保留多个 `details` 条目，`false_positives` 指向原数组下标。`GET /api/privacy/events?feedback=1` 可筛选仍有有效误报标记的事件。

| 接口 | 用途 |
| --- | --- |
| `GET /api/privacy/events/:trace/original/:index` | 查看一条命中的原文片段。 |
| `POST /api/privacy/events/:trace/originals` | 按指定索引批量读取同一事件的原文，用于[复制给 Agent 分析误报](../docs/gateway-privacy.md#复制给-agent-分析误报)。不修改记录。 |

批量请求示例：`{"indices":[2,0]}`。索引对应完整 `details` 数组，从 0 开始，不是类别内的序号。一次传入 1–100 个不重复的索引，取值 0–99。`data` 按请求顺序返回片段数组，每项包含 `before`、`match`、`after`，`truncated: true` 表示命中原文已截断。非法索引参数返回 400；原文或明细过期、所选片段不存在返回 404，不返回部分结果。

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
