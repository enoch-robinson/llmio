# ChatGPT OAuth：个人自托管

这是一个仅供本人使用的单账号集成。设置管理员 `TOKEN` 后即可从「供应商」发起连接。不会自动登录，也不会读取 OpenCode、Codex 的登录缓存。LLMIO 负责交换和刷新令牌，设备只持有各自的网关 Auth Key。

**启用前确认资格。** [OpenAI 的开源客户端说明](https://developers.openai.com/siwc/token-sharing-open-source)与[自托管 VM 说明](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms)描述了开源应用、同一用户及工作区和自托管凭证。它们没有明确确认独立 API 网关给多个客户端转发订阅请求的适用条件。请先确认自己的使用方式获准。不要向他人开放、转售或共享账号。仅在受控网络内使用；不需要此功能时设置 `LLMIO_CHATGPT_DISABLED=true` 并重启。

## 设置服务

1. 使用独立、随机的 `TOKEN` 保护管理员接口。保留原有 SQLite 数据卷，**同一份凭证只运行一个实例**，不要从同一备份并行运行两个刷新进程。
2. **默认无需另设密钥。** 首次带有效管理员 `TOKEN` 启动时，网关在数据库同目录生成 `.credential.key`（32 字节随机值，Base64 编码，Unix 权限 `0600`）。默认路径 `db/.credential.key`，Docker Compose 持久化 `./db:/app/db` 即可。备份时包括隐藏文件并单独保管密钥副本；Windows 需通过目录 ACL 限制访问。自动模式能保护单独泄漏的数据库，不能防御整个数据卷被复制。演示环境不自动生成。

   **自定义密钥优先。** 旧部署保留原配置。若需分离存储或文件系统不支持硬链接，可在首次启动前配置 `LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE`（如 Docker Secret `/run/secrets/llmio_key`）或 `LLMIO_CREDENTIAL_ENCRYPTION_KEY`，二选一。新部署可在私有目录执行 `umask 077; set -C; openssl rand -base64 32 > llmio.key`。勿复用管理员 `TOKEN`。已有加密记录时更改密钥必须走轮换流程。
3. 重启服务。将管理和推理端口限制在自己的设备间，远程必须用 HTTPS。反向代理须保留 `/api/chatgpt` 和 `/oauth/chatgpt/` 路径，不记录请求体、响应体或认证头，不缓存；推理路径关闭缓冲。不要将管理端 `TOKEN` 分发给设备。服务器必须能够直连 `auth.openai.com` 和 `api.openai.com`；授权、刷新与订阅推理不使用环境代理或供应商自定义代理。
4. **授权助手**：优先使用服务端可执行文件旁 `helpers/` 中的文件。Docker 镜像不再内置助手，默认设置 `LLMIO_AUTH_HELPER_DOWNLOAD=1`。仅在管理员点击下载且本地缺少对应文件时，网关才从 GitHub Release 获取该平台的助手，并依据内嵌的[版本与 SHA256 清单](../handler/auth-helpers.sha256)校验。启动、查询状态和本机直接授权不需要访问 GitHub。下载失败时检查网关能否访问 `github.com` 和 `release-assets.githubusercontent.com`，或按下方方式部署本地助手。原生发行包仍保留 `helpers/`，默认不联网获取助手。

   远端下载使用 HTTPS 直连，不读取 `HTTP_PROXY` 或 `HTTPS_PROXY`，上游超时 30 秒。每个实例最多同时向两个客户端提供远端助手；建议在反向代理为下载路径设置发送超时，避免慢连接长时间占用名额。

   **无 GitHub 网络的部署**：在可信机器上从对应版本的 `auth-v*` Release 获取助手，并用对应网关源码中的 `handler/auth-helpers.sha256` 核对文件；也可运行 `sh scripts/build-auth-helpers.sh helpers` 从可信源码构建。只需放入浏览器所在系统和架构的文件，保留原文件名。挂载目录需由管理员维护，不要使用数据库卷、符号链接或不可信文件。本地挂载是受信任的覆盖，不依赖远端清单。合并以下设置到现有 Compose 服务，保留原有环境变量和数据库挂载：

   ```yaml
   services:
     llmio:
       volumes:
         - ./helpers:/app/helpers:ro
       environment:
         - LLMIO_AUTH_HELPER_DOWNLOAD=0
   ```

   禁止下载助手不影响本机直接授权；登录与推理仍需访问 OpenAI。

## 授权与连接

1. 在「提供商管理 → 添加提供商」中选择 ChatGPT；已有连接从列表进入管理。浏览器与服务端在同一台电脑且共享网络时，通过 `http://127.0.0.1:7070` 直连，点击本机连接即可。出现端口映射、SSH 隧道或浏览器无法到达回调地址时请取消后改用助手。
2. **Docker 隔离网络、反向代理或 VPS**：发起配对，按浏览器电脑（不是服务器）的系统和 CPU 选择助手下载，在下载目录执行面板命令。支持 Windows、macOS、Linux 的 amd64 和 arm64。类 Unix 系统先执行 `chmod +x 文件名`。核对目标为本人管理的网关，交互式输入一次性配对码，打开助手打印的本机链接。配对有效期 5 分钟，领取后原码立即失效。助手不需要管理员 `TOKEN` 或加密密钥。

   两种方式都在 `auth.openai.com` 核对账号、工作区和权限。临时回调只监听浏览器电脑的 `127.0.0.1`，不需要开放 Docker 或 VPS 端口。网关使用 PKCE 交换并验证身份。不要转发配对码、登录链接或回调地址。重新授权须使用原注册账号；失败不会清空旧授权。

   **快速创建模型与密钥**：同步成功后选择上游模型，确认对外模型名（默认使用上游模型 ID）和密钥名称。创建后分别复制 Base URL、API Key 和模型名到客户端，优先使用 Responses，也支持 Chat Completions 兼容模式。密钥默认隐藏，关闭弹窗会清除本次显示的密钥。新密钥仅允许本次选择的逻辑模型（默认一个，勾选 Fast 别名时两个）。如果同名模型已有唯一、启用、非备用且映射和速度策略匹配的当前订阅关联，可直接复用；其他供应商的关联保持不变。如果同名模型仅有普通 API 关联，请按第 3 步手动添加订阅关联。快速创建成功后可跳过第 3、4 步。
3. 首次成功后自动创建 `ChatGPT OAuth` 供应商，读取该账号可见的模型。在模型页选择已有逻辑模型或新建模型（如 `personal-code`），关联这个供应商和已同步的上游模型，按实际支持情况开启工具、图片等能力。普通 API 与订阅可以使用同一个对外模型名。同步只更新可选目录，不自动发布新模型，也不覆盖别名。
4. 在「密钥管理」选择或创建 API Key。**全模型权限包含已发布的 ChatGPT 模型，已有全模型密钥升级后也会生效**。升级前请检查密钥持有者及用途，不希望使用订阅额度的密钥应改为仅授权指定模型。受限密钥需要勾选目标逻辑模型（如 `personal-code`）。管理员 `TOKEN` 不能代替 API Key 访问订阅模型。

   **可选：OpenCode V2**。在「快速开发 → OpenCode」选择已启用、未过期且有权访问目标模型的 API Key。使用默认的 Responses、网关的 `/v1` 地址和未占用的提供商 ID。高级设置支持多选协议和切换「仅显示原生协议模型」。

      ![快速开发中的 OpenCode 配置预览和接入步骤（模拟数据）](quickstart-opencode.png)

   - **新建配置**：没有配置文件时，下载 `opencode.json`。
   - **合并已有配置**：选择 `opencode.json` 或 `opencode.jsonc`，在浏览器本地合并，核对新增项后下载 `opencode.merged.jsonc`。原文件不会上传或被覆盖。副本保留已有凭据，请勿分享或提交到仓库。

   也可以复制 `providers` 片段，手动加入现有 `providers` 对象，不要替换整个文件。生成的条目只引用环境变量，不写入真实密钥。启动 OpenCode 前，将 `env` 指定的环境变量设为所选 API Key 的值。模型按密钥权限和协议自动发现，在 `/models` 中选择模型（如 `llmio/personal-code`）即可，无需修改默认模型。
   **输出上限**：OpenCode 等客户端可能自动附加输出上限。仅在 ChatGPT OAuth 渠道，网关会移除顶层 `max_output_tokens`、`max_tokens` 和 `max_completion_tokens`，并在日志详情的协议转换说明中标记。订阅请求不执行这些上限，实际输出可能更长。需要强制限额时，请使用支持该参数的普通 API 渠道。
5. 先检查 `GET /v1/models`，再进行一次小请求。后者使用本人 ChatGPT 计划或积分；在 [ChatGPT 用量管理](https://chatgpt.com/settings/usage) 核对。LLMIO 日志按设备 Key 记录调用，订阅用量不是 API 价格，不根据 token 数推算官方剩余额度。

## 模型能力与客户端兼容

- 账号目录只用于确认模型是否可见，不保证某项能力可用。快速创建时可勾选工具调用（默认开）、图片输入、结构化输出（默认关）。复用已有模型只创建密钥，不修改关联。已有模型请在模型管理中编辑关联；未开启相应能力时，图片或 JSON Schema 请求可能在路由阶段被拒绝。
- 在模型的「公开元数据」中填写已确认的上下文、最大输出、推理档位及默认档位。订阅路由不再借用同名普通 API 的公共目录值；未确认的值留空。声明上限用于客户端规划，不代表请求可以指定输出硬上限。变更后让客户端重新发现模型。
- 请求须携带完整历史。支持函数工具、拒答历史、已完成的 `web_search_call` 和回答引用；联网搜索仍取决于模型和工作区。Chat 可用 `type: "file"` 的 `file.filename` 和 `file.file_data` 提交内联文件；不代为上传或下载文件，不接受 `input_file` 的 `file_id` 或 `file_url`。实际文件类型和大小还受模型限制。
- 采样、截断、旧版 `prompt_cache_retention` 等无法执行的设置会被移除，日志记录固定字段名，不记录字段值。不能安全忽略的会话引用、工具预算、审核策略和不支持的托管工具会明确拒绝。Chat 流仅在 `stream_options.include_usage: true` 时发送独立的 `choices: []` 用量块；网关计量不依赖此开关。
- HTTP 200 仅表示已开流。检查 `response.completed`、`response.failed`、`response.incomplete` 或 `error`；未确认终态的 `[DONE]` 不能证明成功。部分完成时仍返回已有输出、记录可用的用量，不自动重发；日志归入错误并单独标注 `response.incomplete`，原因仅保留 `max_output_tokens`、`content_filter` 或 `unknown`。

## 使用 Fast

Fast 调整同一模型的处理速度，不降低 `reasoning.effort`，也不保证每次请求都加速。**可能消耗更多订阅额度或积分。** [普通 API 的 Fast 说明](https://developers.openai.com/api/docs/guides/fast-mode/)不代表你的 ChatGPT 订阅或工作区也支持该档位。

- **OpenCode 或仅能选模型名的客户端**：快速创建时勾选同时创建 Fast 模型，例如普通名 `personal-code`，Fast 名 `personal-code-fast`。客户端刷新目录后选择对应模型。两条新关联分别采用「仅标准」和「强制 Fast」，共享同一个真实上游 ID。网关不会猜测或裁剪 `-fast` 后缀。也可在模型管理中单独创建关联并给不同设备分配不同模型权限。
- **支持请求参数的客户端**：在 `/v1/responses` 或 `/v1/chat/completions` 的请求顶层指定 `"service_tier":"fast"`，也接受 `"priority"` 并统一转为 `"fast"`。示例：`{"model":"personal-code","input":"解释这段代码","service_tier":"fast","reasoning":{"effort":"high"}}`，需使用允许客户端指定 Fast 的关联。`flex`、`ultrafast` 等未实现的档位会返回 400。普通 API 渠道不使用订阅策略。

| 关联速度策略 | 未传、`null` 或 `auto` | `default` | `fast` / `priority` |
| --- | --- | --- | --- |
| 跟随客户端 `client` | 上游默认 | 标准 | Fast |
| 仅标准 `standard` | 标准 | 标准 | 拒绝 |
| 默认 Fast `prefer_fast` | Fast | 标准 | Fast |
| 强制 Fast `fast` | Fast | 拒绝 | Fast |

升级前已有的关联默认跟随客户端。**以前被移除的客户端 `service_tier` 现在会生效**。若不希望设备请求 Fast，请把关联设为「仅标准」，并检查全模型密钥。订阅关联的额外请求体 `extra_body` 不能指定或覆盖速度档位。双建时，复用的基础关联可以是「跟随客户端」或「仅标准」，复用的 Fast 关联必须为「强制 Fast」。复用不会更改原策略、能力或其他密钥；同名冲突时整次创建回滚。

**降级与额度保护**：默认不重试标准档。管理员可按关联开启降级。只有上游在开流前以 HTTP 400/422 明确拒绝 Fast 参数，且只返回完整的错误对象、没有输出或用量时，才在同一授权、同一模型上显式发送一次 `"service_tier":"default"`。超时、权限不足、普通 429、额度耗尽或 SSE 失败不会触发标准档降级。切换供应商是独立的模型路由行为，下一条关联从原始请求处理档位，不继承此次降级。即使禁用网关重试，上游也可能自行返回标准档。`LLMIO_CHATGPT_FAST_CONCURRENCY` 可单独限制同时运行的 Fast 请求（1–1024）。未设置时跟随总并发，两者都未设置时不限并发。设置了总并发时，Fast 也占用总并发名额，不能突破总上限。达到 Fast 上限且无可用回退时返回 429 `subscription_fast_busy`。

**验证与统计**：

1. 在 ChatGPT OAuth 面板选模型并确认「测试 Fast」。这会用当前授权发送一次固定短提示，可能消耗额度；普通模型同步不会触发它。目录明确列出支持的档位时只标记「已声明」，上游有效终态报告 `fast` 或 `priority` 才确认加速，报告 `default` 表示实际使用标准，未报告则保留「未确认」。不要用延迟或别名推断实际档位。
2. 明确的 Fast 不支持、受限、暂不可用或额度耗尽按当前授权和上游模型单独记录，不影响标准请求。Fast 临时退避后可重试；Fast 专属额度耗尽后，先在官方确认恢复，再手动验证。未确认实际 Fast 的测试不能解除耗尽暂停。运行时观测不跨重启或重新授权。普通账号级限额、鉴权和工作区限制仍按下文处理。
3. 日志详情区分请求档位、实际档位、网关重试和上游降级。面板汇总当前授权最近 24 小时内保留的带档位日志：一次网关降级仍计为一次 Fast 请求。确认率为成功且确认使用 Fast 的请求数除以 Fast 请求数；降级次数只计明确报告标准档的 Fast 请求。Fast tokens 包含失败终态明确报告的 Fast 用量。首块时延、TPS 使用成功且实际档位已知的有效样本平均值。手动验证不计入设备日志，统计不是官方额度或费用。
4. 管理员接口：`POST /api/chatgpt/setup` 可传同级 `fast_model`；关联写入使用 `tier_policy` 和 `fast_fallback`。`POST /api/chatgpt/fast/test` 需要 `upstream`、当前 `authorized_at` 和 `confirm:true`，返回 `fast_status`；`GET /api/chatgpt/fast/stats?authorized_at=…` 仅查询本地统计，传入的授权时间与当前账号不符时拒绝返回数据。

![Fast 验证与统计（模拟数据）](chatgpt-fast.png)

## 提示缓存

新建 ChatGPT OAuth 线路默认开启「自动关联会话」，包括快速配置创建的标准和 Fast 线路。无需单独配置缓存参数。要关闭，在「模型管理 → 模型关联」编辑线路，展开「高级设置」并关闭开关。关闭后网关不再额外添加会话头，仍保留客户端的缓存参数。

**已有线路不自动修改。** 升级或快速配置复用已有线路时，保留原设置（旧空值视为关闭）。本次默认值调整无需改表；跨版本升级仍按 [SQLite 启动迁移](db-schema.md#启动迁移)备份并验证。打开「提供商管理」中的 ChatGPT 账号面板可查看未开启的线路数。「全部开启」需再次确认，包含该提供商曾手动关闭的线路及停用线路，但不会启用线路本身。账号或待修改的线路变化时需重新核对。「保持现状」仅在当前浏览器隐藏此提供商的建议，仍可单独编辑线路。

开启后，LLMIO 按 [Codex 的会话头约定](https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/requests/headers.rs)向官方推理端点发送 `session-id` 和 `thread-id`，不发送下划线形式的 `session_id`。这有助于上游识别连续请求，不保证缓存命中。

- 会话依次取有效的入站 `session-id`、`X-Opencode-Session`、请求体 `prompt_cache_key`。线程依次取有效的 `thread-id`、`X-Opencode-Session`、已选会话。子线程可以共享父会话而保留独立的线程标识。
- 标识限 1–64 位 ASCII 字母、数字或 `_.:-`。重复或无效的头不参与选择。入站、出站都无缓存键时仍可使用有效会话头；若缓存键被新增、删除、替换或本身无效，则跳过增强。没有会话线索时不随机补值。
- 头值是按授权时间、设备 Key 内部编号和实际模型隔离的稳定摘要，不原样转发设备头。自动关联不改变请求体缓存键、日志 Session ID、追踪标识或重试行为。旧日志的「已应用会话头」可能指旧版 `session_id`，请用升级后的新请求验证。

不开启 IO 也可在日志详情的 Token 使用区查看缓存读取结果、命中率和自动关联是否应用。展开「技术细节」或复制诊断可查看缓存键是否存在、出站请求是否设置会话头、缓存模式、输入内容与工具结果的显式断点数以及跳过原因。订阅日志的「本跳缓存键变化」（`prompt_tokens_details.cache_diagnostic.key_changed`）比较本机入站和订阅请求准备后的 `prompt_cache_key`：新增、删除或替换字符串键为 `true`，相同为 `false`；两端均无键、类型无法比较或旧日志没有此字段时不显示。它不比较相邻请求，也不代表上游接受或复用了缓存。诊断不保存键值或摘要；开启 IO 时，保存的入站正文仍可能含原始键。

多层转发时，普通 Responses 线路和订阅线路都记录响应中有效的缓存读取、写入和 TTL 数值，但只有订阅线路记录上述会话策略和本跳变化。要排查连续为零，先在订阅节点按时间先后勾选两条已记录 IO 的成功 Responses 请求，进入「对比」核对入站键、工具、历史前缀和已保存的响应终态。对比不会重放请求。

读取量取自终态 `usage.input_tokens_details.cached_tokens`。写入量取自同一对象的 `cache_write_tokens`，`cache_write_tokens_details` 可分别报告 `ttl_30m_tokens` 和 `ttl_12h_tokens`。缺失不按零处理，旧日志不回填。读取和写入均属于输入，不重复计入总量。仅在计数完整且一致时展示普通输入（输入减去读取和写入）；写入不算命中。不要把 IO 中单条消息的细分统计相加。

要比较两种策略，请在确认额度开销后，使用同一授权、设备、模型和档位，为每组准备不同但等长的合成长前缀，保持各组内的键和工具定义不变。顺序发送一次预热和三次仅在末尾追加内容的请求，对比后续读取、写入和首包时间。若上游未报告写入量，不能据此认定没有建立缓存。

Responses 和 Chat Completions 的订阅请求会保留 `prompt_cache_key`、`prompt_cache_options` 及输入内容块上的 `prompt_cache_breakpoint`，包括带断点的工具结果。网关不会自行添加断点或开启延长保留。若使用 `explicit` 模式，请在可复用内容块上设置断点，而不是放在 `additional_tools` 上。是否支持、是否命中和额度消耗由上游决定。参见 [OpenAI 缓存说明](https://developers.openai.com/api/docs/guides/prompt-caching/)和[订阅预览限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)。

新订阅请求有输入用量时，日志的「未上报」表示终态没有提供 `usage.input_tokens_details.cached_tokens` 数值（日志 API 的 `prompt_tokens_details.cache_unreported` 为 `true`），`0%（0）` 表示明确报告零读取。没有输入时列表显示 `—`。旧日志不能追溯区分未上报和零命中。下图为模拟数据：

![请求日志的缓存读取状态](chatgpt-cache.png)

## 查看用量

「提供商管理」负责登录、同步和设备配置。通过官方用量链接查看订阅额度，网关统计在「分析 → ChatGPT」，更新统计不会发起额外推理。

- **网关用量**：按本次授权以来保留的 ChatGPT 请求日志，分别统计滚动 5 小时、7 天。只统计已经落库的终态请求；失败请求如有上游用量，也计入消耗。输入包含缓存读取，缓存占比是缓存输入除以全部输入，不能再把缓存加到总量。模型排行按输入加输出排序，最多显示 5 个。日志中输入、输出均为零时无法区分缺失和真实零值，按未报告处理。清理日志、重新授权或异步写入延迟会影响统计。这里不含其他客户端绕过网关的调用，也不是官方额度窗口。

每个时段的 `cache_reported_input` 是有效上报缓存读取量的输入 Token 之和，包含明确上报零读取的请求，不包含读取量缺失、无效或超出输入量的请求。`reported` 仍是有输入或输出用量的请求数。计量覆盖率为 `cache_reported_input / input`，缓存命中率为 `cached / cache_reported_input`，输入缓存占比为 `cached / input`。没有有效上报时不显示命中率和输入缓存占比；没有输入时三个比率都不可计算。旧日志已把缺失记成零且无标记的，无法追溯区分。

例如，两次请求各输入 10,000 tokens，第一次报告读取 8,000，第二次未上报。计量覆盖率为 50%，已计量部分的命中率为 80%，全部输入中可确认的缓存占比为 40%。这些指标不是订阅折扣或剩余额度。

管理接口（需管理员 `TOKEN`）：`GET /api/chatgpt/usage` 返回 `authorized_at`、`as_of` 和 `periods`。旧的 `/api/chatgpt/quota` 和 `/api/chatgpt/diagnostics` 已移除。普通请求速率、`Retry-After`、429 或单次推理 token 数均不作为订阅剩余比例或重置时间。

## 运行与恢复

### 同一模型使用订阅和普通 API

- **共同分流**：把两条关联都设为主线路，使用模型原有的负载均衡策略和权重。订阅可与同协议普通 API 一起参与 Chat 或 Responses 调度，开启「优先同协议」也不会排除它。仅支持 Responses 的普通 API 不接收 Chat 请求。
- **主备切换**：例如把订阅设为主线路、普通 API 设为备用，或反过来。主池耗尽才启用备用；要在首次派发失败后再尝试一家，模型的 `max_retry` 至少为 2。普通 API 的 429 沿用原有降权策略，不会直接移出主池；如果只有这条主线路且一直限流，重试可能用尽而不会切到备用。停用、不符合请求能力的关联不参与派发。
- **权限与发现**：API Key 按逻辑模型授权。管理员 `TOKEN` 不能调用订阅；如果允许管理员推理，可使用该模型的普通 API。订阅未连接、暂停或上游模型不在账号目录时，不影响其他可用关联。`/v1/models` 和 OpenCode 按调用者权限与协议显示可用模型。
- **重试与记账**：只有能确认未产生输出的故障才允许换渠道，例如连接未建立或上游返回完整的 HTTP 503 错误对象。已经开流、出现输出或用量、派发后失联等结果不明确的请求不重放。每次尝试分别使用对应供应商的凭据和协议。订阅用量计入对应账号，普通 API 按实际关联计价。
- **订阅响应熔断**：开启模型熔断后，订阅上游返回 HTTP 200 不代表成功。流式和非流式请求都以订阅响应终态为准：明确的 `server_error` 计一次失败，正常完成会清零关闭态下的失败计数。客户端取消、参数错误、未完成或原因不明的响应不改变计数。达到 5 次失败后，后续新请求会在冷却期内跳过该关联；不会把已开流的请求再发给备用线路。

### 账号运行与恢复

**网关默认不限制 ChatGPT OAuth 并发，也不排队。** 面板显示当前并发数和「未限制」。这只影响本地网关，不改变 OpenAI 的限流或订阅额度。高并发可能增加资源占用和上游限流风险。

以下环境变量均可选，设置时填写 1 到 1024 的整数，修改后重启服务。要取消限制，请移除对应变量，不要填 `0`。

- `LLMIO_CHATGPT_CONCURRENCY`：同一网关实例内该账号的总并发上限。要保留旧版默认行为，设置 `LLMIO_CHATGPT_CONCURRENCY=4`。
- `LLMIO_CHATGPT_QUEUE_SIZE` 和 `LLMIO_CHATGPT_QUEUE_SECONDS`：仅设置总并发上限后生效，默认允许 20 个请求等待，最长 60 秒，也受模型响应头超时约束。单独设置排队参数不会开启并发限制。
- `LLMIO_CHATGPT_DEVICE_CONCURRENCY`：单个设备 Key 的并发上限。它和 [Fast 上限](#使用-fast) 都可独立启用，无需设置总并发。

管理接口中，`concurrency` 和 `fast_concurrency` 为 `0` 表示对应并发未限制；队列未启用时 `queued`、`queue_size` 和 `queue_seconds` 均为 `0`。`active` 和 `fast_active` 始终统计当前请求数。

- 官方上游固定为 `https://api.openai.com/v1/responses`，不透传设备请求头。Responses 优先，Chat Completions 提供兼容转换。上游使用 `store:false`、`stream:true` 和完整历史，不支持依赖服务端保存会话的 `previous_response_id`。部分参数和托管工具受[官方预览限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)约束。模型关联的连通性检查只核对官方目录，不消耗推理额度。
- `LLMIO_CHATGPT_IDLE_SECONDS` 默认 120 秒（1–1024），限制等待上游响应头或单次读取上游数据的时间，不是总生成时长。下游心跳不延长上游等待。管理面板显示查询时的网关并发、排队和最近的上游错误；诊断仅保存允许的错误码、参数名和符合格式的请求 ID，不保留原始错误正文。
- 普通 429 遵循 `Retry-After`，缺失时暂停一分钟。HTTP 错误和开流后的订阅错误均可改变账号状态。明确达到计划或应用上限时，暂停派发并从发现列表隐藏。请先核对官方用量，确认恢复后手动「同步模型」；成功仅恢复尝试，不证明额度已重置。临时无法核实用量时保留凭证，等待退避结束，无需重复登录。
- 凭证即将到期时自动刷新，明确拒绝凭证的 401 最多刷新并重试一次；被拒绝的令牌不会因刷新退避而恢复使用。已开始的流不重放。模型目录每 6 小时更新，失败保留上次结果。数据库故障时账号保护先在当前进程内生效，应尽快恢复存储，避免在未持久化时重启。
- 单台设备遗失：停用对应 Auth Key。账号撤销：在后台解除授权并在 ChatGPT 设置中确认撤销。解除会清空本地凭证，不删除路由或设备 Key。若更换账号，应先检查既有设备授权和模型映射。加密数据库备份可能仍含历史凭证，须妥善保管。
- 轮换加密密钥：先停止旧进程，备份数据库和原密钥，设置新密钥，并仅在首次重启时设置 `LLMIO_CREDENTIAL_ENCRYPTION_KEY_PREVIOUS` 为旧 Base64 值。验证连接后移除旧变量再重启。解密失败时集成关闭，不会覆盖旧密文。丢失密钥应先从 ChatGPT 撤销原授权，不要直接覆盖数据库。
- 停用：建议先解除授权，再设置 `LLMIO_CHATGPT_DISABLED=true` 并重启，保留管理员 `TOKEN`。关闭功能不会自动删除加密记录。若数据库已有密文但密钥缺失或不匹配，网关不会重建密钥或覆盖记录，也会拒绝删除 ChatGPT 供应商。请恢复原 `.credential.key`（Unix 下 `chmod 600`）或原自定义配置后重启。仅重新登录不能恢复丢失的密钥。
- 授权和目录同步分别记录状态。同步失败时保留上次成功的目录；首次同步失败时请检查网络后手动同步。若本地凭证已清除但远端撤销未确认，请在 ChatGPT 设置中检查并断开应用。
- 订阅请求不转发 `truncation`、`prompt_cache_retention`。不能保证执行的 `max_tool_calls`、`moderation` 和启用多代理的 `multi_agent` 会在本地被拒绝，避免静默放宽工具预算或安全策略。

| 现象 | 检查项 |
| --- | --- |
| 配对码被拒绝 | 检查是否超过 5 分钟、被新配对替换或已消费。不要重用授权回调地址。 |
| 模型不出现在 `/v1/models` | 确认设备 Key 的模型白名单、关联启用状态，以及上游名称是否仍在当前账号已同步的可见目录中。 |
| 400 | 检查 `previous_response_id`、`conversation`、`background: true` 等不支持的参数。发送完整历史，不依赖服务端保存状态。 |
| 403 | 检查是否使用有效的全模型 API Key 或已授权目标逻辑模型的受限密钥，而非管理员 `TOKEN`；若提示 `subscription_restricted`，核对账号资格和工作区策略。确认资格恢复后手动同步模型，不要循环登录。 |
| 429 | `subscription_busy`：降低设备并发或等待队列释放；`subscription_limited`：按 `Retry-After` 等待；`subscription_usage_limit_exceeded`：核对官方用量后手动同步。网关暂停时长不是官方额度重置时间。 |
| 502 | 非流式订阅请求在上游返回失败事件、响应异常或提前断开时返回。流已开始后无法改写 HTTP 状态，应检查终态事件和错误日志。 |
| 503 | `subscription_temporarily_unavailable`：稍后再试。其他情况查看授权事件，检查是否需要重新授权、目录同步失败、网络不可用或凭证保存异常。 |
| 504 | `subscription_idle_timeout`：上游长时间无数据。检查网络和模型是否需要更长的静默推理时间。已开流时检查错误事件及日志。 |

## 验收

`go test ./...` 包含模拟的签名、授权回调、令牌轮换、设备访问与网关测试。它不能证明真实账号资格。上线前还需在本人环境验证本机与远程配对、容器重启、过期刷新、多个真实 OpenCode 客户端同时进行带工具的多轮会话、取消和恢复；不要将真实凭证、授权页面或日志原文提交到仓库。
