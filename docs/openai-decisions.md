# OpenAI Decisions 接入设计

目标：支持 [OpenAI Decisions API](https://developers.openai.com/api/docs/guides/decisions) 的原生客户端，让应用通过 LLMIO 对同一份证据做判断、分类和评分。接入协议名为 `openai-decisions`。

## 配置和调用

1. 在「提供商」选择 `openai-decisions` 模板，填写指向上游 `/v1` 的 Base URL 和上游 API Key。
2. 在「模型路由」建立对外别名（例如 `ticket-review`），关联该提供商，上游模型填 `gpt-6-luna`。处理图片时在关联上启用图像能力。使用「连通性测试」发送一条真实的 predicate 请求。
3. 给客户端密钥开放该别名。在「快速开始」选择 **OpenAI Decisions** 复制示例；SDK 需提供 `client.decisions.create`。也可以直接使用 HTTP：

```bash
curl "$LLMIO_URL/v1/decisions" \
  -H "Authorization: Bearer $LLMIO_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"ticket-review","input":"订单被重复扣款。","questions":[
    {"name":"duplicate","type":"predicate","instructions":"是否报告了重复扣款？"}
  ]}'
```

## 后端契约

- `POST /v1/decisions` 和 `POST /openai/v1/decisions` 使用同一处理器、Bearer 鉴权、模型白名单与 32 MiB 请求上限。`model` 是对外别名；`input` 是字符串或数组；`questions` 是有序数组（1–400 项）。此协议返回单个 JSON 响应，不接受 `stream`。
- 复用现有转发、关联配置、代理、自定义请求头和计费链路。仅选择 `openai-decisions` 提供商。原生上游地址是 `{base_url}/decisions`，替换顶层模型别名；应用已有的会话字段剥离与显式 `extra_body` 配置。除这些配置外，保留请求字段，不把题目改写成提示词。上游模型列表沿用 `GET {base_url}/models`。
- 网关验证请求外层结构；题型、选项、评分等级和多模态内容的细节由上游验证。上游 400/422 直接结束请求，返回对应状态及有效 JSON 错误体；不通过删字段重试。其他上游故障沿用网关现有的重试、备用关联及最终错误处理。
- 成功时直接转发响应；数组顺序、逐题 `refusal`、布尔选项、概率和小数评分均保留。日志使用 `openai-decisions` 标识；用量从 `usage.input_tokens`、`output_tokens`、`total_tokens`、`input_tokens_details.cached_tokens` 读取。完整输入输出受现有 IO 日志配置控制。
- 聊天模型列表不公布仅关联决策上游的别名。快速开始分别查询聊天与决策候选；两类请求不互转，也不会通过跨类回退处理失败。协议类型与价格使用现有数据库字段，无需迁移或改动旧配置。

## 管理界面

供应商管理从服务端模板加载协议。快速开始通过 `GET /api/models/select?type=openai-decisions` 读取关联别名，按选定密钥的模型范围筛选，提供 curl、Python、TypeScript 示例并禁用流式开关。没有匹配的别名时显示配置指引。

请求日志详情按数组位置对照问题与答案。判断题显示成立概率；选择题和评分题分别显示选中项或原始分数，并可展开各选项或等级的概率分布。单题拒答、缺失答案、名称或类型不匹配都在该位置标注，不挪用下一题的结果。下方可分别展开、复制请求与响应 JSON，核对多模态输入、用量和完整精度。

## 验收

| 场景 | 检查 |
| --- | --- |
| 首次配置 | 以两个入口分别发送上述请求；上游收到真实模型名及提供商凭证，客户端收到原始决策 JSON。 |
| 协议隔离 | 只配置聊天提供商时，决策流量不得发给聊天端点，反向亦然。 |
| 请求边界 | 鉴权缺失、模型无权、超过体积限制、空题集或要求流式时，均不得调用上游。 |
| 可观测性 | 返回一批包含拒答和正常答案的问题，检查 HTTP 成功、答案顺序、日志用量与缓存读数；关闭 IO 日志后仍应记用量。 |
| 前端 | 选择别名并切换三种示例语言；查看决策日志；切回 Responses 后仍可启用流式。 |
