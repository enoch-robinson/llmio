# API 接入

首次使用请先[配置提供商、模型、关联与密钥](Getting-Started.md)。将有相应模型权限的客户端 AuthKey 设为 `LLMIO_API_KEY`，示例模型名须换成网关中配置的请求名。

## 基础地址

默认监听 `7070` 端口：

```text
http://localhost:7070
```

公网部署时替换为反向代理地址，例如 `https://llmio.example.com`。

## 端点

| 协议 | 端点 | 方法 | 说明 |
|---|---|---|---|
| OpenAI | `/openai/v1/models` | GET | 模型列表 |
| OpenAI | `/openai/v1/chat/completions` | POST | 聊天完成 |
| OpenAI | `/openai/v1/responses` | POST | Responses API |
| OpenAI | `/openai/v1/decisions` | POST | [Decisions 判断、分类与评分](../docs/openai-decisions.md)，仅非流式 |
| Anthropic | `/anthropic/v1/models` | GET | 模型列表 |
| Anthropic | `/anthropic/v1/messages` | POST | 消息 |
| Anthropic | `/anthropic/v1/messages/count_tokens` | POST | Token 计数 |
| Anthropic | `/anthropic/api/event_logging/batch` | POST | Claude Code 事件上报，无鉴权 |
| Gemini | `/gemini/v1beta/models` | GET | 模型列表 |
| Gemini | `/gemini/v1beta/models/{model}:generateContent` | POST | 生成内容 |
| Gemini | `/gemini/v1beta/models/{model}:streamGenerateContent` | POST | 流式生成 |
| 兼容 | `/v1/models` | GET | 等同 OpenAI 模型列表 |
| 兼容 | `/v1/chat/completions` | POST | 等同 OpenAI 聊天 |
| 兼容 | `/v1/responses` | POST | 等同 OpenAI Responses |
| 兼容 | `/v1/decisions` | POST | 等同 OpenAI Decisions |
| 兼容 | `/v1/messages` | POST | 等同 Anthropic Messages |
| 兼容 | `/v1/messages/count_tokens` | POST | 等同 Anthropic Token 计数 |

`/v1` 路径为兼容保留。新接入建议使用带供应商前缀的路径。模型详情、分页、OpenRouter、LiteLLM 和 OpenCode 发现接口见[模型发现](../README_cn.md#模型发现)。`/api/v1/models` 与 `/api/v1/model/*` 使用推理鉴权，不是管理接口。

`/anthropic/api/event_logging/batch` 只接收并确认 Claude Code 的批量事件，返回 `accepted_count` 与 `rejected_count`，不保存事件内容。该端点不需要鉴权。

## 鉴权

### OpenAI 端点

使用 Bearer Token：

```http
Authorization: Bearer <TOKEN 或 AuthKey>
```

适用于 `/openai/v1/*` 和 `/v1/*` 中的 OpenAI 端点。

### Anthropic 端点

两种方式都接受：

```http
x-api-key: <TOKEN 或 AuthKey>
```

或：

```http
Authorization: Bearer <TOKEN 或 AuthKey>
```

两个头同时出现时，`x-api-key` 优先。

Claude Code 在设置 `ANTHROPIC_API_KEY` 时发送 `x-api-key`，在设置 `ANTHROPIC_AUTH_TOKEN` 时发送 Bearer。两种都可以接入。

### Gemini 端点

使用：

```http
x-goog-api-key: <TOKEN 或 AuthKey>
```

### Token 与 AuthKey

- `TOKEN` 是管理员令牌。留空会关闭管理和推理鉴权。设置后默认可调用所有普通 API 模型，但不要分发给客户端。先迁移到独立 AuthKey，再设 `LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE=false` 禁止管理员令牌推理，同值 AuthKey 也会被拒绝。
- 在「密钥管理」为每个客户端创建独立 AuthKey，可限制模型、设置有效期、控制 IO 记录。[ChatGPT 订阅模型](../docs/chatgpt-oauth.md)必须使用 AuthKey，已有全模型密钥也有访问权限。
- 模型列表只返回该 Key 有权使用且存在兼容启用关联的请求名。查询未授权的模型详情返回 404，调用未授权的模型返回 403。

## 模型列表

### OpenAI 格式

```bash
curl http://localhost:7070/openai/v1/models \
  -H "Authorization: Bearer $LLMIO_API_KEY"
```

返回 OpenAI 的模型列表结构：

```json
{
  "object": "list",
  "data": [
    {"id": "gpt-4o-mini", "object": "model", "created": 1700000000, "owned_by": "llmio"}
  ]
}
```

`id` 是 LLMIO 的请求名，不是上游模型 ID。

### Anthropic 格式

```bash
curl http://localhost:7070/anthropic/v1/models \
  -H "x-api-key: $LLMIO_API_KEY"
```

### Gemini 格式

```bash
curl http://localhost:7070/gemini/v1beta/models \
  -H "x-goog-api-key: $LLMIO_API_KEY"
```

模型列表按协议可服务范围返回。例如，OpenAI 模型列表会包含可互转的 Anthropic 上游模型。

## OpenAI Chat Completions

```bash
curl http://localhost:7070/openai/v1/chat/completions \
  -H "Authorization: Bearer $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o-mini",
    "messages": [
      {"role": "system", "content": "You are a helpful assistant."},
      {"role": "user", "content": "你好"}
    ]
  }'
```

流式请求：

```bash
curl -N http://localhost:7070/openai/v1/chat/completions \
  -H "Authorization: Bearer $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o-mini",
    "stream": true,
    "messages": [{"role": "user", "content": "你好"}]
  }'
```

`-N` 关闭 curl 的缓冲，便于观察 SSE。

## OpenAI Responses

```bash
curl http://localhost:7070/openai/v1/responses \
  -H "Authorization: Bearer $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o-mini",
    "input": [
      {"role": "user", "content": [{"type": "input_text", "text": "你好"}]}
    ]
  }'
```

Responses 请求使用 `openai-res` 或支持 Responses 的 ChatGPT 订阅关联；普通 `openai` 关联不能替代 `openai-res`。

## Anthropic Messages

```bash
curl -X POST http://localhost:7070/anthropic/v1/messages \
  -H "x-api-key: $LLMIO_API_KEY" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-3-5-sonnet",
    "max_tokens": 1024,
    "messages": [
      {"role": "user", "content": "你好"}
    ]
  }'
```

流式请求在请求体中加 `"stream": true`。

`max_tokens` 是 Anthropic 协议的必填字段。使用互转时如果客户端没有提供，LLMIO 会补 8192。

## Gemini Native

```bash
curl "http://localhost:7070/gemini/v1beta/models/gemini-2.0-flash:generateContent" \
  -H "x-goog-api-key: $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [
      {"parts": [{"text": "你好"}]}
    ]
  }'
```

流式：

```bash
curl -N "http://localhost:7070/gemini/v1beta/models/gemini-2.0-flash:streamGenerateContent?alt=sse" \
  -H "x-goog-api-key: $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"contents":[{"parts":[{"text":"你好"}]}]}'
```

Gemini 路径中的模型名会作为请求名使用，必须与「模型管理」中的名称一致。

## Token 计数

Anthropic 的 Token 计数端点会转发到「系统配置」中配置的 Anthropic 连接，不经过模型关联和负载均衡。

```bash
curl http://localhost:7070/anthropic/v1/messages/count_tokens \
  -H "x-api-key: $LLMIO_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-3-5-sonnet",
    "messages": [{"role": "user", "content": "你好"}]
  }'
```

需要先在「系统配置」→「Anthropic 令牌计数配置」中填写 Base URL、API Key 与 API Version。未配置时返回 `code=404` 的业务错误。

## 会话追踪

在请求体中传入 `session_id`：

```json
{
  "model": "gpt-4o-mini",
  "session_id": "my-session-001",
  "messages": [{"role": "user", "content": "你好"}]
}
```

使用 OpenAI SDK 时可通过 `extra_body`：

```python
response = client.chat.completions.create(
    model="gpt-4o-mini",
    messages=[{"role": "user", "content": "你好"}],
    extra_body={"session_id": "my-session-001"},
)
```

日志页可以按 Session ID 搜索。自定义请求头中的 `{{session}}` 会使用派生后的会话键：

1. 请求体 `session_id`。
2. 入站请求头 `x-opencode-session`、`x-session-id`、`session_id`。
3. 首条 user 消息的对话根哈希。
4. 随机串。

这个顺序保证会话键始终非空，适合强制要求会话头的上游。

## 流式响应

- 响应类型为 `text/event-stream`。
- LLMIO 会设置 `X-Accel-Buffering: no`，并立即 flush。
- 反向代理必须关闭响应缓冲，否则客户端会看到整段输出一次性到达。
- 各次尝试共享模型的超时预算；等待响应头只使用剩余时间。收到响应头后，该计时器不再限制流式正文传输时长。
- 流结束后才完成 Token 统计与日志写入；日志可能比响应稍晚出现。

## 错误响应

普通聊天转发失败时，HTTP 状态取决于失败原因。例如上游服务错误且重试耗尽时，网关返回 HTTP 502：

```json
{
  "code": 502,
  "message": "All retry failed, trace ID: xxxxxxxx, last error: ...",
  "error": "All retry failed, trace ID: xxxxxxxx, last error: ..."
}
```

处理原则：

- 401：令牌缺失、无效或已过期。
- 403：令牌有效，但没有请求该模型的权限。
- 上游 4xx：通常保留状态码；上游 401、403、407 转为 502。收到 429 时，若有 `Retry-After`，按指定秒数等待。
- 500：例如加载模型配置时找不到模型或关联。
- 502 / 503 / 504：分别检查上游失败、无可用候选或服务暂不可用、请求超时。

重试耗尽时可用 `message` 中的 TraceID 查找日志，结合最后一次失败原因和各次尝试排查。隐私保护和订阅请求可能返回不同的错误结构。

管理接口的错误格式不同，详见[管理接口](Management-API.md#响应格式)。

## 客户端环境变量

将客户端 AuthKey 设为 `LLMIO_API_KEY`，再按客户端选择对应的一行。Anthropic 的两种方式二选一。只在客户端已指向可信网关时设置，避免将密钥发给其他服务。

```bash
export OPENAI_API_KEY="${LLMIO_API_KEY:?请先设置客户端密钥}"
export ANTHROPIC_API_KEY="${LLMIO_API_KEY:?请先设置客户端密钥}"
export ANTHROPIC_AUTH_TOKEN="${LLMIO_API_KEY:?请先设置客户端密钥}"
export GEMINI_API_KEY="${LLMIO_API_KEY:?请先设置客户端密钥}"
```

把客户端的基础地址指向 LLMIO 对应的协议路径，例如：

```text
OpenAI:    http://localhost:7070/openai/v1
Anthropic: http://localhost:7070/anthropic
Gemini:    http://localhost:7070/gemini
```

具体变量名以客户端文档为准。接入后先在控制台「快速开发」页生成一份可用的 curl，确认网关、模型和密钥都正确。
