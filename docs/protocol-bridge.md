# OpenAI ↔ Anthropic 协议互转

本文记录 Chat Completions 与 Messages 的互转规则和设计取舍。选路、订阅适配、隐私检查与日志见[网关职责边界](gateway-boundaries.md)。

## 1. 要解决的问题

客户端与普通 API 上游使用相同协议时，可以跳过 `bridge`。网关仍会按线路配置和隐私策略处理请求体，最后由 `BuildReq` 设置上游模型。

OpenCode 那类上游把这条路堵死了一半：

- 有的上游**只说 OpenAI**（`/v1/chat/completions`），不接受 `/v1/messages`
- 有的上游**只说 Anthropic**（`/v1/messages`），不接受 `/v1/chat/completions`

而客户端也分成两派。于是出现四个象限，其中两个现在走不通：

| 客户端 ↓ / 上游 → | OpenAI | Anthropic |
|---|---|---|
| OpenAI 格式 | ✅ 现状 | ❌ **要翻译** |
| Anthropic 格式 | ❌ **要翻译** | ✅ 现状 |

这两个 ❌ 就是本分支要做的事。注意它**不是**「把所有请求统一成一种内部格式」——
那是重写整个转发层；这里是**只在两端协议不同时**插一层翻译，同协议路径一个字节都不改。

## 2. 三条原则

转换层最怕的不是做错，而是**做错了还看不出来**。因此三条原则按优先级排：

1. **要语义等价，不要"差不多"**。乘数、温度、max_tokens 这类会影响输出的参数，
   能精确映射就映射；不能的**不许猜**。
2. **模型要读的内容搬不过去就拒绝，提示与参数丢了才记账**。
   - 客户端要 `n=4`（四份候选），上游只给一份 → 结果里少三份，调用方看得见 → **拒绝**
     （返回 `Unsupported`，路由器仅在本次请求中跳过这家，不计熔断失败）
   - 工具结果里夹着图片（截图类工具天天这么发），而 OpenAI 的 tool 消息正文只有
     字符串 → 也要**拒绝**：模型少看一张图，答案就不一样了，而调用方从响应里看不出来
   - 客户端带 `user: "abc"`（滥用追踪提示）、`seed`（尽力而为的确定性提示）、
     `top_k`、思考块 → 影响的是"软"的东西，换个上游本来也常常没有 → 丢，记 `Note`
   - 判据是**调用方能否从响应里发现**，不是字段大小
3. **有损但可以继续的，记账，不静默**。历史里有一条悬空的 `tool_result`（OpenAI 允许，
   Anthropic 会 400）这类情况，既不该整体拒绝（真实客户端天天这么发，拒了这功能就没用），
   也不该悄悄改掉：转换返回一份 `[]Note`，调用方记进日志。**"改了什么"本身是可观测的**。

**第三种处置：不记账的纯结构重排**（合并连续同角色消息、把同一消息里的多个文本块并成
一段）。它们一个字不多一个字不少，而且在 Anthropic 侧**没有表示法**——任何转发都必须
做。之所以要单独拎出来：连续的 tool 消息合并、Claude Code 每轮发好几个文本块，是几乎
每次请求都会发生的事；这类 `Note` 天天出现，看的人就会学会无视整个列表，真正有损的那
几条也就没人看了。判据是"内容变没变"，不是"形状变没变"。

`Note` 与 `error` 的分工就是第 2 条与第 3 条的边界。

## 3. 请求侧映射

### 3.1 OpenAI → Anthropic

| OpenAI | Anthropic | 说明 |
|---|---|---|
| `model` | `model` | 由 `BuildReq` 覆盖，转换不管 |
| `messages[].role=system` | `system`（顶层） | 多条 system **按出现顺序用 `\n\n` 拼接**；出现在中途的 system 一并上提（见 3.3） |
| `messages[].role=user`（字符串） | `content:[{type:text}]` | |
| `messages[].content[].type=text` | `{type:text,text}` | |
| `content[].image_url.url = data:...` | `{type:image,source:{type:base64,media_type,data}}` | 拆 data URL；**解析不出 media_type 就拒绝**（不猜 `image/png`） |
| `content[].image_url.url = http(s):...` | `{type:image,source:{type:url,url}}` | 需要较新的 API 版本，记 `Note` |
| `messages[].role=assistant` + `tool_calls[]` | `content:[{type:tool_use,id,name,input}]` | `arguments` 是 JSON **字符串**，要解成对象；空串→`{}`；**解不出就拒绝**（上游收到空 `input` 比报错更难查） |
| `messages[].role=tool` | `user` 消息里的 `{type:tool_result,tool_use_id,content}` | 连续的若干条 tool 消息**必须合并进同一条 user 消息**，见 3.2 |
| `max_tokens` / `max_completion_tokens` | `max_tokens` | Anthropic **必填**；缺省时落 `DefaultMaxTokens`，并记 `Note`（见 4） |
| `stop`（字符串或数组） | `stop_sequences`（数组） | |
| `temperature` / `top_p` | 同名 | |
| `top_k` | `top_k` | 不是 OpenAI 官方参数，但兼容实现普遍照收；语义与 Anthropic 的同名参数一致，**照搬**（早期实现里它是被静默吞掉的：连字段都没声明，调用方看不见任何痕迹） |
| `stream` | `stream` | |
| `tools[].function.{name,description,parameters}` | `{name,description,input_schema}` | `parameters` 原样带过（`RawMessage`），不解析 |
| `tool_choice:"auto"` | `{type:auto}` | |
| `tool_choice:"required"` | `{type:any}` | |
| `tool_choice:"none"` | **丢掉 `tools`** | Anthropic 没有"禁用工具"这一档；不传 tools 等价于此 |
| `tool_choice:{type:function,function:{name}}` | `{type:tool,name}` | |
| `parallel_tool_calls:false` | `tool_choice.disable_parallel_tool_use:true` | 仅在保留工具时设置。未指定 `tool_choice` 时补 `type:auto`，否则保留上面的选择和函数名。`none` 或无工具时不补；省略 `parallel_tool_calls` 或传 `true` 时不改写。流式与非流式相同 |
| `response_format:{type:text}` | （丢） | 与默认行为一致 |
| `response_format` 的 `json_object` 或 `json_schema` | `output_config.format` | 前者合成对象 Schema，后者搬运原 Schema；记 `translated_output_format` |
| `n>1` | **拒绝** | 见原则 2 |
| `presence_penalty` / `frequency_penalty` ≠ 0 | **拒绝** | Anthropic 无此参数 |
| `logprobs:true` / `top_logprobs` | **拒绝** | 同上 |
| `user` / `seed` / `top_logprobs:0` | （丢，记 `Note`） | 原则 2 |
| `messages[].name` | （丢，记 `Note`） | Anthropic 的消息没有说话人标签位；值会影响提示语义，不能静默吞掉 |
| `stream_options` | （丢） | Anthropic 的流式收尾**必然**带 `usage`，OpenAI 侧的 `include_usage` 诉求已被满足，不构成有损改写 |

### 3.2 tool_result 必须合并（最容易踩的一处）

Anthropic 要求 `tool_result` 块出现在**紧跟在带 `tool_use` 的 assistant 消息之后的那条
user 消息**里，且 `tool_use` 与 `tool_result` 一一对应。OpenAI 则是每条 tool 结果一条
独立的 `role:"tool"` 消息。并发调三个工具时，OpenAI 客户端会发三条连续 tool 消息——
逐条转成 user 消息会被 Anthropic 以"角色必须交替"拒掉。

因此转换时**把连续的 tool 消息合并成一条 user 消息**，`content` 里依次排三个
`tool_result` 块。

反过来（Anthropic→OpenAI）则是展开：一条 user 消息里的每个 `tool_result` 块各成一条
`role:"tool"` 消息，`tool_call_id` 就是 `tool_use_id`。

### 3.3 历史清洗（记 `Note`，不静默）

OpenAI 宽松、Anthropic 严，真实历史经常是前者：

| 情况 | 处理 | 记账 |
|---|---|---|
| 首条是 assistant | **拒绝** | — |
| 连续的同类角色 | 合并成一条 | 不记（纯结构，见原则 3） |
| assistant 的 `tool_use` 没有对应 `tool_result` | 补一条 `tool_result`，`is_error:true`，内容是说明文字 | `filled_missing_tool_result` |
| 孤儿 `tool_result`（没有对应 `tool_use`） | 丢弃 | `dropped_orphan_tool_result` |
| `tool_result` 里的非文本块（截图） | **拒绝** | — |
| 空白文本块 | 丢弃（Anthropic 拒空文本块） | `dropped_empty_text` |
| 转换后一块不剩的消息 | 丢弃 | `dropped_empty_message` |
| `tool_result` 的块与消息里其他内容的相对次序 | `tool_result` 一律挪到最前 | `reordered_tool_result` |

首条是 assistant 选**拒绝**而不是"前面补一条 user 消息"：补的那条要么是空文本块
（Anthropic 拒），要么得编一句话——而模型看得见编出来的东西，等于凭空塞给它一段它
从没见过的上下文。宁可说清楚这份历史转不过去，让路由器换一家。

补的 `tool_result` 用 `is_error:true` + 一句说明，而不是编一个成功结果：模型读到的是
"这个工具没返回"，而不是一个假数据。

### 3.4 反方向的一条：`messages` 里的 `system`

Anthropic 的规范把 system 放在顶层、`messages` 里只准有 user/assistant，但真实客户端
（历史从别的格式搬过来的那些）会往 `messages` 里塞 `role:"system"`。而 **OpenAI 的
system 是一等角色，出现在哪个位置都收**——所以照搬、保持原位，不合并、不上提、不记账
（纯结构搬运）。

这里曾经是一张角色白名单（只认 user/assistant），这个形状整条请求被判成"翻不过去"，
路由器换走一家本来服务得了的上游，客户端只看到一句
`cannot bridge to the upstream protocol`。**判据是目标协议能不能表达，不是源协议规不
规范**——与 §3.1 里 `top_k` 那行同一个道理，只是代价从"静默丢一个参数"上升到"整条请求
被拒"。搬得过去的是**角色**，不是任意内容块：`system` 里的 `tool_use` 之类仍然拒绝。

配平（`tool_use` ↔ `tool_result`）必须是**一趟从左到右扫完所有轮次**，不能只看
"assistant 后面紧跟的那条消息"：连续的 tool 消息会被合并成同一条 user 轮，只看相邻一条
时，合并进来的第二份结果就成了没人检查的孤儿，原样发给上游直接 400。

### 3.5 反方向的另一条：`system` 消息里的 `tool_addition` / `tool_removal`

Claude Code 开着 `ENABLE_TOOL_SEARCH` 时，几乎每个会话都会按
[mid-conversation tool changes](https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages)
（beta `mid-conversation-tool-changes-2026-07-01`）发消息：`messages` 里夹一条
`role:"system"`，content 里带 `tool_addition` / `tool_removal` 块。这里曾经整份拒绝
（打到第三方 `ANTHROPIC_BASE_URL` 上也是连环 400）。OpenAI 的工具集是**请求级全量**的，
没有"中途变更"，逐块处置：

- **`tool_reference` / MCP 引用**：指向的工具已经在顶层 `tools` 里随请求转发，块本身在
  OpenAI 的消息流里放不下 → 丢弃，记 `dropped_tool_change`
- **`tool_definition`（内联完整定义）**：顶层工具表装得下 → 并进顶层 `tools`，记
  `merged_tool_definition`。同名以顶层声明优先，重发的同一定义幂等去重。时序上模型从
  对话起就看得见它，比 Anthropic 的语义宽一档——这是 OpenAI 侧给得出的最忠实近似
- **`tool_removal`**："从这一刻起撤下工具"没有对应物 → 丢弃并记 `dropped_tool_change`。
  真的从顶层把工具撤下等于撤回被忽略，模型可能仍调用已撤下的工具，客户端要能
  消化这样的 `tool_use`（Claude Code 的自带 fallback 同样只是把块去掉）

出现在 user / assistant 位置的仍然拒绝：这两块在 Anthropic 侧也只允许放进 system
消息，别处出现属于客户端的坏请求，静默通关没有意义。

### 3.6 Anthropic → OpenAI：结构化输出

`/v1/messages` 的 `output_config.format` 与旧版顶层 `output_format` 接受同一种格式对象。
当 `type` 为 `json_schema` 时，桥接层将 `schema` 原样放入 Chat Completions 的
`response_format.json_schema.schema`，设置 `response_format.type = "json_schema"`、
`json_schema.name = "response"` 和 `json_schema.strict = true`。名称是 OpenAI 必需的标识；
严格模式用来保留 Anthropic 的输出保证，不能退成 `json_object` 或普通文本。流式和非流式
使用同一规则，成功时记一次 `translated_output_format`。

- 两个格式字段都缺失或为 `null` 时，不生成 `response_format`，也不记格式转换。
  `output_config` 的其他参数（如 `effort`）仍忽略，不影响旧格式的识别。
- `output_config` 或格式值形状错误、类型缺失或未知、`schema` 缺失或不是 JSON 对象，
  或两个格式字段都非 `null` 时，返回带源字段路径的 `*bridge.Unsupported`，不派发这次转换。
- 桥接层不改写 Schema 来适配模型。具体上游支持的 JSON Schema 子集由上游校验；
  已派发后若被拒绝，不能删除约束重试。同协议直连不经过上述解析与转换。

## 4. `max_tokens` 的默认值是个有损决定

Anthropic 的 `max_tokens` 必填，OpenAI 的可选。绝大多数 OpenAI 客户端不填（用模型默认）。
两条路：

- **拒绝**：那么只要客户端不填 `max_tokens`，就永远用不了 Anthropic 上游——把功能的主要
  用途砍掉
- **补默认值**：`DefaultMaxTokens`（8192）。有损：本想生成 32k 的请求被截到 8k

取后者，理由是**截断是可观测的**（`stop_reason` 是 `max_tokens`，调用方看得见），
而拒绝是功能整体不可用。默认值取常量、可由上游配置覆盖，并记 `Note`。

## 5. 响应侧映射（非流式）

| OpenAI | Anthropic |
|---|---|
| `choices[0].message.content` | `content:[{type:text,text}]`（空串则不产生文本块） |
| `message.tool_calls[]` | `content:[{type:tool_use,id,name,input}]`，`arguments` 解成对象 |
| `finish_reason:stop` | `stop_reason:end_turn` |
| `finish_reason:length` | `max_tokens` |
| `finish_reason:tool_calls` | `tool_use` |
| `finish_reason:content_filter` | `refusal`（有损，记 `Note`） |
| `choices` 多于一条 | 只取 `index=0`，记 `Note`（配合请求侧的拒绝，正常不会出现） |
| `usage.prompt_tokens` / `completion_tokens` | `input_tokens` / `output_tokens` |
| — | `id` / `type:message` / `role:assistant` / `model` 由转换层补 |

反向同理。Anthropic 的 `thinking` 块**不进 OpenAI 的输出**：它是带签名的思考内容，
不进上下文也不展示；多轮里丢掉历史 thinking 是 API 允许的。这一条也记 `Note`。

## 6. 流式状态机

两个方向都是**有状态**的增量转换，这是这个功能里最容易写错的地方。

OpenAI → Anthropic：

- 第一个 chunk 到达时发 `message_start`（`id` / `model` 从 chunk 取）
- 文本增量：若当前没有打开的文本块，先发 `content_block_start(index=0)`；再发
  `text_delta`
- `delta.tool_calls[]`：每个 `index` 是一条**独立通道**（并发调用时会在多个 index 之间
  交错出现，不能假设顺序）。**参数片段边收边发 `input_json_delta`**，工具块在头片
  （带 `id`/`name`）到达时打开。换块只在当前工具块的参数已经成一个完整 JSON 值时
  发生——Anthropic 的内容块一旦 `content_block_stop` 就不能重开，当前这路参数还没成完
  就换块，它后半截片段会没地方放。所以交错到达时，后来的一路攒在各通道的缓冲里，
  等当前这路成完（或收尾）再整块发出；上游按顺序发（OpenAI 官方如此）时逐片转发，
  客户端实时看到参数流。判据"参数恒为一个 JSON 对象"由 `json.Valid` 把关：空参数
  算没成完（它可能只是还没到），真的没参数时关块前补一个 `{}`
- **`[DONE]` 前没有 `finish_reason`**（工具调用流里常见）→ 按"有没有见过 tool_call"
  推断 `tool_use` / `end_turn`，**不能什么都不发**：不发 `message_delta` 客户端会一直等
- **收尾不在看见 `finish_reason` 的那一刻发生，而是等到 `[DONE]` 或上游断开**。开了
  `stream_options.include_usage` 的上游会把收尾拆成两段：先是带 `finish_reason`、
  `usage` 为空的那条，紧跟着才是 `choices` 为空、只带 `usage` 的那条。前一条一到就
  收尾的话，用量永远落在收尾之后被丢掉。完整累计快照需要在 `message_delta` 中补齐，
  覆盖 `message_start` 中尚未取得实际用量时的占位值
- 流中间报错（`{"error":{...}}`）→ 转成 Anthropic 的 `error` 事件，**此后再不补收尾**：
  补出来的 `message_stop` 会让客户端把半截回答当成一次完整的生成

Anthropic → OpenAI 是逆过程：

- `message_start` → 一条 `delta:{role:"assistant"}` 的 chunk
- `text_delta` / `input_json_delta` → 各自的增量 chunk
- 内容块下标与 OpenAI 的 `tool_calls[].index` **不是一回事**：前者按块排列（中间夹文本
  块就会出现 0/1/2），后者必须从 0 起连续编号，要维护一张映射表
- `thinking` / `redacted_thinking` 块与 `thinking_delta` / `signature_delta` 没有对应物，
  丢掉并记 `Note`
- 合并 `message_start` 与后续 `message_delta` 的累计用量；带 `stop_reason` 的事件或
  `message_stop` 才结束转换，把用量放进最后一个 chunk，末尾补 `[DONE]`

两边的收尾事件都保证**恰好发一次**，即使上游断流（`Close` 兜底）或出现重复的收尾标记。

### 用量快照的约定

原生解析和协议转换采用相同口径：Anthropic 的输入、缓存创建与缓存读取通常来自
`message_start.message.usage`，后续 `message_delta.usage` 按字段替换累计值，不求和。
未提供的字段保留已有值，明确的 `0` 会覆盖旧值；`null` 或空对象不清空已有快照。
总输入量为 `input_tokens + cache_creation_input_tokens + cache_read_input_tokens`，
其中只有缓存读取计入 `prompt_tokens_details.cached_tokens`。非流式转换使用同一公式。
现有数据库没有独立的缓存写入价位，本改动将其纳入非缓存命中输入量，不新增价格规则。

OpenAI Chat Completions 使用最后一个带明确 `total_tokens` 的用量对象，包括全零结果。
这支持官方的单次最终快照和兼容上游的累计快照；`usage: null` 表示未提供新用量。
不支持把每帧数字解释为增量后相加：协议没有可靠的标识可以区分增量和累计值，
增量型上游须先在适配层转换为累计快照。

协议依据：[Anthropic 流式消息](https://platform.claude.com/docs/en/build-with-claude/streaming)、
[缓存用量分解](https://platform.claude.com/docs/en/build-with-claude/prompt-caching)、
[OpenAI 流式用量](https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events)。

## 7. 接线

翻译层是纯函数（`bridge` 包，只依赖标准库），**不碰转发路径**。接线是单独一步，落在
`service/bridge.go`（判断与记账）与 `service/chat.go`（转发路径上的三个接入点）：

- **谁进候选池**：先按启用状态、正权重和请求能力筛选关联，再按 `inferenceTypes(style)`
  选择上游。只有 Chat Completions 与 Anthropic Messages 互转。公开目录 `ServableTypes`
  可合并 Chat 与 Responses，但普通 `openai-res` 不接收 Chat 请求。订阅有独立适配器。

- **直连优先、转换为兜底**：`poolFor` 有同协议 API 时排除互转候选，保留同协议 API
  和适用的订阅适配器。只有订阅时不会排除互转候选。这样现有部署（上游与客户端同协议）
  的候选集与转换功能上线前完全一致，转换带来的语义损失不会悄悄落到本来直连的请求上。
  模型上的 `PreferDirect` 开关可以关掉这条：关掉后整池按权重摇，本协议与可转换协议的
  上游一起参与（给"我就要按权重分配"留的口子）。该列为 NULL（转换功能上线前建的模型）
  时按**开**处理，升级不会静默改变既有流量分配。

- **方向按候选项逐个判**：关闭直连优先后，同一候选池可能混有直连和互转上游，所以
  `TranslatorFor(style, provider.Type)` 在每次 `balancer.Pop()` 之后重新判一次，
  而不是在循环外算一次。

- **请求体：先翻译，再套 `extra_body`**。顺序不能反——`extra_body` 挂在"模型 × 上游"的
  关联行上，是按**上游协议**写的；先套再翻的话，翻译层会把这些键当成不认识的字段丢掉。
  本地 `bridge.Unsupported` 使用 `balancers.Skip`，只移除当前请求中的关联并记录拒绝原因，
  不计全局熔断失败、不消耗外层派发预算。每次跳过都会缩小主池或备用池，两池耗尽即结束。
  上游返回 400/422 后由网关判断能否自愈或换路；自愈不能删除 `response_format`、`output_config`、
  `output_format`、`tool_choice` 或它们的子路径，也不能删除 `parallel_tool_calls`。
  这包括转换后的 `tool_choice.disable_parallel_tool_use`。`top_k` 等可选参数仍可按原策略删除。

- **响应体：翻完再交出去**，且必须在转发与记录**之前**——客户端看到的和 ChatLog 记的
  都得是客户端协议（记录用的 processer 是按客户端协议选的）。流式走 `bridge.BridgedBody`，
  读挂或解不开时先发已翻好的字节，下一次 `Read` 再把错误透出去，不补收尾事件。

- **落库与提示**：`ChatLog.UpstreamStyle` 记上游类型。普通路径由 `RecordLog` 在读完响应后收集
  `BridgeNotes`，同协议上的自愈也可能产生短码。匹配隐私策略时不保存通用转换明细或 IO 正文，
  订阅适配仍可记录固定短码和档位信息。
- **重试时记账跟着尝试走**：一次请求可能试好几家上游，而记账描述的是**产出这次响应的那
  一家**——每次尝试开头清空（`BridgeNotes.reset`），失败的那次把自己的快照进它自己的
  重试日志。不这么做的话，前一家的记账会挂到最终这条日志上，读起来像"产出响应的上游丢了
  参数"。

`Processer` 一侧零改动：它收到的字节流已经是客户端协议。

## 8. 参考实现与它们的坑

看过这几个，坑列在下面（都写进了上面的设计）：

- **litellm #19061**：Anthropic 严格要求 `tool_use` ↔ `tool_result` 一一对应，而 OpenAI
  允许悬空调用与孤儿结果，直接转会让上游 400。对应 §3.3 的清洗
- **litellm #27468**：`function.arguments` 在转换里被 `model_dump()` 吃掉，`tool_use.input`
  变成 `{}`——工具"跑了"但什么参数都没带。对应 §3.1 里"解析不出就拒绝"
- **CLIProxyAPI #5310**：OpenAI 的纯工具调用流**不设 `finish_reason`**，转换层若只在
  `finish_reason` 上发 `message_delta`，客户端会一直等下去。对应 §6 最后一条
- **ghc-proxy 翻译矩阵**：`content_filter` → `refusal` 是有损的；多个 `choices` 只取
  第一条；交错的多 index 工具调用要各自成通道。对应 §5 与 §6
- **Anthropic 自己的 OpenAI 兼容层**是"测试用"的，并且是**静默**丢字段
  （`response_format`、prompt caching…）——正是这里要避免的做法

## 9. 分步

1. **第一步（已完成）**：`bridge` 包 + 两个方向的**请求**互转 + 清洗 + `Note`，
   连同"改了什么"的记账
2. **第二步（已完成）**：非流式响应互转（含错误体）
3. **第三步（已完成）**：流式状态机（两个方向）+ 接到转发路径上的 `BridgedBody`
4. **第四步（已完成）**：接线（候选池与直连优先、`Note` 进 ChatLog、日志页展示）
5. **第五步（已完成）**：拿真实上游（Opencode）端到端跑了一遍，见 §10

第 1–3 步的验收方式：`go test -cover ./bridge/` 语句覆盖 100%；每条新钉再**逐条证伪**
一遍（把源码改坏 → 对应的那条测试必须转红 → 还原）。证伪要区分"断言失败"与"编译不过"：
后者说明变异本身无效，不算数。

第 4 步的验收方式分两层：`service/bridge.go` 里的判断（`ServableTypes` / `preferDirect` /
`TranslatorFor` / 记账盒 / 响应包装）由 `service/bridge_test.go` 逐条钉住并同样逐条证伪；
日志页的呈现由 `webui/src/routes/logs.test.tsx` 的「协议转换」一组钉住（含"同协议直连不摆
这一节"与"码表里没有的新码不把 i18n 键路径漏到界面上"两条反向用例）。

## 10. 端到端验收（`e2e/`）

单元测试只能验"我以为的输入会给出我以为的输出"，验不了"真上游发来的东西长什么样"。
`e2e/` 下因此有一辆车，两轮共用同一套建档与核对逻辑：

- `stub_upstream.py`：双向协议的**桩**上游。它挑剔（按真上游的规矩校验：Anthropic 的
  `max_tokens` 必填、`content` 必须是块数组、`tool_result` 必须有 `tool_use_id`；
  OpenAI 的 role 白名单、`tool` 消息必须有 `tool_call_id`）并留痕（收到的请求体原样写进
  jsonl）。翻译层漏掉的东西会在这里变成一次**可见的失败**，而不是一个"看起来也对"的答案。
- `run_matrix.py --upstream stub`：21 条，两个方向的非流式与流式、工具调用、并发工具结果
  合并、图片、拒答、记账、重试换家、候选池三条拓扑。每发核三处：客户端拿到的形状、
  上游收到的字节、ChatLog 里的 `Style`/`upstream_style`/`bridge_notes`/tokens。
- `run_matrix.py --upstream opencode`：5 条，打真上游 `https://opencode.ai/zen/go/v1`
  （`space-bunny-free`，文档里标着免费；总用量 4 发，`max_tokens` 封在 256）。

这一趟抓出三个真缺陷，都不是单测能发现的：

1. **上游的 `Content-Length` 被原样复制给客户端**（`service/bridge.go`）。翻译后的字节数
   几乎不可能与上游那份相同，`net/http` 据此校验并**掐断连接**，客户端拿到半截响应。
   修法：翻完响应就作废这个头，长度交给分块传输。
2. **Anthropic 的 `content` 字符串简写被当成"翻不过去"**（`bridge/anthropic.go`）。
   Anthropic 允许 user/assistant 把"就一段文本"写成裸字符串，Claude Code 的普通轮次发的
   正是这个形状；只认块数组的话，这类请求会被判成"这个上游用不了"，成因却在翻译层。
3. **非流式的推理内容既不带上也不记账**（`bridge/response.go`）。流式那条路径一直记
   `dropped_reasoning`，非流式连 `reasoning_content`/`reasoning` 两个字段都没声明——同一个
   请求走流式与非流式会给出两份不同的账。顺带查出同类的第四处：`content_filter` ↔
   `refusal` 换档位时只有 o2a 方向记账。

真上游那一轮的日志（`e2e/.run/work-opencode/db/llmio.db`）正好把三条原则都照了出来：

| 用例 | `style` → `upstream_style` | `bridge_notes` | tokens |
|---|---|---|---|
| 直连·OpenAI 客户端→OpenAI 端点 | openai → openai | （空） | 161 / 3 |
| 转换·Anthropic 客户端→OpenAI 端点 | anthropic → openai | （空） | 161 / 3 |
| 流式·同上 | anthropic → openai | `dropped_reasoning` | 161 / 14 |
| 转换·OpenAI 客户端→Anthropic 端点 | openai → anthropic | `defaulted_max_tokens` | 161 / 3 |
| 拒绝·结构化输出（旧版行为，现行映射见 §3.1） | openai → anthropic | （空） | 0 / 0 |

两处细节值得记下来：**直连那一行没有任何记账**（原则 3 的"纯结构重排不记账"）；
**被拒绝的那一发 token 是 0**，因为它一个字节都没发给上游——拒绝发生在翻译层，
不花上游的钱。第三行是免费模型在流里吐 reasoning，翻译层丢掉了原样记了一笔。

### 两个缺陷的来路不同，值得分开记

上面那三个是**验收车自己撞出来的**：桩上游挑剔、留痕，翻译层漏项就变成一次可见的失败。
第四个（`content_filter` 换档位只记一个方向）是顺着第三个查同类时翻出来的。

第五个不是——它是**用户报上来的**：

```
bridge request: cannot bridge to the upstream protocol: messages[1].role: unknown role "system"
```

Anthropic 客户端把 system 塞进了 `messages`（不合规范），o2a 方向拿角色当白名单，整条
请求被拒。单元测试当时**全绿**：既有的反例集合里，"未知角色"举的正是 `role:"system"`
这个例子——测试与实现犯了同一个错，彼此印证，谁也没觉得不对。这正是 §10 开头那句话的
反面教材：单测验的是"我以为的输入给出我以为的输出"。

修法见 §3.4；随后补的一条桩用例（`18 搬运·messages 里的 system`）钉住了这个形状，
并且**证伪过**——把源码改回拒绝，这条用例转红（唯一候选被删光，`balancer pop err`），
其余 20 条不受影响。
