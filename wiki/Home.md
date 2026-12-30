# LLMIO Wiki

LLMIO 是一个用 Go 编写的 LLM 网关。它在客户端和上游模型服务之间提供统一的 REST API、按权重分配请求、失败重试、协议互转、用量记录和管理界面。

[快速开始](Getting-Started.md) · [部署](Deployment.md) · [API 接入](API-Access.md) · [开发与测试](Development.md)

客户端可通过 OpenAI、Anthropic 或 Gemini 协议接入对应上游或兼容的第三方服务。网关按模型关联转发请求，将结果、耗时、Token 和费用写入本地 SQLite。

![LLMIO 架构](images/architecture.svg)

## 适合哪些场景

- 一家上游不够用，需要在多家提供商之间分配请求。
- 不同客户端使用不同协议，但希望共用同一批上游。
- 需要按密钥限制可用模型，并统计每个项目、模型、提供商的用量。
- 需要查看每次请求的 TraceID、首包耗时、Token、缓存命中与费用。
- 需要在不依赖外部数据库的情况下部署一个单二进制服务。

## 文档导航

| 目标 | 页面 |
|---|---|
| 从零启动并完成第一次请求 | [快速开始](Getting-Started.md) |
| Docker、二进制、反向代理、升级与备份 | [部署](Deployment.md) · [升级前必读：旧隐私策略与审计数据将删除](Deployment.md#升级前确认隐私保护已移除) |
| 理解提供商、模型、关联、密钥与日志的关系 | [核心概念](Core-Concepts.md) |
| 添加提供商与模型，配置能力、权重与价格 | [提供商与模型](Providers-and-Models.md) |
| 了解调度、重试、熔断、备用关联与参数自愈 | [调度与可靠性](Routing-and-Reliability.md) |
| 让 OpenAI 客户端访问 Anthropic 上游，或反向 | [协议互转](Protocol-Bridge.md) |
| 查询端点、鉴权方式与 curl 示例 | [API 接入](API-Access.md) |
| 逐页了解控制台 | [控制台指南](Console-Guide.md) |
| 分析页面的指标口径与筛选方式 | [用量分析](Analytics.md) |
| 请求日志、会话对比、IO 记录与清理 | [日志与对比](Logs-and-Compare.md) · [按需隐私分析与复制给 Agent](Logs-and-Compare.md#按需隐私分析) |
| 配置余额与套餐余量数据源 | [套餐余量](Quota.md) |
| 配置分时段价格与工作日日历 | [峰谷计费](Peak-Billing.md) |
| 压缩历史正文、回收空间、重整数据库 | [数据库维护](Database-Maintenance.md) |
| 环境变量、系统配置卡片与策略配置 | [配置说明](Configuration.md) |
| 管理接口清单与请求示例 | [管理接口](Management-API.md) |
| 本地开发、测试与构建 | [开发与测试](Development.md) |
| 常见错误的定位与处理 | [故障排查](Troubleshooting.md) |
| 限制、边界与常见问题 | [常见问题](FAQ.md) |

## 阅读顺序

首次使用：[快速开始](Getting-Started.md) → [核心概念](Core-Concepts.md) → [提供商与模型](Providers-and-Models.md) → [API 接入](API-Access.md)。已有实例可直接查[配置说明](Configuration.md)与[管理接口](Management-API.md)。

## 版本说明

本 Wiki 随 `enoch-robinson/llmio` 源码维护，不对应固定发行版。`main` 用于集成与发布，`master` 仅镜像上游。镜像为 `ghcr.io/enoch-robinson/llmio:latest`。通过 [GET /api/version](Management-API.md#监控与分析) 核对运行版本，再查对应版本的 [README](../README_cn.md) 与[路由](../main.go)。

截图来自开发构建，版本可能显示为 `dev`，布局和字段可能与当前版本不同。图中的提供商、模型和请求均为演示或测试数据。

## 相关链接

- 本 Fork：<https://github.com/enoch-robinson/llmio>
- 发布包：<https://github.com/enoch-robinson/llmio/releases>
- 问题反馈：<https://github.com/enoch-robinson/llmio/issues>
- 上游仓库：<https://github.com/atopos31/llmio>
- 许可证：[MIT](../LICENSE)
