# 网关与协议转换的职责边界

**网关决定是否派发、发给谁、能否再发；协议层解释报文和终态。** [日志隐私分析](../wiki/Logs-and-Compare.md#按需隐私分析)仅按需读取已保存的输入，不参与选路、发送或响应处理。

## 谁作决定

| 要改的行为 | 决策位置 | 交给下一层的内容 |
|---|---|---|
| HTTP 入口、模型权限、取消、响应提交 | [handler/chat.go](../handler/chat.go) | [Before](../service/before.go) 解析模型和能力；入口校验权限。响应交付后由 handler 关闭响应体、取消上游。 |
| 候选、主备、超时、重试和线路健康 | [BalanceChat / chatAttempt](../service/chat.go)、[service/bridge.go](../service/bridge.go)、[balancers](../balancers/) | 只改请求自己的权重表。按每次选中的关联决定转换方向；返回可转发的响应或可公开的错误。 |
| 普通 API 协议互转 | [bridge](../bridge/) | Chat Completions ↔ Anthropic Messages 的请求、响应和 SSE 映射；用 `Note` 报告有损变换，`Unsupported` 表示当前转换无法满足请求。调用方决定是否换路。 |
| 订阅适配与账号 | [internal/planbridge](../internal/planbridge/) 解释 Chat / Responses 和上游 SSE；[internal/chatgpt](../internal/chatgpt/http.go) 管理账号准入、凭据、连接和回调 | `ResponseObserver` 传递完成、截断、失败、用量和实际档位。协议层不操作熔断器或写库。 |
| 用量、费用与日志 | [service/process.go](../service/process.go)、[RecordLog](../service/chat.go) | 请求日志按尝试记录线路、计价和结果。 |

## 请求准备与派发

### 一次请求、一次选路、一次发送

- **请求级**：`chatRequest` 保存总截止时间、换路预算和最近实发失败。
- **选路级**：每次选路创建新的 `chatAttempt`，按当前关联准备请求。
- **发送级**：一次 `chatAttempt` 可以因[自愈](../service/selfheal.go)或 Fast 回退多次进入 `send`。每次都要检查剩余预算。

### 请求体在哪一步改变

`chatAttempt.prepare` 先做普通协议互转，再合并按上游协议编写的 `extra_body`、清理 `session_id`。订阅在合并后走 `PrepareWithClientTier`。自愈不得删除结构化输出约束。最后由 `BuildReq` 构造 HTTP 请求。

**独立路径**：[count_tokens](../handler/count_tokens.go) 使用独立端点与凭据，不走模型关联。

## 失败和响应的交接

单次选路由 [attemptPhase.transition](../service/chat_decision.go) 判定允许的下一步。`preparingAttempt` 经 `sendRequest` 进入 `sendingAttempt`；同路自愈和 Fast 回退可再次发送，每次都要检查预算。进入下列任一状态后，这次选路不能再接收动作：

- `reselectRoute`：交还外层重选。`rejectLocal` 不扣换路预算，`retryChat` 只扣一次；新候选使用新的 `chatAttempt`。
- `responseHandedOff`：仅发送阶段可交接响应体与取消函数。此时 handler 还不一定写出了首字节；后续取消、截断或计量失败都不能重新进入派发循环。
- `attemptStopped`：返回失败，不再派发。非法转换不应用线路动作，也不扣重试预算。

| 情况 | 决定与后果 |
|---|---|
| 本地 `bridge.Unsupported` | `rejectLocal + skipRoute`：仅跳过当前关联，不扣外层重试预算、不记全局熔断失败，也不覆盖上一次实发错误。 |
| 混合池出现含糊的 429 | `stopChat + reduceRoute`：可以降权，禁止重放。混合属性在请求级过滤前确定。[replay](../internal/replay/replay.go) 只判断未连接或明确拒绝的证据，`transportError` / `rejectionDecision` 决定下一步。 |
| 取消或超时 | `checkBudget`、`MarkStage` 与 `canceledChat` 区分调用方取消和上游等待超时。流已提交时由 `relayBody` 中断传输，不能改发另一条响应或补成功终帧。 |
| Chat Completions 流式记录 | `finish_reason` 仅结束候选，仍可跟随用量帧。`[DONE]` 确认整条响应流结束，不要求先出现 `finish_reason`。缺少 `[DONE]` 的正常 EOF 也记为 `response_stream` 错误；已知用量保留。传输失败优先于结束标记。记录路径不改写已交付内容、不触发重放，普通线路的调度健康反馈仍在交付响应时发生。 |
| 普通 Responses | 交接响应后独立记录传输结果和流式终态。显式失败记错并保留已知计量；正常 EOF 但没有确认终态时标记 `unconfirmed`，不补帧、不重试。完整输入、输出快照替换旧计量；部分更新只修改有效字段，嵌套 `response.usage` 缺失或为 `null` 时回退同帧顶层 `usage`。 |
| 订阅返回 HTTP 200 | 流式和非流式都消费 SSE。[eventHeader.classify](../internal/planbridge/transition.go) 判定终态，成功还须通过对应模式的解码。线路健康由订阅回调更新，不能收到响应头就记成功。 |

**终态与输出字段分开处理。** `response.incomplete` 有有效的 `max_output_tokens` 原因时，两种 Chat 输出均返回 `length`，即使省略 `response.status`。若重复的嵌套 `incomplete_details` 最后为 `null`，观察器仍能看到先前的原因，客户端则保留 `stop`。这条差异由 [TestAdaptRepeatedTerminalMetadata](../internal/planbridge/transition_test.go) 明确约束。

**写入结果不决定用量。** 非流式响应已包含完整 JSON 和可解析用量时，客户端写入报错仍保留已知用量，记录 `response_stream` 失败，不重放。读取报错且只得到 JSON 前缀时，不从残缺正文推断用量。写入成功只能说明本地写入器接受了数据，不证明客户端已消费。

**出站诊断只做观察。** 普通 Responses 在交接前比较本跳键与所构建的会话头，并按[明确会话线索和线路范围](../wiki/Logs-and-Compare.md#无-io-的-responses-诊断)做短期比较。不得从返回用量中反序列化上游提交的诊断结论，也不得将比较结果用于选路、重试或开启 IO。过期、超限或乱序时宁可缺失比较，也不跨调用方猜测。自定义请求头存在重名时在准备阶段拒绝本关联，不归因给上游。

## 修改入口与定向验证

| 模块 | 决策与状态归属 | 优先复用的验证 |
|---|---|---|
| 网关 | [chat_decision.go](../service/chat_decision.go) 用 `chatFailure` 构造停止、换路和本地拒绝结果。`BalanceChat` 应用线路动作，`advance` 消费重试预算，分别保留本地拒绝与上次重试失败。 | `service`：`TestBalanceChatMixedTransport`、`TestBalanceChatMixedClientCancellation`、`TestBalanceChatSubscriptionBindRejection` |
| 订阅协议 | `classify` 只读事件头，`transition` 处理计量和观察器回调。[adapt.go](../internal/planbridge/adapt.go) 校验流式工具完整性，[aggregate.go](../internal/planbridge/aggregate.go) 组装非流式输出。只有校验或组装成功后才报告完成。 | `internal/planbridge`：`TestAdaptTerminalTransitions`、`TestAdaptRepeatedTerminalMetadata`、`TestSubscriptionTerminalObserver` |

每步只改一个决策点。先跑对应包的具名测试，再按[任务地图](README.md)补跨层验证；涉及流式时加 `-race`。验证时同时看实际派发次数、上游收到的内容、客户端结果和落库记录。
