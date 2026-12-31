# 按任务找代码

[首次调用](../wiki/Getting-Started.md) · [本地开发](../wiki/Development.md) · [管理台](../webui/README.md) · [检查范围](commit-check.md) · [分支与发布](fork-maintenance.md) · [应用版本规则](fork-maintenance.md#应用版本规则)

涉及换路、协议互转或响应交接时，先看[网关与协议转换的职责边界](gateway-boundaries.md)。

从仓库根目录运行下表的 Go 检查。新克隆没有 `webui/dist` 时使用 `-tags=devui`。`[no tests to run]` 不代表目标行为已验证。

| 任务 | 从哪里跟踪 | 最小验证 |
|---|---|---|
| 模型关联、档位、峰谷 | [HTTP 绑定](../handler/api_model_providers.go) → [写入事务](../service/routes.go)。HTTP PUT 没传 `peak` 表示清空，服务内部局部更新则保留。提交后才失效缓存。 | `go test -tags=devui ./handler ./service -run 'Test(ModelProvider|UpdateModelProvider|UpdateRoute|RouteWeight)'` |
| 模型目录与关联计数 | [可推理目录](../service/discovery.go) 按调用者和有效线路过滤；[管理台计数](../service/models.go) 是未删除的全部关联，不能据此宣称可用。 | `go test -tags=devui ./handler -run '^TestGetModelListAssociationCounts$'`，再按影响跑根包发现测试 |
| OpenCode v2 自动发现与推理 | [配置生成](../webui/src/lib/opencode-config.ts) → [按协议发现](../handler/models.go) → [真实 CLI 回环测试](../opencode_cli_test.go)。安装 Bun 和 OpenCode v2 后，在临时目录使用合成 Key、本地网关与模拟上游；不需要订阅。 | `go test -tags=devui . ./handler ./service -run 'Test(GatewayOpenCodeDiscovery\|OpenCodeDiscovery\|GetOpenCodeModels\|BuildHeaders\|SubscriptionDiscovery)'`；客户端升级时加跑 `LLMIO_TEST_OPENCODE=1 go test -race -tags=devui . -run '^TestGatewayOpenCode(Discovery\|CLI)$' -count=1 -v` |
| ChatGPT 目录、会话亲和与用量 | [目录替换](../internal/chatgpt/catalog_cache_test.go) → [多轮与换授权](../internal/chatgpt/cache_test.go) → [终态计量](../internal/planbridge/cache_usage_test.go)。区分未上报、零命中和实际读取；会话头不是命中证明。 | `go test -race -tags=devui ./handler ./internal/chatgpt ./internal/planbridge -run 'Test(CatalogCache\|Cache\|InvalidCache\|ChatGPTGateway)'`；安装 Bun 和 OpenCode v2 后，运行 `LLMIO_TEST_OPENCODE=1 go test -race -tags=devui ./handler -run '^TestChatGPTGateway$' -count=1` 检查模拟订阅终态与真实 CLI 的缓存读写统计 |
| 调度、主备、熔断 | [入口](../handler/chat.go) → [能力解析](../service/before.go) → [候选与派发](../service/chat.go) → [调度器](../balancers/)。本次不适用与上游故障分开记录。 | `go test -tags=devui ./balancers ./service ./handler -run 'Test(Breaker|BalanceChat|ChatRoute|ModelRouteCache)'` |
| 协议转换与自愈 | [协议契约](protocol-bridge.md) → [请求转换](../bridge/request.go) → [删参决策](../service/selfheal.go)。不可通过重试丢掉输出约束。 | `go test -tags=devui ./bridge ./service -run 'Test(OpenAIToAnthropic|AnthropicToOpenAI|BalanceChat|PlanDrop)'`；流式改动另跑 `-race` |
| 新上游 / 新协议 | [类型](../consts/consts.go)、[Provider 工厂](../providers/provider.go) 的 `BuildReq` / `Models`、[表单](../webui/src/routes/providers/)。新增协议还要检查 `main.go`、预处理、转换和响应处理。 | `go test -tags=devui ./providers ./bridge ./handler` |
| 订阅与流式响应 | [订阅说明](chatgpt-oauth.md)、[账号](../internal/chatgpt/)、[协议适配](../internal/planbridge/)、[记录](../service/process.go) | `make test-race`；涉及真实账号、网络或额度时先确认授权 |
| 管理接口 | [路由](../main.go) → [处理器](../handler/) → [业务](../service/) → [分域客户端](../webui/src/lib/api/) → [页面](../webui/src/routes/) | 操作对应的 handler 测试、页面测试与 `make check-plan` |
| 数据库与日志维护 | [启动与结构检查](db-schema.md)、[并发策略](sqlite-concurrency.md)、[压缩安全边界](db-compression-safety.md) | `go test -tags=devui ./models ./service`；验证空库、当前库重启与不兼容库拒绝启动 |
| 日志隐私分析 | [管理接口](../wiki/Management-API.md#按需隐私分析) → [输入分析](../privacy/analysis.go) → [会话反馈与复制](../wiki/Logs-and-Compare.md#按需隐私分析) | `go test -race -tags=devui ./privacy ./handler` |

## 文档适用范围

- 日常操作看 [Wiki 导航](../wiki/Home.md)，管理端点看 [管理 API](../wiki/Management-API.md)，路由注册以 `main.go` 为准。
- [前后端对照表](api-frontend-parity.md)、各阶段测量结果、`*-plan.md` 和 `plans/` 用于查当时的决策与取舍，不代表当前端点、行号或完成状态。
- 运行命令以 [makefile](../makefile) 和 [前端脚本](../webui/package.json) 为准。检查失败从 `.artifacts/checks.jsonl` 定位当轮日志，不分享凭据或完整敏感日志。
