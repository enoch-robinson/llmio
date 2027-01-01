# LLMIO

中文 | [English](README.md)

LLMIO 是用 Go 编写的自托管网关，统一接入 OpenAI、Anthropic 和 Gemini。你可以按权重将请求分配给多个提供商，在控制台查看用量、延迟和费用。

[首次调用](#首次调用) · [部署](#部署) · [API 端点](#api-端点) · [开发](#开发) · [Wiki](wiki/Home.md)

**升级前请停服并备份。** 新版不再执行实时隐私策略。即使有生效策略，启动迁移也会删除全部策略和审计数据。依赖旧保护的实例请先暂停流量，阅读[升级与恢复步骤](wiki/Deployment.md#升级前确认隐私保护已移除)。

## 快速开始

### Docker

确认 Docker 运行时和镜像代理支持 OCI Zstd。在终端将 `TOKEN` 设为足够长的随机管理令牌。留空会关闭管理和推理鉴权。只在本机开放 `7070`，远程访问使用 [TLS 反向代理](wiki/Deployment.md#反向代理)。

```bash
docker run -d --name llmio \
  -p 127.0.0.1:7070:7070 -v "$PWD/db:/app/db" \
  -e GIN_MODE=release -e TZ=Asia/Shanghai \
  -e TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" \
  ghcr.io/enoch-robinson/llmio:latest
```

### 首次调用

1. 用 `TOKEN` 登录 <http://127.0.0.1:7070/>。在「提供商管理」添加 `openai` 提供商，填写上游 API 根地址（如 `https://api.openai.com/v1`）和上游 API Key。
2. 在「模型管理」创建请求名 `gpt-4o-mini`。添加并启用关联，选择该提供商，填写账号实际可用的 Chat Completions 模型 ID，权重填 `1`。
3. 在「密钥管理」新建并启用仅允许 `gpt-4o-mini` 的 AuthKey。把它设为 `LLMIO_API_KEY`，不要使用管理令牌或上游密钥。本次调用会消耗上游额度。

```bash
curl http://127.0.0.1:7070/openai/v1/chat/completions \
  -H "Authorization: Bearer ${LLMIO_API_KEY:?请先设置客户端密钥}" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}'
```

检查返回内容和「请求日志」。详见[图文步骤与排错](wiki/Getting-Started.md)和[各协议调用示例](wiki/API-Access.md)。

**个人自托管实验功能**：[ChatGPT OAuth 授权与客户端接入](docs/chatgpt-oauth.md)。请先确认适用条件，设置管理员 `TOKEN` 后可在「提供商管理」连接，默认自动管理加密密钥。**已有全模型 API Key 也能访问已发布的 ChatGPT 模型**，升级前请核对授权范围。订阅推理须用 AuthKey，不能用 `TOKEN`。不需要时可设置 `LLMIO_CHATGPT_DISABLED=true`。

**QQ 群：1083599685**

## 在线 Demo

[Vercel 演示站](https://llmio-rust.vercel.app/) 的控制台口令为 `demo`，可体验三个提供商、两个带权重路由的模型和一天的请求日志。**不要输入真实凭据。** `sk-demo-*` 是占位符，连通性测试会失败。实例回收后临时库重置，不运行日志保留、压缩和空间回收调度。详见[演示部署与限制](docs/vercel-demo.md)。

## 架构图

![LLMIO 架构图](./docs/llmio.svg)

## 功能特性

支持 OpenClaw、Claude Code、Codex、Gemini CLI、Cherry Studio 和 Open WebUI 等客户端。

- **REST API**：OpenAI Chat Completions、Responses、Anthropic Messages 和 Gemini Native 支持流式与非流式透传。[OpenAI Decisions](docs/openai-decisions.md) 用于判断、分类和评分，保留逐题答案与概率。
- **路由**：`balancers/` 支持按权重随机或优先调度，按工具调用、结构化输出和多模态能力筛选。支持限流兜底、按模型启用熔断及提供商连通性测试。见[协议互转](#协议互转)、[自定义请求头与会话键](#自定义请求头与会话键)。
- **控制台**：React、TypeScript、Tailwind、Vite。提供总览、快速开发、提供商、模型路由、密钥、系统配置、[配额与余量](#配额与余量)、[峰谷计费](#峰谷计费)和支持多选筛选的[用量分析](#用量分析)。
- **密钥**：按客户端独立启停，设置有效期、模型权限和 IO 记录。可查使用次数及最近使用时间，日志与分析均可按密钥筛选。
- **日志**：支持多选筛选，可查 TraceID、提供商、模型、代理/首包/完成耗时、TPS、输入/缓存/输出 Token 和费用（按每百万 Token 配置人民币或美元单价）。可查看已记录的完整请求与响应，按缓存前缀构造顺序对比最多 6 条日志。
- **会话**：请求体传 `session_id`（OpenAI SDK 用 `extra_body`），在控制台或通过 `GET /api/logs?session_id=` 查询。
- **存储**：纯 Go SQLite 保存配置和日志。「系统配置」可设保留天数、启停定时清理（每小时检查）；日志页可手动清理、查看历史。见[数据库压缩与空间回收](#数据库压缩与空间回收)。

## 部署

**数据库要求**：空库自动初始化，支持的旧库按 [SQLite 启动迁移](docs/db-schema.md) 升级；未知结构或未来版本会被拒绝。

[Docker](#docker)、Compose、二进制任选其一。升级前检查镜像兼容性并[备份 `./db`](wiki/Deployment.md#数据备份与恢复)（含凭据和日志）。镜像不含 ChatGPT 授权助手，点击下载时网关获取固定版本并校验 SHA256。离线时[只读挂载可信助手](docs/chatgpt-oauth.md#设置服务)到 `/app/helpers:ro`，设置 `LLMIO_AUTH_HELPER_DOWNLOAD=0`。

### Docker Compose (推荐)

在终端导出 `TOKEN`，创建 `docker-compose.yml`：

```yaml
services:
  llmio:
    image: ghcr.io/enoch-robinson/llmio:latest
    ports:
      - "127.0.0.1:7070:7070"
    volumes:
      - ./db:/app/db
    environment:
      - GIN_MODE=release
      - TOKEN=${TOKEN:?请先设置管理密钥 TOKEN}
      - TZ=Asia/Shanghai
```
```bash
docker compose up -d
```

启动后继续[首次调用](#首次调用)。

### 本地运行

解压[本 Fork 的 Releases](https://github.com/enoch-robinson/llmio/releases) 中对应平台的应用包（[Linux amd64 示例](wiki/Deployment.md#发布包)），保留可执行文件旁的 `helpers/`。无对应版本可用 GHCR 镜像或 `make build`。正式二进制默认监听所有网络接口，启动前先限制访问。
```bash
GIN_MODE=release TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" ./llmio
```

服务会在当前目录创建 `./db/llmio.db`，运行用户须有 `./db` 的读写权限。写入调度、队列指标与锁竞争排查见 [SQLite 并发与监控](docs/sqlite-concurrency.md)。

> 自 `v0.10.4-enoch.3` 起，镜像从 Alpine 改用 `distroless/static-debian12`，仅含静态二进制，没有 shell。为兼容已有挂载仍以 root 运行。请用 `docker logs`、`/api/metrics/*` 或从宿主机检查数据卷；核对 WAL 所在文件系统时在宿主机运行 `findmnt -T <挂载目录>`，见 [WAL 评估](docs/db-wal-evaluation.md)。

## 环境变量

| 变量 | 说明 | 默认值 | 备注 |
|------|------|--------|------|
| `TOKEN` | 管理令牌。留空会关闭管理和推理鉴权 | 无 | 公网访问必填 |
| `LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE` | 先将客户端迁移至独立 AuthKey，再设为 `false` 禁止管理令牌推理（同值 AuthKey 也会拒绝） | `true` | 显式空值或非法值按 `false` 处理 |
| `LLMIO_TRUSTED_PROXIES` | 可信反代 IP 或 CIDR，逗号分隔；直连可设 `none` | `127.0.0.1/32,::1/128` | 非法列表或全地址网段回退到回环地址 |
| `LLMIO_ADMIN_AUTH_FAIL_LIMIT` | 每个客户端在滑动窗口内允许的管理鉴权失败次数 | `10` | `0` 关闭，最大 `1000` |
| `LLMIO_ADMIN_AUTH_FAIL_WINDOW` | 管理鉴权失败统计窗口 | `1m` | `1s` 到 `24h` |
| `GIN_MODE` | 控制 Gin 运行模式 | `debug` | 线上请设置为 `release` 获得最佳性能 |
| `LLMIO_SERVER_PORT` | 服务监听端口 | `7070` | 服务监听端口 |
| `LLMIO_DISCOVERY_AUTO` | 自动补充公开模型能力 | `true` | 遵守模型自动填写策略。设为 `false` 停止模型发现的后台目录下载和自动补充，不影响关联表单或手工覆盖 |
| `TZ` | 时区设置，用于日志与任务调度 | 宿主机默认值 | 建议在容器环境中显式指定，如 `Asia/Shanghai` |
| `LOG_LEVEL` | 应用日志最低级别（`debug`、`info`、`warn`、`error`） | `info` | 排查路由与提供商选择时临时切到 `debug` |
| `DB_WAL` | 使用 SQLite WAL 和 `synchronous=NORMAL` | 关闭 | 仅限本地文件系统，不能用于 NFS/SMB。见[评估、切换与回滚](docs/db-wal-evaluation.md) |
| `DB_COMPRESS` | 新写入的请求正文是否以压缩形态存储 | `true` | 设为 `false` 只影响新写入的行，历史压缩行仍可正常读取 |
| `DB_VACUUM` | 启动时执行一次 SQLite VACUUM | 不执行 | 设置为 `true` 启用。VACUUM 独占写入，需要约 2 倍库大小的空闲磁盘 |
| `DB_AUTO_VACUUM_REBUILD` | 既有库是否在启动时重建以启用增量回收空间 | `auto` | `auto` 只对空库设置 `auto_vacuum`；`on` 对既有库执行一次 VACUUM 完成转换（分钟级、独占写入、需 2 倍磁盘）；`off` 一概不修改。其他取值按 `auto` 处理 |
| `LLMIO_QUOTA_CONFIG` | 配额配置文件路径 | `./db/quota.config.json` | 只改文件位置；文件内容（含凭据）由控制台读写，不落数据库 |
| `LLMIO_QUOTA_ALLOW_WRITE` | 配额的写操作是否可用 | 允许写入 | 仅当取值恰为 `false`（区分大小写）时进入只读模式：`/api/quota` 下的写端点一律返回 403；试跑不改变任何状态，不受影响 |

> 关于压缩与回收的完整说明、控制台入口与管理接口，见[数据库压缩与空间回收](#数据库压缩与空间回收)。

### 管理鉴权与反向代理

管理接口优先读取 `X-LLMIO-Admin-Token: <TOKEN>`，仅当该头不存在时接受旧的 `Authorization: Bearer <TOKEN>`。专用头为空、重复或错误时不会回退。反代应保留该头、`If-Match` 和响应的 `Retry-After`，不要记录凭据。`/api/v1/models` 和 `/api/v1/model/*` 是推理发现接口，不接受管理专用头。

仅信任直接受控的反代，确保入口覆盖外部传入的 `X-Forwarded-For` 与 `X-Real-IP`。容器反代不在回环地址时，需配置实际代理地址，否则客户端会共用限流额度。管理接口按 IPv4 地址或 IPv6 `/64` 在单进程内计数；非空凭据验证失败达到上限后，后续携带凭据的请求返回 `429`，请按 `Retry-After` 秒数等待。配置变更后重启生效。

## 日志隐私分析

启动事务会删除 `privacy_revisions` 和 `privacy_events` 两表及全部数据，包括生效策略、历史版本、审计原文和反馈。普通业务数据、请求日志和已有 IO 保留；磁盘密钥和备份不会自动删除。仅换回旧程序无法恢复数据。先停服备份完整数据目录和外置密钥，用副本验证升级和重启；恢复时停服，使用升级前的备份、匹配的密钥和原版本。

网关不再按隐私策略限制主备线路、遮盖请求、还原回复、执行 OCR 或记录审计。原文可能发往上游，也可能按 AuthKey 的「记录 IO」设置保存。恢复流量前请核对上游、IO 设置和替代防护。

旧隐私管理接口（含状态查询）已移除，仅保留 `POST /api/privacy/analyze/:id`。设置管理员 `TOKEN` 后，在[日志 IO 详情](wiki/Logs-and-Compare.md#按需隐私分析)手动检查已保存的输入中的明确凭据和邮箱，标记确认、误报或漏报并复制给 Agent。反馈仅在当前页面会话有效。分析不影响转发，未命中不代表安全。

## 协议互转

Chat Completions 和 Messages 都可使用 `openai`、`anthropic` 上游。网关逐次判断，仅在协议不同时转换。模型默认开启「优先匹配相同协议」：有同协议上游就只选同协议，否则才互转；关闭后两种协议一起按权重调度。

Responses 与 Chat 共享目录，但 Responses 和 Gemini 不参与互转。独立的 ChatGPT 适配器支持 Chat 和 Responses。

- **转换范围**：请求体、非流式响应、工具调用、结束原因、Token 用量，以及 OpenAI chunk 与 Anthropic `message_start` / `content_block_*` / `message_delta` / `message_stop` 的双向映射。
- **转到 Anthropic**：`json_object` 和 `json_schema` 映射到 `output_config.format`。必填的 `max_tokens` 缺失时补 8192，记录 `defaulted_max_tokens`。
- **转换限制**：`n>1`、未知 `response_format.type`、非零 penalty 或请求 logprobs 时跳过该候选，改试下一家。丢弃 `top_k`、`thinking`、`reasoning_content` 等字段时逐项记录短码。
- **排查**：日志详情显示「上游协议」，在「协议转换」中解释短码；后端记录 `protocol bridged` 告警。

[字段映射、默认值取舍与流式状态机](docs/protocol-bridge.md) · 端到端验收：`e2e/run_matrix.py`。

## 自定义请求头与会话键

- **按关联配置**：请求头中的 `{{session}}`、`{{session_id}}`、`{{model}}`、`{{provider_model}}`、`{{trace_id}}`、`{{auth_key_id}}`、`{{uuid}}` 逐次请求求值。不含 `{{` 的值与未知占位符原样保留；结果为空时改用随机串。
- **会话键**：`{{session}}` 依次取请求体 `session_id` → 入站头 `x-opencode-session` / `x-session-id` / `session_id` → 密钥 ID、模型和首条用户消息的哈希 → 随机串。哈希跨轮稳定，但相同开场可能共用会话键。`{{session_id}}` 只取请求体字段。
- **用途**：OpenCode 等上游缺少会话头或值为空时会返回 400。写死会话头会让所有客户端和对话共用同一会话，造成上下文串扰和缓存覆盖。
- **优先级**：提供商配置 > 自定义头 > 客户端透传头（可关闭）。客户端鉴权头不透传；自定义头也不能重新引入 `X-LLMIO-Admin-Token` 和 `Accept-Encoding`。后者须由 Go 自行协商，才能透明解压。

## 数据库压缩与空间回收

日志空间主要由 `chat_ios` 的 `input`、`of_string`、`of_string_array` 占用。编程客户端反复发送对话历史，同一段内容可能跨行重复数百次。逐行压缩无法复用这些前缀，完全相同的整行又不到 1%，因此采用按内容分块、全局去重。

### 迁移：把历史正文改写成压缩形态

- **分块与去重**：正文按内容定义的边界切成平均 4 KiB 的块（FastCDC 滚动哈希），内容相同的块
  全局只存一份，每行只保留自己那串块编号。块按 256 KiB 组成组，每组一个压缩帧；读取时按组解压，
  并在内存中保留 32 MiB 的组缓存。
- **逐行帧**：`of_string` 与 `of_string_array` 两列不进块表，直接使用逐行压缩帧。
- **无损**：块内容与每行的块编号序列可以逐字节重建原文。帧为 16 字节自描述头（魔数、版本、
  编码器、原长），明文与帧可以混装在同一列；读取只认帧头，判断不确定时一律按明文处理——
  合法的 JSON 正文首字节不可能是 `0x00`，即帧魔数的首字节。
- **迁移方式**：在**原位置**改写历史行，按批提交（默认每批 64 行 / 32 MiB，每批一个事务）。
  运行期间服务不中断：读取不受影响，写入请求最多等待一批的时间。可随时暂停；中断（关闭进程、
  断电）后重新启动会从水位继续，已迁移的部分不会重复处理。新写入的行自 `DB_COMPRESS` 启用起
  即以压缩形态落库，无需等待历史迁移结束。
- **冷静期**：默认不处理最近 60 秒内被写入过的行（`quiesce_sec`），避免读到尚未写入完成的数据。
- **回滚**：可将全部已压缩正文还原为明文。该操作会重置迁移进度，且数据库文件会明显增大，
  之后需要重新完整迁移一次才能回到压缩形态。

### 空间回收：把已释放的页归还给文件系统

SQLite 删除行后把页放回空闲列表。`auto_vacuum=0` 时文件不会缩小，增量回收无效，控制台会禁用入口并显示原因。写请求等锁超过 5 秒会失败。

- **日常小空洞用增量回收**：在线执行，不需额外磁盘，不改数据，不影响读取，可在批间停止并重复执行。单轮最长 90 秒，剩余页留待下轮，期间**写入可能超时**。持续模式在批间暂停 0.1 秒，让排队的写请求执行。
- **迁移、回滚或批量删除后的大空洞用整库重整（VACUUM）**：不限制 `auto_vacuum` 模式，一次重写整库，比增量回收快。须安排离线窗口，**全程阻塞读写，开始后无法中止**。预检要求空闲磁盘至少为库大小的 2 倍加 64 MiB。耗时取决于活数据量：同一份 7 GiB 库几乎全空时实测 895 毫秒，全是活页时 56 秒。

**启用增量回收**：新库建表前自动设为 `auto_vacuum=INCREMENTAL`（值为 2），无需重建。既有库默认不变；设 `DB_AUTO_VACUUM_REBUILD=on` 后，服务在监听前独占执行一次 VACUUM（本机 7 GiB 库约 1 分钟）。磁盘不足时跳过转换并记录原因，不影响启动。

**批量调整**：驱动忽略 pragma 参数，每条语句只回收一页。每批一个事务，从 64 条起，按耗时在 16–512 条间调整，目标约 2.5 秒。相同的 512 条在两份库上分别耗时 1.1 秒和 8.9 秒。

### 控制台

「系统配置 → 数据库压缩」显示迁移进度、压缩比、库文件大小和可回收空间。可选「开始迁移」「暂停」「回滚为明文」；「回收空间」和「立即重整」在确认前分别提示写入阻塞和停机风险。

- 「调整策略」：后台自动迁移、每批行数和字节数、批间暂停、冷静期。
- 「回收策略」：后台自动回收、可回收空间门槛、检查周期。
- 悬停或用键盘聚焦「?」查看取值范围与越界处理。

### 管理接口

| 路径 | 方法 | 功能 |
|---|---|---|
| `/api/logs/compression` | GET | 迁移状态与进度、迁移策略、回收策略、数据库现状、上次回收结果、此刻在跑的是哪一个维护任务 |
| `/api/logs/compression/policy` | PUT | 设置迁移策略（批大小、批间暂停、冷静期、是否后台自动推进） |
| `/api/logs/compression/run` | POST | 开始迁移 |
| `/api/logs/compression/pause` | POST | 暂停迁移（在当前批次执行完成后生效） |
| `/api/logs/compression/decompress` | GET | 查询回滚进度 |
| `/api/logs/compression/decompress` | POST | 回滚为明文 |
| `/api/logs/compression/reclaim` | POST | 回收空间。请求体 `{"continuous": true}` 为持续回收直到完成；空请求体为单轮（最长 90 秒） |
| `/api/logs/compression/reclaim/stop` | POST | 停止回收（在当前批次执行完成后生效） |
| `/api/logs/compression/reclaim/policy` | PUT | 设置回收策略（可回收空间门槛、检查周期） |
| `/api/logs/compression/vacuum` | POST | 后台整库重整（VACUUM）。空闲磁盘不足 2 倍库大小、或已有维护任务在跑时，动手之前就被拒 |

以上接口均需控制台鉴权（`Authorization: Bearer <TOKEN>`）。参数越界会被收敛到允许区间而不是报错：

| 参数 | 允许范围 | 越界处理 |
|---|---|---|
| 每批行数 `batch_rows` | 1–4096 | 小于 1 时恢复为默认值 64，大于 4096 时取 4096 |
| 每批字节数 `batch_bytes` | 不超过 1 GiB | 小于 1 时恢复为默认值 32 MiB，超过时取 1 GiB |
| 批间暂停 `batch_interval_ms` | 0–5000 毫秒 | 负值取 0 |
| 冷静期 `quiesce_sec` | 0–86400 秒 | 负值取 0 |
| 可回收空间门槛 `min_bytes` | 0–1 TiB | 负值取 0 |
| 检查周期 `check_interval_sec` | 60–86400 秒 | 小于 60 时取 60 |

### 注意事项

- **正文列不可用于 SQL 文本比较**。压缩后的行存的是二进制帧，针对正文的 `LIKE`、`json_extract`
  等查询会失效。读取单条会话 IO 请使用 `GET /api/logs/:id/chat-io`，该接口会透明地还原正文。
- **迁移与回收共用同一把维护锁**，两者不会同时进行；日志定时清理在迁移或回收进行期间会跳过本轮。
- **迁移前请确认存在可用备份**：`db/llmio.db.bak` 会被自动检测，若不存在或小于当前数据库，
  控制台会要求确认后才执行，并在记录中标注「无备份」。
- `DB_COMPRESS=false` 只停止**新写入行**的压缩，历史压缩行仍可正常读取。

压缩比与耗时取决于语料。以一份 12,483 行（正文合计 5.64 GiB）的生产库副本为例，本机实测：迁移
36 秒，配合 VACUUM 后数据库文件 7.06 GiB → 1.47 GiB；增量回收平均约 1,500 页/秒。

实测与取舍：[读路径基准](docs/db-compression-phase0.md)、[块表与去重](docs/db-compression-phase3.md)、[迁移调度](docs/db-compression-phase4.md)、[存储与增量回收](docs/db-compression-phase5.md)、[响应体两列原地回填](docs/db-compression-phase6.md)、[自适应批量与重整对写入的影响](docs/db-compression-phase7.md)、[帧格式与安全边界](docs/db-compression-safety.md)、[逐行 gzip 因体积过大未采用](docs/db-compression-replacement-evaluation.md)。

## 配额与余量

配置文件用 `sources` 列出数据源，未知字段会导致读取失败。脚本用 `output({used: 1, total: 2})` 提交结果；`console.log` 只记调试日志。启用的 `fetch` 同步返回，JSON 结果在 `res.json` 属性中。

把各家上游形态各异的「用量 / 余额」接口归一成同一种结构：已用、总量、剩余三者给出任意两个即可推算出第三个，
状态由已用百分比与剩余值推导，最紧张的一条上浮为整页摘要。展示文本由服务端渲染后下发。

数据源分三类：

- **内置适配器**：`deepseek`（余额）、`moonshot`（余额）、`scnet`（国家超算 TokenPlan，登录型）、
  `opencode`（套餐，登录型）、`commandcode`（Command Code 套餐额度与订阅周期，Bearer API Key）与
  `custom`（通用端点，需自填路径，再用 `itemsPath` 与映射表取数）。
  登录型适配器需要在数据源自己的 `env` 中给出凭据（键名分别为 `SCNET_USER` / `SCNET_PASS`
  与 `OPENCODE_COOKIE` / `OPENCODE_ORG_ID`），这类上游的登录与会话机制不是脚本能复现的，因此写在 Go 侧。
  `commandcode` 的 API Key 填在该数据源的 `apiKey`，一次刷新会同时请求两个端点：`/alpha/billing/credits`
  给出 5 小时、每周与每月三档额度，`/alpha/billing/subscriptions` 给出套餐 id、状态与周期结束时间
  （月度总额度由套餐 id 推出）。只能发一次请求的用量脚本必须在两者之间二选一，而这个适配器能把三档
  已用量与套餐周期放在同一张卡片上。订阅请求是尽力而为的：失败时月度条目退化为只报剩余额度。
- **HTTP**：纯配置、不写代码，自填地址、方法、查询、请求头、请求体与鉴权方式
  （`bearer` / `header` / `basic` / `none`），支持 `{{apiKey}}`、`{{baseUrl}}`、`{{id}}`、`{{name}}` 占位符。
- **脚本**：一段 JavaScript（goja，以 ES5.1 为基准），在独立子进程中执行，超时默认 30 秒。
  脚本可用的全局只有 `console`、`output()`、该数据源自己的 `env` 白名单，以及显式开启后的 `fetch`；
  没有 `require`、文件系统与子进程。`fetch` 默认关闭，开启后仅允许 http/https，
  并拒绝 loopback 与内网地址、逐跳重定向最多 5 次。脚本引擎没有堆上限，
  隔离依靠进程边界——脚本失控只影响子进程，超时后被杀，网关不受影响。

凭据存放在 `./db/quota.config.json`（可用 `LLMIO_QUOTA_CONFIG` 改路径；文件权限 0600、原子写入），
不落数据库；接口返回的配置一律脱敏，保存时再按掩码还原为已存的真值。

余量结果在服务端按数据源缓存，TTL 取全局刷新周期（下限 10 秒），**只缓存成功的结果**，失败不写缓存。
服务端没有后台定时线程，取数只发生在收到请求时；页面上的自动刷新是另一层（档位 0–600 秒、默认关闭），
页面不可见时不打上游，回到前台立即补一轮。

管理接口（`Authorization: Bearer <TOKEN>`）：

| 路径 | 方法 | 功能 | 写权限 |
|---|---|---|---|
| `/api/quota/config` | GET | 读取配置（凭据脱敏）、内置适配器清单、配置文件路径、是否只读、默认刷新周期与告警阈值 | 不需要 |
| `/api/quota/config` | PUT | 修改全局的刷新周期与告警阈值 | 需要 |
| `/api/quota/sources` | POST | 新增一个数据源 | 需要 |
| `/api/quota/sources` | PUT | 按 id 更新数据源；找不到不会静默变成新增 | 需要 |
| `/api/quota/sources/:id` | DELETE | 删除数据源 | 需要 |
| `/api/quota/run` | POST | 拉取全部启用的数据源；`force=true` 忽略缓存，`ids=a,b` 只跑指定的源 | 不需要 |
| `/api/quota/sources/:id/refresh` | POST | 强制刷新单个数据源 | 不需要 |
| `/api/quota/test` | POST | 试跑一个尚未保存的数据源，不落盘、不写缓存 | 不需要（只读模式下仍开放） |

默认刷新周期 120 秒、告警阈值 80%。控制台「配额」页提供余量面板（数据源卡片、状态徽标、延迟、可折叠的隐藏项）
与数据源编辑器，卡片样式可选进度条 / 用量环 / 条形对比 / 纯文字；显示名与图表样式等展示设置按数据源与条目
分别保存在浏览器本地，不写服务端。

## 峰谷计费

- **条款挂在「模型 × 上游」关联上**：同一时刻 A 家打折、B 家按峰时计价，是上游各自的商务条款，
  因此乘数与其所乘的那套基础单价同行保存；全局只保留一份工作日日历。
- **条款内容**：按时段给出乘数（1 表示不变），可限定星期与工作日 / 休息日；匹配按顺序进行，
  首个命中的时段生效，全不命中按 1 计。
- **费用计算**：请求发起时把乘数同时乘到输入 / 缓存读 / 输出三档单价上，乘过之后的三档**实际价格**
  与命中的时段名随日志落库，因此之后修改条款不会改写历史成本。
- **工作日日历**：在控制台「系统配置」页的卡片中维护，默认 `Asia/Shanghai`、周一至周五；
  可按年份从上游同步节假日与调休（外网取数，取不到时回退到内置数据，两者都不可用时返回 502
  并保持日历原样）。同一年份重复同步是整体替换，幂等。
- 管理接口：`GET|PUT /api/peak-calendar`、`POST /api/peak-calendar/preview`（把请求体给的条款回放到未来若干天，
  默认 7 天，范围 1–31）、`POST /api/peak-calendar/holidays/sync`（同步指定年份，默认当年）。

## 用量分析

- **单端点**：`GET /api/metrics/stats` 一次返回整份切片，避免多张图各自请求造成时间窗漂移；
  `GET /api/metrics/granularities` 给出可用的粒度档位。
- **时间**：粒度 `5m / 15m / 30m / 1h / 2h / 6h / 12h / 1d / 7d`，`auto` 按跨度自动选择（目标约 60 个分桶）；
  范围支持预设（今天 / 昨天 / 最近 24 小时 / 最近 7 天 / 最近 30 天）与自定义，未指定时默认回看 7 天。
- **五个视图**：趋势（请求与 Token）、下钻（模型 / 提供商 / 模型 × 提供商 / 密钥 / 请求名 / User-Agent）、
  延迟（首包分布与分位读数、TPS 与代理耗时、TPS 榜与最慢榜）、错误（按类别归类，含受影响的上游、模型与样本）、
  模型性能（九列可排序，可在模型 / 提供商 / 模型 × 提供商三种维度间切换）。
- **筛选**：提供商、上游模型、密钥 ID、请求名、User-Agent、状态均精确匹配。可选项来自未筛选的时间窗。
- **交给 Agent**：在分析页复制当前结果的 Markdown 摘要，或预览后复制 JSON。摘要仅在浏览器中生成，
  不会自动发送给模型。它包含聚合数值、时间和匿名分组，不包含原始请求、错误原文或筛选值。
  业务量和成本本身也可能敏感，分享前请检查预览。
- **对比上一周期**：按需查询相同筛选条件下紧邻本期的等长时间段。例如本期为今天 00:00–10:00，
  对照为昨天 14:00–今天 00:00，而非昨天全天。截断时不能把两个窗口的总量当成完整周期比较。
- **定位变化**：对照加载后，在快照详情中查看失败次数、Token 与同币种成本的增减。两期分别只列前 5 家，
  未匹配项和缺少供应商的记录归入其他，不把排名跌出前五当成流量归零。失败变化按上期失败率分出流量影响，再以本期完成量估算失败率变化的影响。
  如果筛选排除了成功或失败记录，就只看次数差，不拆分影响。拆分结果不能直接说明根因。
- **历史快照**：在详情中选择「下载安全 JSON」，以后可在同一位置从本地加载文件与当前数据比较。
  文件只保留本期聚合和筛选计数，不还原筛选值。它和「复制 JSON」的 Agent 报告不是同一格式。
  管理台不上传或自动保存文件；移除对照不会删除磁盘上的副本。
- **从异常下钻**：首页「查看全部错误」进入分析页，再点「查看对应日志」。时间窗口和筛选通过浏览器导航状态传递，
  不包含在页面链接中；错误视图只查看失败行。返回分析可继续原筛选，退出范围后恢复普通日志查询。
- **计费**：`kpi.mixedCurrency` 为 `true` 时，当前切片不能以一种币种合计。API 使用方应忽略所有
  `cost` 字段。为兼容旧客户端，原数值仍会返回，但没有经过汇率换算。请缩小筛选范围，分别查看同币种数据。
- **明细上限**：单次最多加载 20 万条日志，命中上限时页面顶部给出截断提示。
- **请求诊断**：在日志详情中复制脱敏诊断。失败记录仅在本页寻找请求名和上游模型相同的成功样本，
  不能据此认定两个请求的负载相同。请求对比页可复制缓存结构摘要，至少需要两条有内容的独立记录才能判断分叉。
- **会话洞察**：只分析当前页，按密钥 ID 与请求体中明确记录的 `session_id` 分组；缺少标识的记录不参与。
  同一 Trace 的多次尝试算一次请求，重试取该 Trace 的最大序号；缺少 Trace 时逐行计数。
  用量与成本仅统计成功行，首末输入 Token 的变化是排查线索，不代表完整会话或任务完成情况。

## 开发

[makefile](makefile) · [本地提交检查](docs/commit-check.md) · [开发与测试](wiki/Development.md) · [分支、同步与发布流程](docs/fork-maintenance.md)

使用 [go.mod](go.mod) 指定的 Go和 [webui/package.json](webui/package.json) 指定的 Bun。从 `origin/main` 创建工作分支，通过 PR 合入本 Fork 的集成与发布主线 `main`。`master` 只镜像上游。

```bash
git clone https://github.com/enoch-robinson/llmio.git
cd llmio
make doctor
make setup
make dev
```

- **本地**：<http://127.0.0.1:5173/>，API 默认 `127.0.0.1:17070`，开发库 `.artifacts/dev.db`。`make preview` 改用一次性演示库（口令 `preview`，退出即删）。均无需 `webui/dist`。
- **正式运行**：`make build` 内嵌管理台。`make run`（`go run .`）须先用 `make webui` 构建前端，默认打开**实际库**、监听所有网络接口。先设置 `TOKEN` 并限制访问。
- **前端**：按 `webui/bun.lock` 冻结安装，禁用安装脚本。保留 Radix 弹层与滚动锁的单版本覆盖，避免关闭菜单后无法点击或滚动。在 `webui/` 用 `bun run test`（Vitest，非 Bun 内置测试器）或 `bun run test:coverage`（[覆盖率门禁](webui/vitest.config.ts)）。
- **测试**：`make check`（lint、类型检查、vet）、`make test-tools`（Bun、Python 3）、`make test`（工具和前后端单测）。无 `dist` 只测 Go：`go test -tags=devui ./...`。
- **检查**：`make check-plan` 只读预览，不代替检查。核对暂存差异后执行 `make commit-check`。发布前重跑全量 `make ci`（`.artifacts/checks.jsonl`）。提交、推送、发布分别授权。
- **验收**：[协议矩阵](wiki/Development.md#协议互转端到端测试)默认用本地桩，无需凭据；`--upstream opencode` 消耗真实额度。[存储脚本](wiki/Development.md#其他验收脚本)核对压缩与 `auto_vacuum` 落盘，测重整期间写入失败与等待时间。只用隔离副本，`--leave` 保留未重整实例供手测。
- **[Push 与 PR](.github/workflows/test.yml)**：并行检查前端 lint、覆盖率、构建和 Go 格式（`gofmt`）、`go vet`、全仓单测及覆盖率（≥70%）、单二进制构建。

## API 端点

[客户端示例](wiki/API-Access.md) · [管理接口](wiki/Management-API.md) · [提供商与模型配置](wiki/Providers-and-Models.md)

| 供应商 | 端点路径 | 方法 | 功能 | 认证方式 |
|--------|----------|------|------|----------|
| OpenAI / OpenRouter | `/openai/v1/models`、`/openai/v1/models/{id}` | GET | 模型列表、详情及 OpenRouter 能力字段 | Bearer Token |
| OpenRouter | `/api/v1/models`、`/api/v1/model/{id}` | GET | 模型列表、单模型（`data` 包装） | Bearer Token |
| LiteLLM | `/v1/model/info`、`/openai/v1/model/info` | GET | 模型能力与公开报价，支持 `?model={id}` | Bearer Token |
| OpenAI | `/openai/v1/chat/completions` | POST | 创建聊天完成 | Bearer Token |
| OpenAI | `/openai/v1/responses` | POST | 创建响应 | Bearer Token |
| OpenAI | `/openai/v1/decisions`、`/v1/decisions` | POST | 判断、分类与评分（非流式） | Bearer Token |
| Anthropic | `/anthropic/v1/models`、`/anthropic/v1/models/{id}` | GET | 模型列表与详情 | x-api-key 或 Bearer Token |
| Anthropic | `/anthropic/v1/messages` | POST | 创建消息 | x-api-key 或 Bearer Token |
| Anthropic | `/anthropic/v1/messages/count_tokens` | POST | 计算Token数量 | x-api-key 或 Bearer Token |
| Anthropic | `/anthropic/api/event_logging/batch` | POST | 接收 Claude Code 的批量事件上报并确认（不保存内容） | 无鉴权 |
| Gemini | `/gemini/v1beta/models`、`/gemini/v1beta/models/{id}` | GET | 模型列表与详情 | x-goog-api-key |
| Gemini | `/gemini/v1beta/models/{model}:generateContent` | POST | 生成内容 | x-goog-api-key |
| Gemini | `/gemini/v1beta/models/{model}:streamGenerateContent` | POST | 流式生成内容 | x-goog-api-key |
| 通用 | `/v1/models`、`/v1/models/{id}` | GET | 同 `/openai/v1/models` 列表与详情 | Bearer Token |
| 通用 | `/v1/chat/completions` | POST | 创建聊天完成（兼容） | Bearer Token |
| 通用 | `/v1/responses` | POST | 创建响应（兼容） | Bearer Token |
| 通用 | `/v1/messages` | POST | 创建消息（兼容） | x-api-key 或 Bearer Token |
| 通用 | `/v1/messages/count_tokens` | POST | 计算Token数量（兼容） | x-api-key 或 Bearer Token |

### 模型发现

OpenAI 兼容客户端的 Base URL 使用 `http://localhost:7070/v1` 或 `/openai/v1`。同一个 `/models` 响应保留 OpenAI 字段，并提供 OpenRouter 的 `architecture`、`supported_parameters`、`endpoints` 和可选的 `context_length`、`top_provider`、`pricing`。支持选择发现格式的客户端可选 `openrouter` 读取这些字段，或选 `litellm` 读取 `/model/info`。`/api/v1` 只提供 OpenRouter 发现别名，不是推理入口。`org/model` 这类 ID 也可通过 `/v1/model/org/model` 或 `/openai/v1/model/org/model` 查询。Claude Code 使用 `ANTHROPIC_BASE_URL=http://localhost:7070/anthropic` 并开启 `CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1`；客户端还会自行过滤 ID。

发现请求只读本地配置和内存目录，按管理台展示顺序返回当前密钥有权使用、且存在已启用兼容关联的逻辑模型（含协议转换）。未授权和不存在的详情均返回 404。Chat 和 Responses 同时存在时默认描述 Chat；可用 `?endpoints=/v1/responses` 或 `?endpoints=/v1/chat/completions` 查询指定接口的模型和能力。仅有 Responses 关联的模型不能通过 Chat Completions 调用。Anthropic 的 `capabilities.tool_use` 是扩展字段，不代表服务端工具。

**OpenCode V2**：在「快速开发 → OpenCode」选择已启用且未过期的 API Key。默认使用 Responses，可在高级设置中选择多种协议、开启或关闭「仅显示原生协议模型」。

- **新建配置**：还没有配置文件时，下载 `opencode.json`。
- **合并已有配置**：选择 `opencode.json` 或 `opencode.jsonc`，在浏览器本地合并，不上传、不覆盖原文件。核对新增项后下载 `opencode.merged.jsonc`。副本会保留原有凭据，请勿分享或提交到仓库。

也可以复制 `providers` 片段，手动加入现有 `providers` 对象。使用未占用的提供商 ID，不要覆盖原文件。生成的条目只引用环境变量，不写入真实密钥。启动 OpenCode 服务前，将 `env` 指定的环境变量设为所选 Key 的值。下例使用 `LLMIO_API_KEY`；若提供商 ID 为 `llmio-hk`，则使用 `LLMIO_HK_API_KEY`。在 `/models` 中选择模型，不必修改默认模型。

```json
{
  "providers": {
    "llmio": {
      "name": "LLMIO",
      "package": "@opencode/ai/providers/openai-compatible/responses",
      "env": ["LLMIO_API_KEY"],
      "settings": {"baseURL": "http://localhost:7070/v1"},
      "discovery": {"format": "litellm", "path": "/v1/discovery/responses/model/info"}
    }
  }
}
```

单选默认包含可转换的模型，原有配置不变。多选时，管理台为同一基础 ID 添加 `-responses`、`-chat` 或 `-anthropic` 后缀，生成的提供商共用基础 ID 对应的环境变量。填写网关的 OpenAI 地址（`/v1` 或 `/openai/v1`），管理台会保留反向代理前缀并为 Messages 改用 `/anthropic/v1`。`path` 从域名根目录起算。

| 协议 | `package`（省略 `@opencode/ai/providers/`） | 默认 `discovery.path` | 仅原生时要求的关联 |
|---|---|---|---|
| Responses | `openai-compatible/responses` | `/v1/discovery/responses/model/info` | OpenAI Responses 或 ChatGPT OAuth |
| Chat Completions | `openai-compatible` | `/v1/discovery/chat/model/info` | OpenAI Chat |
| Anthropic Messages | `anthropic-compatible` | `/anthropic/v1/discovery/model/info` | Anthropic |

多选默认开启「仅显示原生协议模型」，路径末尾的 `/model/info` 改为 `/native/model/info`。这只筛选当前密钥可见的模型和能力，不改变实际推理的路由策略。存在多种原生关联的模型仍可出现在多个提供商下。关闭后 Chat 与 Anthropic 也可通过互转发现彼此的模型，Chat 还可发现 ChatGPT OAuth。使用多层网关时，目录只取当前网关的关联，不递归读取上游。

三个接口均使用 `litellm` 格式。实测 OpenCode 2.6.7 在原有 OpenAI 接口可识别上下文、输出上限和 `reasoning_effort_levels`，添加或移除模型无需修改配置。[客户端定期刷新](https://opencode.ai/docs/providers#gateway-model-discovery)，列表可能短暂滞后。已有静态 `models` 优先于发现结果，迁移时建议用新 ID 和独立环境变量。不要将网关密钥发送给不信任的地址。

`openai` 格式适合只读取模型 ID。对客户端不认识的逻辑 ID，实测它忽略了 `/models` 返回的 72,000 上下文和 7,000 输出上限，显示的是客户端默认值 200,000 和 32,000。若网关没有声明上限，其他两种格式也可能显示客户端默认值。

**自动识别与覆盖**

- 添加或编辑逻辑模型时，管理台通过 `POST /api/model-meta/resolve` 按名称预览参考能力。预览使用已启用的通用目录和已核实的型号规则，不会将识别结果写成手动覆盖，也不复制报价。自定义别名无法匹配时仍可创建；接入后以实际线路、协议和手工覆盖为准。OpenCode 专用发现接口会显式返回空等级列表，避免客户端为没有可靠等级的模型补出通用档位。
- 默认在启动时及每 15 分钟检查一次：有启用关联、且开启模型能力自动填写时，按 `model_autofill_policy.sources` 后台获取已选择的 models.dev / LiteLLM 公共全量目录，不上传模型名或凭据。缓存 24 小时，刷新失败保留旧目录。首次加载期间先返回路由能力与手工声明。设置 `LLMIO_DISCOVERY_AUTO=false` 可单独禁用发现的预热和自动补充，不影响关联表单。
- 仅在上游地址和模型 ID 都可靠匹配时自动补充。多条启用关联（含备用）的上下文和输出上限分别取最小值，有未知值时不自动声明该项；PDF、推理、推理等级取共同支持项，默认等级须一致。协议转换不自动声明 PDF 或推理。工具、视觉、结构化输出以实际路由开关为准，优先选择能同时满足工具、视觉、结构化输出的组合；冲突时依次优先工具、视觉、结构化输出。这些信息不代表实时健康检查。
- 在管理台新建或编辑模型时展开「公开元数据」，填写的字段优先，清空恢复自动值。`reasoning_efforts` 可选 `none/minimal/low/medium/high/xhigh/max`，设置等级即表示支持推理，默认等级必须在列表中。关闭推理时不能同时声明等级。

默认返回全部。OpenAI 可传 `limit`、`after`，Anthropic 可传 `limit` 和 `after_id` 或 `before_id`，Gemini 使用 `pageSize`、`pageToken` 和返回的 `nextPageToken`。页大小为 1–1000。

管理员也可在 `POST /api/models` 或 `PUT /api/models/{id}` 的正常请求体中加入下面的 **公开** 字段（示例为创建请求）。更新时 `discovery` 对象整体替换，省略或 `null` 保留原值，`{}` 清空覆盖。显示名默认为逻辑 ID。上下文和输出上限以 token 为单位，0 表示不覆盖。仅公开手工填写的报价，不公开内部备注、上游 ID 或采购价。报价单位为美元/百万 token，返回时转成美元/token；不填表示未知，显式 0 表示免费。这些声明不修改实际路由、计费或限额。

```json
{
  "name": "org/chat", "max_retry": 3, "time_out": 60,
  "discovery": {
    "display_name": "Chat", "description": "通用对话",
    "context_limit": 64000, "output_limit": 8192, "reasoning": true,
    "supports_pdf_input": true, "reasoning_efforts": ["high", "xhigh"],
    "default_reasoning_effort": "high",
    "input_price": 2.5, "output_price": 7, "cache_read_price": 0.5
  }
}
```

### 认证方式

使用[首次调用](#首次调用)创建的客户端 AuthKey。以下示例只查询模型列表；[发送 Anthropic 消息](wiki/API-Access.md#anthropic-messages)须使用 `POST` 和 JSON 请求体。

#### 1. OpenAI 格式端点（Bearer Token）
适用于：`/openai/v1/*` 和 `/v1/*` 中的 OpenAI 兼容端点
```bash
curl -H "Authorization: Bearer $LLMIO_API_KEY" http://localhost:7070/openai/v1/models
```

#### 2. Anthropic 格式端点（x-api-key 或 Bearer Token）
两种都收：Claude Code 在 `ANTHROPIC_API_KEY` 下发 `x-api-key`，在 `ANTHROPIC_AUTH_TOKEN` 下发 `Authorization: Bearer`。两个头同时出现时以 `x-api-key` 为准。
适用于：`/anthropic/v1/*` 和 `/v1/*` 中的 Anthropic 兼容端点
```bash
curl -H "x-api-key: $LLMIO_API_KEY" http://localhost:7070/anthropic/v1/models
curl -H "Authorization: Bearer $LLMIO_API_KEY" http://localhost:7070/anthropic/v1/models
```

#### 3. Gemini Native 端点（x-goog-api-key）
适用于：`/gemini/v1beta/*` 中的 Gemini 原生端点
```bash
curl -H "x-goog-api-key: $LLMIO_API_KEY" http://localhost:7070/gemini/v1beta/models
```

先将客户端地址指向[可信网关](wiki/API-Access.md#客户端环境变量)，再按客户端选择对应的一行（Claude Code 两种方式二选一）：

```bash
export OPENAI_API_KEY="$LLMIO_API_KEY"
export ANTHROPIC_API_KEY="$LLMIO_API_KEY"
export ANTHROPIC_AUTH_TOKEN="$LLMIO_API_KEY"
export GEMINI_API_KEY="$LLMIO_API_KEY"
```
> **注意**：`/v1/*` 路径为兼容性保留，建议使用新的供应商特定路径。

## 截图

<table>
  <tr>
    <td align="center"><img src="./docs/home.jpeg" alt="系统主页" /><br/><sub><b>系统主页</b> — 请求量、Token 用量与提供商指标总览</sub></td>
    <td align="center"><img src="./docs/with.jpeg" alt="多对一关联" /><br/><sub><b>模型关联</b> — 为同一模型配置多个提供商，支持权重、能力筛选与计费单价</sub></td>
  </tr>
  <tr>
    <td align="center"><img src="./docs/log.jpeg" alt="日志" /><br/><sub><b>请求日志</b> — 按模型、状态、TraceID、Session ID 等多维度检索与筛选</sub></td>
    <td align="center"><img src="./docs/chat-io.png" alt="会话 IO" /><br/><sub><b>会话 IO</b> — 查看单次请求的完整输入输出、延迟分解与 Token 计费明细</sub></td>
  </tr>
</table>

## 许可证

本项目基于 MIT License 发布。

## 星标历史

[![Stargazers over time](https://starchart.cc/atopos31/llmio.svg?variant=adaptive)](https://starchart.cc/atopos31/llmio)
