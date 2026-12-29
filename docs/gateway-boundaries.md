# 网关、协议转换与隐私扫描的职责边界

**网关决定是否派发、发给谁、能否再发；协议层解释报文和终态；隐私层决定哪些内容可以离开、哪些原值可以还原。** 三者在 `service` 交接。修改行为时，先找作决定的地方，再检查传递这个决定的调用方。

## 从一个请求看边界

以 [TestPrivacyTrustedBridgeAndBackup](../handler/privacy_test.go) 为例：客户端发 Chat 请求，邮件地址只允许去 `internal`，凭据必须遮盖。候选中有一个域外 Chat 直连和两个域内 Anthropic 线路。

1. 隐私扫描从输入得出域限制和改写结果。网关先排除域外直连，再应用直连偏好。若顺序颠倒，两条合规的转换线路都会被提前排除。
2. 网关选择域内主路，`bridge` 把 Chat 转成 Messages。主路返回 500；该例是普通 API 池，在重试预算内切到备路。备路从本次请求的输入重新准备，不能继承主路的 `extra_body` 或删参结果。
3. 两条域内线路收到邮件地址和凭据的替换标签。备路响应转回 Chat 后，客户端能看到获准还原的凭据；计量使用还原前的响应。域外直连收到 **0 次请求**。

换成订阅与普通 API 混合池时，不能照搬上面的重试判断。[TestPrivacyMixedRoutesRetainReplayGuard](../handler/chatgpt_mixed_test.go) 中订阅被域限制排除，普通 API 返回 502，仍须停止：主路 1 次，备路 0 次。

## 谁作决定

| 要改的行为 | 决策位置 | 交给下一层的内容 |
|---|---|---|
| HTTP 入口、模型权限、取消、响应提交 | [handler/chat.go](../handler/chat.go)、[privacy_forward.go](../handler/privacy_forward.go) | [Before](../service/before.go) 解析模型和能力；入口校验权限，改投模型时重新鉴权。响应交付后由 handler 关闭响应体、取消上游。 |
| 候选、主备、超时、重试和线路健康 | [BalanceChat / chatAttempt](../service/chat.go)、[service/bridge.go](../service/bridge.go)、[balancers](../balancers/) | 只改请求自己的权重表。按每次选中的关联决定转换方向；返回可转发的响应或可公开的错误。 |
| 普通 API 协议互转 | [bridge](../bridge/) | Chat Completions ↔ Anthropic Messages 的请求、响应和 SSE 映射；用 `Note` 报告有损变换，`Unsupported` 表示当前转换无法满足请求。调用方决定是否换路。 |
| 订阅适配与账号 | [internal/planbridge](../internal/planbridge/) 解释 Chat / Responses 和上游 SSE；[internal/chatgpt](../internal/chatgpt/http.go) 管理账号准入、凭据、连接和回调 | `ResponseObserver` 传递完成、截断、失败、用量和实际档位。协议层不操作熔断器或写库。 |
| 策略、检测、遮盖、还原 | [privacy/policy.go](../privacy/policy.go)、[inspect.go](../privacy/inspect.go)、[restore.go](../privacy/restore.go) | `Plan` 给出域和关联限制、改投要求、改写结果或拒绝原因。由 [service/privacy.go](../service/privacy.go) 对照真实线路、策略版本及端点执行。 |
| 用量、费用、日志与审计 | [service/process.go](../service/process.go)、[RecordLog](../service/chat.go)、[RecordPrivacy](../service/privacy.go) | 请求日志按尝试记录线路、计价和结果；隐私审计按逻辑请求汇总，通过 trace 关联。 |

## 请求准备与派发

### 一次请求、一次选路、一次发送

- **请求级**：`chatRequest` 保存总截止时间、换路预算、最近实发失败和基础策略。`MatchRequest` 收集基线及线路条件；只有线路条件时，`ConditionalRoutes` 先确认有适用候选。无关线路的策略不能改变该请求的留存方式。
- **选路级**：有线路条件时，只有 `NeedsPreflight` 要求才提前扫描；每次选路由 `prepareRoute` 用 `ForRoute` 和调用方原文重算。没有线路条件时，`Before.Protect` 先 `Inspect`，换路时用 `SnapshotPreflight` 撤销上次复查增加的限制和授权变化，保留累计审计与扫描开销。改投模型时由 `Include` 合并源与目标策略，不丢弃源限制。
- **发送级**：一次 `chatAttempt` 可以因[自愈](../service/selfheal.go)或 Fast 回退多次进入 `send`。每次都要重验预算和适用的隐私约束。`MaxRetry`、`Plan.Attempts`、扫描工作量与 [handler 内存配额](../handler/privacy_budget.go) 分别约束换路、记录派发、限制扫描和并发占用，不能互相替代。

### 请求体在哪一步改变

1. `Inspect` 遍历调用方输入，处理字段、嵌套内容、图片和同值副本。只有输入阶段能建立可逆映射；[副本传播](../privacy/detect.go)沿用当前扫描阶段与预算。
2. `chatAttempt.prepare` 先做普通协议互转，再合并按上游协议编写的 `extra_body`、清理 `session_id`。订阅在合并后走 `PrepareWithClientTier`。自愈不得删除结构化输出约束。
3. 有 `Plan` 时，`recheck` 每次核对目标域与关联。互转、订阅、额外字段、删参或工具内容降级触发正文复查。订阅 Chat 用 `RecheckConvertedChat` 保留展平前的工具结果检查。复查可以收紧权限，不能把配置带入的值变成可还原秘密。
4. `BuildReq` 构造 HTTP 请求后，有 `Plan` 时网关检查线路版本、策略快照、端点和长度；无 `Plan` 时如果新策略已覆盖该线路，也要停止派发。检查剩余时间后，`Activate(a.body)` 只激活本轮待发正文仍含有的输入标签。换路后仅终态线路的映射可用于回复。

**独立路径**：[count_tokens](../handler/count_tokens.go) 使用独立端点与凭据。隐私启用时 `privateCountTokens` 用 `Match` 匹配请求级策略，检查计数端点及配置版本，拒绝改投，只返回数字，不激活回复映射。[试算](gateway-privacy.md#试算草稿与误报反馈)不派发，命中类别和改写位置不能证明实际出站结果。

## 失败和响应的交接

单次选路由 [attemptPhase.transition](../service/chat_decision.go) 判定允许的下一步。`preparingAttempt` 经 `sendRequest` 进入 `sendingAttempt`；同路自愈和 Fast 回退可再次发送，每次都要检查预算和策略。进入下列任一状态后，这次选路不能再接收动作：

- `reselectRoute`：交还外层重选。`rejectLocal` 不扣换路预算，`retryChat` 只扣一次；新候选使用新的 `chatAttempt`。
- `responseHandedOff`：仅发送阶段可交接响应体与取消函数。此时 handler 还不一定写出了首字节；后续取消、截断或计量失败都不能重新进入派发循环。
- `attemptStopped`：返回失败，不再派发。非法转换不应用线路动作，也不扣重试预算。

| 情况 | 决定与后果 |
|---|---|
| 本地 `bridge.Unsupported` | `rejectLocal + skipRoute`：仅跳过当前关联，不扣外层重试预算、不记全局熔断失败，也不覆盖上一次实发错误。 |
| 混合池出现含糊的 429 | `stopChat + reduceRoute`：可以降权，禁止重放。混合属性在请求级过滤前确定。[replay](../internal/replay/replay.go) 只判断未连接或明确拒绝的证据，`transportError` / `rejectionDecision` 决定下一步。 |
| 取消、超时或策略撤销 | `checkBudget`、`MarkStage` 与 `canceledChat` 区分调用方取消、上游等待和撤销。流已提交时由 `relayBody` 中断传输，不能改发另一条响应或补成功终帧。 |
| Chat Completions 流式记录 | `finish_reason` 仅结束候选，仍可跟随用量帧。`[DONE]` 确认整条响应流结束，不要求先出现 `finish_reason`。缺少 `[DONE]` 的正常 EOF 也记为 `response_stream` 错误；已知用量保留。传输失败优先于结束标记。记录路径不改写已交付内容、不触发重放，普通线路的调度健康反馈仍在交付响应时发生。 |
| 订阅返回 HTTP 200 | 流式和非流式都消费 SSE。[eventHeader.classify](../internal/planbridge/transition.go) 判定终态，成功还须通过对应模式的解码。线路健康由订阅回调更新，不能收到响应头就记成功。 |

**终态与输出字段分开处理。** `response.incomplete` 有有效的 `max_output_tokens` 原因时，两种 Chat 输出均返回 `length`，即使省略 `response.status`。若重复的嵌套 `incomplete_details` 最后为 `null`，观察器仍能看到先前的原因，客户端则保留 `stop`。这条差异由 [TestAdaptRepeatedTerminalMetadata](../internal/planbridge/transition_test.go) 明确约束。

**工具身份要检查两次。** 普通互转可能丢失原调用 ID 或改变工具索引。需要工具还原时，`bridge` 在转换前调用 [ToolResponseGuard](../privacy/tool_bindings.go) 检查上游报文，`privacy` 在客户端协议上重新绑定工具身份，按工具名、路径、类别和整值授权。`MIXED` 类别不能获得工具还原权限，与上面的混合线路 `meta.mixed` 无关。

**写入结果不决定用量。** 非流式响应已包含完整 JSON 和可解析用量时，客户端写入报错仍保留已知用量，记录 `response_stream` 失败，不重放。读取报错且只得到 JSON 前缀时，不从残缺正文推断用量。保护路径只把还原前的正文用于计量，写入失败时不保存原始错误。写入成功只能说明本地写入器接受了数据，不证明客户端已消费。

**回复与计量分开。** 非流式 `RestoreResponse` 返回还原前后两份数据；流式 `forwardChunks` 将转换后的字节分别送入 `Plan.Stream` 和日志管道。仅客户端分支还原。非流式保护响应在还原完成时固定首块耗时和 TPS 的计时终点，后台将用量更新到内存在途记录；客户端写入返回后才将终态和用量一次落库，阻塞期间进程异常退出不保证持久化。匹配观察或保护策略时，`ProtectedDelivery.Record` 和 `recordProtectedStream` 禁用 IO 正文留存，原文审计由独立配置控制。`inspection.finish` 负责结束审计，后台计量持有的内存配额由它自己释放。

## 修改入口与定向验证

| 模块 | 决策与状态归属 | 优先复用的验证 |
|---|---|---|
| 网关 | [chat_decision.go](../service/chat_decision.go) 用 `chatFailure` 构造停止、换路和本地拒绝结果。`BalanceChat` 应用线路动作，`advance` 消费重试预算，分别保留本地拒绝与上次重试失败。 | `service`：`TestBalanceChatMixedTransport`、`TestBalanceChatMixedClientCancellation`、`TestBalanceChatSubscriptionBindRejection`；`handler`：`TestPrivacyMixedRoutesRetainReplayGuard` |
| 订阅协议 | `classify` 只读事件头，`transition` 处理计量和观察器回调。[adapt.go](../internal/planbridge/adapt.go) 校验流式工具完整性，[aggregate.go](../internal/planbridge/aggregate.go) 组装非流式输出。只有校验或组装成功后才报告完成。 | `internal/planbridge`：`TestAdaptTerminalTransitions`、`TestAdaptRepeatedTerminalMetadata`、`TestSubscriptionTerminalObserver` |
| 隐私扫描 | [document.go](../privacy/document.go) 按每层 JSON 的字节偏移收集改写。嵌套文档共享 `scanner` 和 `Plan`，由 `tag` 和 `Activate` 控制可逆映射，嵌套不会重置扫描阶段或预算。 | `privacy`：`TestCopySnapshotAndBudget`、`TestParsedAuthorizationMixedActions`、`TestNestedDepthAndJoinedAudit`；`handler`：`TestPrivacyCrossProviderTools`、`TestPrivacyRouteFailover` |

每步只改一个决策点。先跑对应包的具名测试，再按[任务地图](README.md)补跨层验证；涉及流式或隐私时加 `-race`。验证时同时看实际派发次数、上游收到的内容、客户端结果和落库记录。
