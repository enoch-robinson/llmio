# ChatGPT OAuth：个人自托管

这是一个仅供本人使用的单账号集成。设置管理员 `TOKEN` 后即可从「供应商」发起连接。不会自动登录，也不会读取 OpenCode、Codex 的登录缓存。LLMIO 负责交换和刷新令牌，设备只持有各自的网关 Auth Key。

**启用前确认资格。** [OpenAI 的开源客户端说明](https://developers.openai.com/siwc/token-sharing-open-source)与[自托管 VM 说明](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms)描述了开源应用、同一用户及工作区和自托管凭证。它们没有明确确认独立 API 网关给多个客户端转发订阅请求的适用条件。请先确认自己的使用方式获准。不要向他人开放、转售或共享账号。仅在受控网络内使用；不需要此功能时设置 `LLMIO_CHATGPT_DISABLED=true` 并重启。

## 设置服务

1. 使用独立、随机的 `TOKEN` 保护管理员接口。保留原有 SQLite 数据卷，**同一份凭证只运行一个实例**，不要从同一备份并行运行两个刷新进程。
2. **默认无需另设密钥。** 首次带有效管理员 `TOKEN` 启动时，网关在数据库同目录生成 `.credential.key`（32 字节随机值，Base64 编码，Unix 权限 `0600`）。默认路径 `db/.credential.key`，Docker Compose 持久化 `./db:/app/db` 即可。备份时包括隐藏文件并单独保管密钥副本；Windows 需通过目录 ACL 限制访问。自动模式能保护单独泄漏的数据库，不能防御整个数据卷被复制。演示环境不自动生成。

   **自定义密钥优先。** 旧部署保留原配置。若需分离存储或文件系统不支持硬链接，可在首次启动前配置 `LLMIO_CREDENTIAL_ENCRYPTION_KEY_FILE`（如 Docker Secret `/run/secrets/llmio_key`）或 `LLMIO_CREDENTIAL_ENCRYPTION_KEY`，二选一。新部署可在私有目录执行 `umask 077; set -C; openssl rand -base64 32 > llmio.key`。勿复用管理员 `TOKEN`。已有加密记录时更改密钥必须走轮换流程。
3. 重启服务。将管理和推理端口限制在自己的设备间，远程必须用 HTTPS。反向代理须保留 `/api/chatgpt` 和 `/oauth/chatgpt/` 路径，不记录请求体、响应体或认证头，不缓存；推理路径关闭缓冲。不要将管理端 `TOKEN` 分发给设备。服务器必须能够直连 `auth.openai.com` 和 `api.openai.com`；授权、刷新与订阅推理不使用环境代理或供应商自定义代理。
4. Docker 镜像内置助手，使用原生发行包时保留服务端程序旁的 `helpers/`。自行构建服务端时可执行 `sh scripts/build-auth-helpers.sh helpers`，将产物放到服务端可执行文件同目录下的 `helpers/`，不要放入数据卷。仅需单个平台时也可在浏览器电脑上运行 `go build -o llmio-auth ./cmd/llmio-auth`。

## 授权与连接

1. 管理后台 → 供应商 → ChatGPT OAuth。浏览器与服务端在同一台电脑且共享网络时，通过 `http://127.0.0.1:7070` 直连，点击本机连接即可。出现端口映射、SSH 隧道或浏览器无法到达回调地址时请取消后改用助手。
2. **Docker 隔离网络、反向代理或 VPS**：发起配对，按浏览器电脑（不是服务器）的系统和 CPU 选择助手下载，在下载目录执行面板命令。支持 Windows、macOS、Linux 的 amd64 和 arm64。类 Unix 系统先执行 `chmod +x 文件名`。核对目标为本人管理的网关，交互式输入一次性配对码，打开助手打印的本机链接。配对有效期 5 分钟，领取后原码立即失效。助手不需要管理员 `TOKEN` 或加密密钥。

   两种方式都在 `auth.openai.com` 核对账号、工作区和权限。临时回调只监听浏览器电脑的 `127.0.0.1`，不需要开放 Docker 或 VPS 端口。网关使用 PKCE 交换并验证身份。不要转发配对码、登录链接或回调地址。重新授权须使用原注册账号；失败不会清空旧授权。

   **快速配置**：同步成功后从面板选择上游模型、逻辑模型名和设备名，一次创建仅允许该逻辑模型的设备 Key 和订阅路由。先复制设备 Key，再生成 OpenCode 配置；将设备 Key 作为 `LLMIO_API_KEY` 传给 OpenCode。添加其他设备可复用同一条已启用的专属路由，不能覆盖其他同名模型。需要自定义时也可以按下面两步手动配置。
3. 首次成功后自动创建 `ChatGPT OAuth` 供应商，读取该账号可见的模型。模型页新建专用逻辑模型（如 `personal-code`），关联这个供应商和已同步的上游模型，按实际支持情况开启工具、图片等能力。不要把付费供应商关联到同一逻辑模型。同步只更新可选目录，不自动发布新模型，也不覆盖别名。
4. 在「密钥管理」为每台设备创建不同的 Key，**关闭允许所有模型**，显式勾选 `personal-code`。使用该行的 OpenCode 配置按钮，选择 Responses、网关的 `/v1` 地址和默认模型。候选模型按当前设备权限和所选协议筛选。配置文件不是实时目录，授权、关联或上游目录变更后应重新生成。将生成的 `providers.llmio` 与 `model` 合并至 OpenCode V2 配置，不要覆盖已有的其他配置。向运行 OpenCode 服务的环境提供 `LLMIO_API_KEY`，值为这台设备的 Key。不要提交密钥。正在使用的客户端改选 `llmio/personal-code`。
5. 先检查 `GET /v1/models`，再进行一次小请求。后者使用本人 ChatGPT 计划或积分；在 [ChatGPT 用量管理](https://chatgpt.com/settings/usage) 核对。LLMIO 日志按设备 Key 记录调用，订阅用量不是 API 价格，不根据 token 数推算官方剩余额度。

## 运行与恢复

订阅与普通供应商必须使用不同的逻辑模型，停用或标记为备用的关联也计入检查。新增或移动关联时，网关会拒绝混用。已有混合模型不会出现在 `/v1/models` 或新生成的 OpenCode 配置中，也不能推理。请在管理后台把普通供应商关联移到另一个逻辑模型，确认设备 Key 的授权范围后重新生成配置。仅停用关联不能解除冲突。

可选环境变量 `LLMIO_CHATGPT_CONCURRENCY`、`LLMIO_CHATGPT_QUEUE_SIZE`、`LLMIO_CHATGPT_QUEUE_SECONDS` 分别设置总并发、等待数和等待秒数；`LLMIO_CHATGPT_DEVICE_CONCURRENCY` 限制单个设备 Key 同时在途的请求数，超出返回 429，未设置时不额外限制。显式值均为 1 到 1024 的整数。它们不是 OpenAI 提供的额度。

- 官方上游固定为 `https://api.openai.com/v1/responses`，不透传设备请求头。Responses 优先，Chat Completions 提供兼容转换。上游使用 `store:false`、`stream:true` 和完整历史，不支持依赖服务端保存会话的 `previous_response_id`。部分参数和托管工具受[官方预览限制](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)约束。模型关联的连通性检查只核对官方目录，不消耗推理额度。
- 同一账号默认 4 并发、20 等待位，排队最长 60 秒，也受模型响应头超时约束。遇到 429 遵循 `Retry-After`，缺失时暂停一分钟。没有启用付费回退。凭证即将到期时自动刷新，401 只刷新并重试一次；已开始的流不重放。模型目录每 6 小时更新，失败保留上次结果。
- 单台设备遗失：停用对应 Auth Key。账号撤销：在后台解除授权并在 ChatGPT 设置中确认撤销。解除会清空本地凭证，不删除路由或设备 Key。若更换账号，应先检查既有设备授权和模型映射。加密数据库备份可能仍含历史凭证，须妥善保管。
- 轮换加密密钥：先停止旧进程，备份数据库和原密钥，设置新密钥，并仅在首次重启时设置 `LLMIO_CREDENTIAL_ENCRYPTION_KEY_PREVIOUS` 为旧 Base64 值。验证连接后移除旧变量再重启。解密失败时集成关闭，不会覆盖旧密文。丢失密钥应先从 ChatGPT 撤销原授权，不要直接覆盖数据库。
- 停用：建议先解除授权，再设置 `LLMIO_CHATGPT_DISABLED=true` 并重启，保留管理员 `TOKEN`。关闭功能不会自动删除加密记录。若数据库已有密文但密钥缺失或不匹配，网关不会重建密钥或覆盖记录，也会拒绝删除 ChatGPT 供应商。请恢复原 `.credential.key`（Unix 下 `chmod 600`）或原自定义配置后重启。仅重新登录不能恢复丢失的密钥。
- 授权和目录同步分别记录状态。同步失败时保留上次成功的目录；首次同步失败时请检查网络后手动同步。若本地凭证已清除但远端撤销未确认，请在 ChatGPT 设置中检查并断开应用。
- 订阅请求不转发 `truncation`、`prompt_cache_retention`。不能保证执行的 `max_tool_calls`、`moderation` 和启用多代理的 `multi_agent` 会在本地被拒绝，避免静默放宽工具预算或安全策略。

| 现象 | 检查项 |
| --- | --- |
| 配对码被拒绝 | 检查是否超过 5 分钟、被新配对替换或已消费。不要重用授权回调地址。 |
| 模型不出现在 `/v1/models` | 确认设备 Key 的模型白名单、关联启用状态，以及上游名称是否仍在当前账号已同步的可见目录中。 |
| 400 | 检查 `previous_response_id`、`max_output_tokens`、`max_tokens` 等不支持的参数。发送完整历史，不要强制推理上限。 |
| 403 | 检查设备 Key 是否显式授权；若提示 `subscription_restricted`，核对账号资格和工作区策略。确认资格恢复后手动同步模型，不要循环登录。 |
| 429 | 检查设备并发、等待队列和官方使用限制。若有 `Retry-After`，按秒等待；它表示网关暂停时长，不是官方额度重置时间。 |
| 502 | 非流式订阅请求在上游返回失败事件、响应异常或提前断开时返回。流已开始后无法改写 HTTP 状态，应检查终态事件和错误日志。 |
| 503 | 查看授权事件，检查是否需要重新授权、目录同步失败、网络不可用或凭证保存异常。 |

## 验收

`go test ./...` 包含模拟的签名、授权回调、令牌轮换、设备访问与网关测试。它不能证明真实账号资格。上线前还需在本人环境验证本机与远程配对、容器重启、过期刷新、多个真实 OpenCode 客户端同时进行带工具的多轮会话、取消和恢复；不要将真实凭证、授权页面或日志原文提交到仓库。
