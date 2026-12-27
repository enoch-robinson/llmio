# 前后端功能对照表（历史快照）

这份表记录[前三轮控制台整理](merge-dashboard-plan.md)到[第四轮 `feat/console-iter4`](console-iter4-plan.md)的入口与取舍。初版为 2026-10-01（`3911282`），第四轮于 2026-10-17 回填（`a2ea41f`）；2026-11-19（`50de444`）只补了 `DB_WAL`。**“无入口”指当时未找到控制台调用者，不是今天可以删接口的依据。**

查当前版本：

- [管理接口与鉴权](../wiki/Management-API.md) · [SDK 接入](../wiki/API-Access.md) · [部署与环境变量](../wiki/Deployment.md#环境变量)。`/api/v1/models` 和 `/api/v1/model/*` 用推理鉴权，不是管理接口。
- 后端从 [main.go](../main.go) 的 `newRouter` 按方法和路径找处理函数，再到 [handler/](../handler/) 查实现，如 [日志](../handler/api_logs.go)、[模型](../handler/api_models.go)、[配置](../handler/api_config.go)。
- 前端从 [App.tsx](../webui/src/App.tsx) 找[页面](../webui/src/routes/)，从 [api.ts](../webui/src/lib/api.ts) 的导出进入 [api/](../webui/src/lib/api/) 分模块查调用。另查直接请求，如[关联测试的 SSE](../webui/src/routes/model-providers/use-model-provider-testing.ts)。

## 管理端点与页面

当时 `/api` 组走 `middleware.Auth(token)`，配置了 `TOKEN` 时要求管理员 Bearer 凭据，客户端 AuthKey 不能代替。`/login` 只把凭据写入 `localStorage`，不能修改服务端 `TOKEN`。

表中处理函数省略 `handler.`，页面和组件名相对 `webui/src/routes/`，省略扩展名。`layout` 是外壳，`home` 是 `/`，`model-providers` 对应 `/models` 和 `/model-providers`，`log-chat` 对应 `/logs/:logId/chat-io`。

`/analytics` 的筛选与视图分在 `analytics-filters`、`analytics-views`。`/quota` 下的 `quota-settings`、`quota-editor`、`quota-card`、`quota-source-view` 和 `quota-item-dialog` 都是页内组件，不是独立路由。

| 方法与路径 | 处理函数 | 当时的调用页或入口 |
|---|---|---|
| `GET /api/metrics/stats` | `Stats` | `home`、`analytics` |
| `GET /api/metrics/granularities` | `StatsGranularities` | `analytics` |
| `GET /api/version` | `GetVersion` | `layout`；`checkLatestRelease` 另由浏览器直连 GitHub Releases API，不经过本服务 |
| `GET /api/providers/template` | `GetProviderTemplates` | `providers`、`logs` |
| `GET /api/providers` | `GetProviders` | `providers`、`logs`、`model-providers` |
| `GET /api/providers/models/:id` | `GetProviderModels` | `providers`、`model-providers` |
| `POST /api/providers` | `CreateProvider` | `providers/use-provider-form` |
| `PUT /api/providers/:id` | `UpdateProvider` | `providers/use-provider-form` |
| `DELETE /api/providers/:id` | `DeleteProvider` | `providers` |
| `GET /api/models` | `GetModels` | **无入口**。`getModels` 支持分页、搜索和策略过滤；模型页用的是不分页的 `getModelOptions` |
| `GET /api/models/select` | `GetModelList` | `auth-keys`、`logs`、`model-providers`、`quickstart` |
| `POST /api/models` | `CreateModel` | `model-providers/use-model-editor` |
| `PATCH /api/models/order` | `UpdateModelOrder` | `model-providers/use-model-order` |
| `PUT /api/models/:id` | `UpdateModel` | `model-providers/use-model-editor` |
| `DELETE /api/models/:id` | `DeleteModel` | `model-providers` |
| `GET /api/model-providers` | `GetModelProviders` | `model-providers` |
| `GET /api/model-providers/status` | `GetModelProviderStatus` | `model-providers` |
| `POST /api/model-providers` | `CreateModelProvider` | `model-providers/use-model-provider-form` |
| `PUT /api/model-providers/:id` | `UpdateModelProvider` | `model-providers/use-model-provider-form` |
| `PATCH /api/model-providers/:id/status` | `UpdateModelProviderStatus` | `model-providers` |
| `DELETE /api/model-providers/:id` | `DeleteModelProvider` | `model-providers` |
| `GET /api/test/:id` | `ProviderTestHandler` | `model-providers/use-model-provider-testing`，按关联 ID 测连通性 |
| `GET /api/test/react/:id` | `TestReactHandler` | 同一入口，工具调用回放走 SSE，不经 `apiRequest` |
| `GET /api/logs` | `GetRequestLogs` | `logs`、`compare`（`getLogById` 复用 `id` 过滤） |
| `GET /api/logs/:id/chat-io` | `GetChatIO` | `log-chat`、`compare` |
| `GET /api/user-agents` | `GetUserAgents` | **无入口**。`getUserAgents` 返回去重的 User-Agent，日志页未用该清单填充筛选项 |
| `GET /api/provider-models` | `GetProviderModelList` | `logs` 的 `getObservedProviderModels` |
| `POST /api/logs/cleanup` | `CleanLogs` | `logs` 手动清理 |
| `GET /api/logs/cleanup/history` | `GetCleanupHistory` | `config` |
| `GET /api/auth-keys` | `GetAuthKeys` | `auth-keys`、`quickstart` |
| `GET /api/auth-keys/list` | `GetAuthKeysList` | `analytics`、`logs` |
| `POST /api/auth-keys` | `CreateAuthKey` | `auth-keys` |
| `PUT /api/auth-keys/:id` | `UpdateAuthKey` | `auth-keys` |
| `PATCH /api/auth-keys/:id/status` | `ToggleAuthKeyStatus` | `auth-keys` |
| `DELETE /api/auth-keys/:id` | `DeleteAuthKey` | `auth-keys` |
| `GET /api/config/:key` | `GetConfigByKey` | `config`，包括 `anthropic_count_tokens` 和 `log_cleanup_policy` |
| `PUT /api/config/:key` | `UpdateConfigByKey` | `config`，这两个键都有编辑入口 |
| `GET /api/test/count_tokens` | `TestCountTokens` | `config` |
| `GET /api/peak-calendar` | `GetPeakCalendar` | `config` 内的 `PeakCalendarCard`（`peak-calendar`），无独立路由 |
| `PUT /api/peak-calendar` | `UpdatePeakCalendar` | `PeakCalendarCard` 整份保存 |
| `POST /api/peak-calendar/preview` | `PreviewPeakTerms` | `model-providers/peak-terms-editor`，无独立路由 |
| `POST /api/peak-calendar/holidays/sync` | `SyncPeakHolidays` | `PeakCalendarCard` 同步节假日 |
| `GET /api/quota/config` | `GetQuotaConfig` | `quota` |
| `PUT /api/quota/config` | `UpdateQuotaConfig` | `quota-settings` |
| `POST /api/quota/sources`、`PUT /api/quota/sources` | `UpsertQuotaSource` | `quota-editor` |
| `DELETE /api/quota/sources/:id` | `DeleteQuotaSource` | `quota-editor` |
| `POST /api/quota/run` | `RunQuotaSources` | `quota` |
| `POST /api/quota/sources/:id/refresh` | `RefreshQuotaSource` | `quota` |
| `POST /api/quota/test` | `TestQuotaSource` | `quota-editor` 试跑，不保存 |

## 入口与接口的取舍

**没有调用者与没有后端是两回事。** 当时在 `webui/src` 排除测试，按路径和包装函数名查调用。`getModels`、`getUserAgents` 只有定义，后端存在；前者若要用服务端分页，需改模型列表入口。另两项既无调用者也无路由，所需指标已有 `/api/metrics/stats`，因此删包装和类型，不补路由：

| 未注册的请求 | 删除的包装 | 删除的类型 |
|---|---|---|
| `GET /api/status` | `getSystemStatus` | `SystemStatus` |
| `GET /api/metrics/providers` | `getProviderMetrics` | `ProviderMetric` |

更早移除的 `/api/quota/discover` 和 `/api/quota/import` 当时也已无前端引用。

**第三轮：全局日历与关联条款分开。** `/api/peak-pricing` 改为 `/api/peak-calendar`。全局只管工作日；峰谷条款随「模型 × 上游」关联创建或更新，`peak: null` 清除条款。

- 日历整份覆盖，省略 `holidaySyncedAt` 或 `holidaySource` 会清掉对应同步记录。同步先访问外网，失败回退到内置数据；成功后服务端已保存并返回整份日历，同步失败返回 502 和错误信息。
- 预览用请求体里的未保存条款和服务端已保存的日历，响应带判定所用的 `timezone`，不能按浏览器本地时区猜测。

**第四轮：请求名与上游模型分开。** 一个请求名可路由到多个上游模型。`GET /api/logs` 对两者分别做精确 `IN` 匹配，旧 URL 键 `model` 只在 `requestName` 没有值时作为只读别名。

| 日志列改名 | URL 键 | 查询参数 | 候选来源 |
|---|---|---|---|
| 模型 → 请求名 | `requestName` | `name` | 配置的模型别名，对应 `chat_logs.name` |
| 提供商模型 → 模型 | `providerModel` | `provider_model` | `/api/provider-models` 返回 `chat_logs.provider_model` 的非空去重值，不用别名代替 |

## SDK 路由与鉴权

这些请求由客户端发起，不算控制台缺口。控制台通过关联测试、日志和分析观察结果。当时设置 `TOKEN` 后，推理可用受限 AuthKey 或有全部模型权限的管理员令牌；留空 `TOKEN` 会关闭管理和推理鉴权。现行限制见[推理鉴权](../wiki/API-Access.md#鉴权)。

| 方法与路径（含兼容别名） | 处理函数 | 当时的凭据 |
|---|---|---|
| `GET /openai/v1/models`、`GET /v1/models` | `OpenAIModelsHandler` | `Authorization: Bearer` |
| `POST /openai/v1/chat/completions`、`POST /v1/chat/completions` | `ChatCompletionsHandler` | `Authorization: Bearer` |
| `POST /openai/v1/responses`、`POST /v1/responses` | `ResponsesHandler` | `Authorization: Bearer` |
| `GET /anthropic/v1/models` | `AnthropicModelsHandler` | `x-api-key` 优先，亦收 `Authorization: Bearer` |
| `POST /anthropic/v1/messages`、`POST /v1/messages` | `Messages` | 同上 |
| `POST /anthropic/v1/messages/count_tokens`、`POST /v1/messages/count_tokens` | `CountTokens` | 同上 |
| `POST /anthropic/api/event_logging/batch` | `EventLogging` | 无鉴权，Claude Code 批量事件上报 |
| `GET /gemini/v1beta/models` | `GeminiModelsHandler` | `x-goog-api-key` |
| `POST /gemini/v1beta/models/*modelAction` | `GeminiGenerateContentHandler` | `x-goog-api-key` |

静态资源由 `StaticFS` 提供（`/assets/*`）。当时 `NoRoute` 仅对 `/api/`、`/v1/` 以外未匹配的 GET 返回 SPA 的 `index.html`，其余返回 404。拿到页面不代表存在 API。

## 控制台与运维的权限边界

当时模型、提供商、关联、密钥、日历、配额源和清理策略保存后无需重启。控制台可写数据库配置或配额文件内容，不能改进程环境变量。

| 能力 | 控制台能改什么 | 运维或代码决定什么 |
|---|---|---|
| 调度与熔断 | 模型表单按模型选 Lottery / Rotor 策略、切换 `Model.Breaker` | [熔断参数](../balancers/breaker.go)当时为 `MaxFailures` 5 次、`SleepWindow` 60 秒、`MaxRequests` 半开成功 2 次；无 UI 或环境变量入口，需改代码重编译 |
| 日志清理 | `log_cleanup_policy` 的开关和保留天数，另可手动清理 | [StartLogCleanupScheduler](../service/log_cleanup.go) 每小时检查一次，页面不能调周期 |
| 配额权限 | `GET /api/quota/config` 的 `writeEnabled` 决定是否开放编辑，页面不能自行授权 | `LLMIO_QUOTA_ALLOW_WRITE=false` 时[后端](../handler/quota.go)拒绝修改配置、增删改数据源（403）；拉取、刷新、试跑不写配置，不受此开关限制 |
| 配额存储 | 编辑配置内容，不入数据库 | [LLMIO_QUOTA_CONFIG](../quota/config.go) 指定路径，默认 `./db/quota.config.json` |
| 脚本数据源 | `quota-editor` 可改源码、`env`、源超时和 `allowFetch`（默认关闭）并试跑 | [goja 子进程](../quota/sandbox.go)负责隔离内存，后端执行超时限制；页面不能改变沙箱机制 |
| 运行环境 | 不能通过登录或配置页改部署值 | `TOKEN` 管理凭据、`LLMIO_SERVER_PORT` 监听端口、`GIN_MODE` 运行模式、`TZ` 进程本地时区；峰谷判定另看日历时区 |
| SQLite | 不能通过页面改启动开关 | `DB_VACUUM` 触发启动时一次性整理。后补的 `DB_WAL` 默认关闭，开启会改库文件头，运行中只复制主库可能漏掉 WAL 中的数据，见 [WAL 评估与回退](db-wal-evaluation.md) |
