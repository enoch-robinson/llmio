# LLMIO

中文 | [English](README.md)

本 Fork 从 `origin/main` 创建工作分支，通过 PR 合入集成与发布主线 `main`。`master` 只镜像上游。定制镜像：`ghcr.io/enoch-robinson/llmio:latest`。参见[分支、同步与发布流程](docs/fork-maintenance.md)。

LLMIO 是一个基于 Go 的 LLM 负载均衡网关，为你的 LLM 客户端 (openclaw / claude code / codex / gemini cli / cherry studio / open webui ) 提供统一的 REST API、权重调度、可观测性与现代化管理界面，帮助你在一个服务中整合 OpenAI、Anthropic、Gemini 等不同模型能力。

个人自托管实验功能：[ChatGPT OAuth 授权与客户端接入](docs/chatgpt-oauth.md)。设置管理员 `TOKEN` 后可在「供应商」连接，默认自动管理加密密钥。**已有全模型 API Key 也能访问已发布的 ChatGPT 模型**，升级前请核对授权范围。使用前请确认适用条件；不需要时可设置 `LLMIO_CHATGPT_DISABLED=true`。

**QQ 群：1083599685**

## 在线 Demo

演示实例部署在 Vercel：**https://llmio-rust.vercel.app/**

控制台口令：`demo`

这是给人看形态的展示站，不是可以依赖的服务。控制台可以完整操作——里面预置了
三个供应商、两个带权重路由的模型和一整天的请求日志，所以每个页面一进去就有东西看。
有两处是刻意不真实的：供应商凭证全是占位符（`sk-demo-*`），因此"测试连通性"必然失败；
数据库落在函数实例的临时存储里，实例回收即重置。日志保留、压缩、空间回收这些后台
调度在那边不会运行。部署方式与"为什么只能用于演示"见
[docs/vercel-demo.md](docs/vercel-demo.md)。

## 架构图

![LLMIO 架构图](./docs/llmio.svg)

## 功能特性
- **OpenAI Decisions**：通过 `POST /v1/decisions` 原生调用判断、分类和评分模型，保留逐题答案和概率。见[配置、接口及验收说明](docs/openai-decisions.md)。
- **统一 API**：兼容 OpenAI Chat Completions、OpenAI Responses 、Gemini Native 与 Anthropic Messages 格式，支持透传流式与非流式响应。
- **协议互转**：客户端协议与上游协议不一致时自动翻译（OpenAI ⇄ Anthropic，含流式事件），转换边界内的字段要么整体拒绝并换下一家、要么逐条记账，不会静默丢弃。详见[协议互转](#协议互转)。
- **自定义请求头与会话键**：每个「模型 × 上游」关联可配置带 `{{...}}` 占位符的请求头，会话键按请求体、入站会话头、对话根哈希逐级派生并保证非空，因此强制要求会话头的上游（如 opencode）也能直接接入。详见[自定义请求头与会话键](#自定义请求头与会话键)。
- **权重调度**：`balancers/` 提供两种调度策略(根据权重大小随机/根据权重高低优先)，可按工具调用、结构化输出、多模态能力做智能分发。
- **可视化管理后台**：Web UI（React + TypeScript + Tailwind + Vite）覆盖总览、用量分析、快速开始、提供商、模型路由、请求日志、会话对比、配额、密钥与系统配置。
- **配额与余量**：把各家上游形态各异的用量 / 余额接口归一成同一结构，数据源分内置适配器、HTTP 与 JavaScript 沙箱脚本三类。详见[配额与余量](#配额与余量)。
- **峰谷计费**：按时段对输入 / 缓存读 / 输出三档单价乘以系数，条款挂在「模型 × 上游」关联上，全局一份工作日日历并支持节假日同步。详见[峰谷计费](#峰谷计费)。
- **用量分析**：时间序列、多维下钻、延迟分布、错误归类与模型性能五个视图，支持自定义时间范围与多值筛选。详见[用量分析](#用量分析)。
- **请求日志与会话对比**：日志页支持多维多选筛选，单条日志可查看完整请求 / 响应；对比页最多同时比较 6 条日志，按缓存真实的构造顺序做前缀分析。
- **访问密钥**：为不同客户端签发独立密钥，可单独启用 / 停用、设定过期时间、限制可用模型，并选择是否记录请求内容；每个密钥的使用次数与最近使用时间单独统计，日志页与分析页都可按其筛选。
- **日志保留**：「系统配置」页可设置保留天数与定时清理开关（后台每小时检查一次），日志页另有手动清理入口，历史清理记录可查。
- **速率与失败处理**：内建速率限制兜底、按模型可开关的熔断器与提供商连通性检测，保证故障隔离。
- **本地持久化**：通过纯 Go 实现的 SQLite (`db/llmio.db`) 保存配置和调用记录，开箱即用。
- **数据库压缩与空间回收**：请求正文按内容分块后全局去重，历史数据可原地迁移、可暂停续跑、可回滚；已释放的空间可在服务运行期间归还给文件系统，无需停机；空洞很大时也可一次整库重整（需要一段离线的独占窗口与约 2 倍库大小的空闲磁盘）。本机生产库副本实测 7.06 GiB → 1.47 GiB。详见[数据库压缩与空间回收](#数据库压缩与空间回收)。
- **会话追踪**：在任意请求体中传入 `session_id` 字段（OpenAI SDK 可使用 `extra_body`），网关会将其记录到日志中，支持在管理界面搜索或通过 `GET /api/logs?session_id=` 接口过滤。
- **可观测性**：每次请求均记录 TraceID、延迟分解（代理耗时 / 首包耗时 / 完成耗时）、TPS、Token 用量（输入 / 缓存 / 输出）及可选全量 IO 日志。支持按每百万 Token 单价（人民币 / 美元）计算单次请求费用，在日志详情中与提供商、模型等元数据一并展示。

## 部署

GHCR 镜像使用 OCI Zstd 压缩层，请确认容器运行时和镜像代理支持该格式。ChatGPT 授权助手不再打包进镜像，点击下载时由网关按需获取并校验；不能访问 GitHub 时可[只读挂载本地助手](docs/chatgpt-oauth.md#设置服务)。

### Docker Compose (推荐)
```yaml
services:
  llmio:
    image: ghcr.io/enoch-robinson/llmio:latest
    ports:
      - 7070:7070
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

### Docker
```bash
docker run -d \
  --name llmio \
  -p 7070:7070 \
  -v $(pwd)/db:/app/db \
  -e GIN_MODE=release \
  -e TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" \
  -e TZ=Asia/Shanghai \
  ghcr.io/enoch-robinson/llmio:latest
```

### 本地运行
从 [本 Fork 的 Releases](https://github.com/enoch-robinson/llmio/releases) 下载并解压对应平台的二进制。若没有目标版本，使用上方 GHCR 镜像，或按下方开发步骤执行 `make build`。
启动
```bash
GIN_MODE=release TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" ./llmio
```
运行后会自动在当前目录下创建 `./db/llmio.db` 作为 `sqlite` 持久化数据文件。

## 环境变量

| 变量 | 说明 | 默认值 | 备注 |
|------|------|--------|------|
| `TOKEN` | 管理令牌。留空会关闭管理和推理鉴权 | 无 | 公网访问必填 |
| `LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE` | 先将客户端迁移至独立 AuthKey，再设为 `false` 禁止管理令牌推理（同值 AuthKey 也会拒绝） | `true` | 显式空值或非法值按 `false` 处理 |
| `LLMIO_TRUSTED_PROXIES` | 可信反代 IP 或 CIDR，逗号分隔；直连可设 `none` | `127.0.0.1/32,::1/128` | 非法列表或全地址网段回退到回环地址 |
| `LLMIO_ADMIN_AUTH_FAIL_LIMIT` | 每个客户端在滑动窗口内允许的管理鉴权失败次数 | `10` | `0` 关闭，最大 `1000` |
| `LLMIO_ADMIN_AUTH_FAIL_WINDOW` | 管理鉴权失败统计窗口 | `1m` | `1s` 到 `24h` |
| `LLMIO_PRIVACY_KEY_FILE` | 策略加密密钥文件 | 数据库旁的 `.privacy.key` | 32 字节二进制密钥，建议分卷保管 |
| `LLMIO_PRIVACY_SOCKET` | 仅供可选本地 OCR 服务使用（NER 已停用） | 未启用 | Unix socket 路径；提取的文字仍只用同一套本地解析器检查 |
| `GIN_MODE` | 控制 Gin 运行模式 | `debug` | 线上请设置为 `release` 获得最佳性能 |
| `LLMIO_SERVER_PORT` | 服务监听端口 | `7070` | 服务监听端口 |
| `LLMIO_DISCOVERY_AUTO` | 自动补充公开模型能力 | `true` | 遵守模型自动填写策略。设为 `false` 停止模型发现的后台目录下载和自动补充，不影响关联表单或手工覆盖 |
| `TZ` | 时区设置，用于日志与任务调度 | 宿主机默认值 | 建议在容器环境中显式指定，如 `Asia/Shanghai` |
| `DB_COMPRESS` | 新写入的请求正文是否以压缩形态存储 | `true` | 设为 `false` 只影响新写入的行，历史压缩行仍可正常读取 |
| `DB_VACUUM` | 启动时执行一次 SQLite VACUUM | 不执行 | 设置为 `true` 启用。VACUUM 独占写入，需要约 2 倍库大小的空闲磁盘 |
| `DB_AUTO_VACUUM_REBUILD` | 既有库是否在启动时重建以启用增量回收空间 | `auto` | `auto` 只对空库设置 `auto_vacuum`；`on` 对既有库执行一次 VACUUM 完成转换（分钟级、独占写入、需 2 倍磁盘）；`off` 一概不修改。其他取值按 `auto` 处理 |
| `LLMIO_QUOTA_CONFIG` | 配额配置文件路径 | `./db/quota.config.json` | 只改文件位置；文件内容（含凭据）由控制台读写，不落数据库 |
| `LLMIO_QUOTA_ALLOW_WRITE` | 配额的写操作是否可用 | 允许写入 | 仅当取值恰为 `false`（区分大小写）时进入只读模式：`/api/quota` 下的写端点一律返回 403；试跑不改变任何状态，不受影响 |

> 关于压缩与回收的完整说明、控制台入口与管理接口，见[数据库压缩与空间回收](#数据库压缩与空间回收)。

### 管理鉴权与反向代理

管理接口优先读取 `X-LLMIO-Admin-Token: <TOKEN>`，仅当该头不存在时接受旧的 `Authorization: Bearer <TOKEN>`。专用头为空、重复或错误时不会回退。反代应保留该头、`If-Match` 和响应的 `Retry-After`，不要记录凭据。`/api/v1/models` 和 `/api/v1/model/*` 是推理发现接口，不接受管理专用头。

仅信任直接受控的反代，确保入口覆盖外部传入的 `X-Forwarded-For` 与 `X-Real-IP`。容器反代不在回环地址时，需配置实际代理地址，否则客户端会共用限流额度。管理接口按 IPv4 地址或 IPv6 `/64` 在单进程内计数；非空凭据验证失败达到上限后，后续携带凭据的请求返回 `429`，请按 `Retry-After` 秒数等待。配置变更后重启生效。

## 隐私保护

**默认关闭。** 配置 `TOKEN` 后打开「隐私保护」，先用可信域限制发给谁，再选改什么、留下什么。全新草稿推荐 `secrets: true` 和 `credential_scope: "focused"`，个人信息和 IP 按需开启。旧策略省略范围或使用 `expanded` 时保留扩展凭据识别。

**哪些原文可能外发？** `focused` 不单凭 `token`、`seed`、`pwd`、`mnemonic`、`secret`、`credential` 等 JSON 字段名或变量名判断。绝对 URL 中仍检查 `token`、`pwd`、`secret` 等查询参数，但 `seed` 参数名不再单独触发保护。未命中的真实秘密和嵌在词内的副本可能明文外发。所有策略仅用本地解析器，裸密钥、姓名、地址、关键词、正则和熵本身不触发保护，卡号和电话须在指定 JSON 字段中。观察模式发送原文；预览打码不证明出站已替换。

发布前用合成样本对比主备线路。切换线路时重新检查原始请求。保护模式下 IO 默认只留元数据，审计原文另设。旧二进制无法读取 `unchecked_domains` 非空的版本，降级前请看[配置、验证与安全回退](docs/gateway-privacy.md)。另见[历史验收记录](docs/gateway-privacy-results.md)。

## 协议互转

客户端协议与上游协议不一致时，网关在中间插一层翻译；两端协议相同时请求原样转发，不经过翻译层。

- **方向自动判定**：方向由「客户端协议」与「本次实际选中的上游类型」决定，逐个候选项判定，不需要为单次请求做配置。候选池按客户端协议构造：OpenAI 客户端可选 `openai` / `openai-res` / `anthropic` 上游，Anthropic 客户端可选 `anthropic` / `openai` 上游；Gemini 与 OpenAI Responses 上游不参与互转。
- **优先匹配相同协议**：模型上的「优先匹配相同协议」开关（默认开启）决定两种协议的上游是否一起参与调度。开启时只要该模型下存在说客户端协议的上游，就只在这些上游中选择，转换仅在没有本协议上游时兜底；关闭后整个候选池按权重参与。
- **转换范围**：请求体、非流式响应与流式事件三处都覆盖，Anthropic 的 `message_start` / `content_block_*` / `message_delta` / `message_stop` 与 OpenAI 的 chunk 序列可互相收发，包含工具调用、结束原因与用量口径的对应。
- **翻不过去的部分不静默丢弃**：整体无法表达时按「拒绝」处理，路由器换下一家；只丢个别字段时按「记账」处理，在请求日志里留下短码。前者如 `n>1`、结构化输出、非零 penalty、logprobs，后者如 `top_k`、`thinking` 与 `reasoning_content`。
- **在哪里看**：请求日志详情页在上游协议与客户端协议不同时显示「上游协议」字段与「协议转换」区块，逐条把短码译成说明；后端另有一条 `protocol bridged` 的告警日志。

跨协议转换时上游请求的 `max_tokens` 会补默认值 8192（Anthropic 侧必填，客户端未给时按此值补，并记 `defaulted_max_tokens`）。完整的逐字段映射、默认值取舍与流式状态机见 [docs/protocol-bridge.md](docs/protocol-bridge.md)，端到端验收见 `e2e/run_matrix.py`。

## 自定义请求头与会话键

- **自定义请求头**：每个「模型 × 上游」关联可以配置若干请求头，值支持 `{{...}}` 占位符：不含 `{{` 的值按字面量发送（既有配置行为不变），含占位符的按本次请求求值。可用占位符为 `{{session}}`、`{{session_id}}`、`{{model}}`、`{{provider_model}}`、`{{trace_id}}`、`{{auth_key_id}}`、`{{uuid}}`；未识别的占位符原样保留，便于暴露拼写错误而不是静默丢值。求值结果为空时由随机串兜底，保证已配置的请求头始终有非空值。
- **会话键派生**：`{{session}}` 按优先级取值并保证非空——请求体 `session_id` → 入站会话头（`x-opencode-session` / `x-session-id` / `session_id`）→ 对话根哈希 → 随机串。对话根哈希以请求体中首条 user 消息为指纹，客户端不作任何配合时，同一对话的各轮请求仍得到相同的值，不同对话得到不同的值。
- **为什么需要它**：部分上游（如 opencode）强制要求每个请求携带会话头，缺失或为空都会直接返回 400；而在自定义请求头里写死一个值，会让该上游下所有客户端、所有会话塌缩成同一个会话，造成上下文串扰与缓存互相覆盖。
- **请求头优先级**：提供商自身配置 > 自定义请求头 > 透传的客户端请求头。「请求头透传」开关决定是否把客户端原始请求头带上去；无论是否透传，鉴权头与 `Accept-Encoding` 都会被剔除（前者避免凭据外泄，后者必须留给 Go 传输层自行协商，否则响应不会被透明解压）。

## 数据库压缩与空间回收

请求日志的体积几乎全部来自 `chat_ios` 表的三列正文（`input`、`of_string`、`of_string_array`）。
编码类客户端每一轮都会把整段对话历史重新发送，因此第 N 轮的请求体几乎逐字节包含第 N−1 轮，
同一段内容会在不同轮次之间重复出现数百次。逐行压缩看不到这一点（每行是独立的压缩窗口），
整行哈希去重也命中不了（字节完全相同的整行占比不到 1%）。有效的办法是**按内容分块后全局去重**：
同一段内容只保留一份。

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

SQLite 删除行只是把页放回空闲列表；默认配置（`auto_vacuum=0`）下文件不会缩小。把页还给文件系统有
两条路，它们要的东西不一样：

- **增量回收**要求数据库处于 `auto_vacuum=INCREMENTAL`（值为 2）。`auto_vacuum=0` 的库上它是个空
  操作，所以那两个入口在这种库上**直接置灰**并把理由写在旁边。
  - **新库**：在建表之前自动设为 INCREMENTAL，无额外代价。
  - **既有库**：默认**不做任何修改**。需要转换时显式设置 `DB_AUTO_VACUUM_REBUILD=on`，服务会在
    监听端口之前执行一次 VACUUM（本机 7 GiB 库实测约 1 分钟）。转换期间独占写入，需要约 2 倍库
    大小的空闲磁盘；磁盘不足时跳过并记录原因，不影响服务启动。
  - **一轮做什么**：逐个空闲页归还给文件系统（驱动会忽略 pragma 的参数，所以"一批"是一个事务里
    连打若干条语句）。批量从 64 条起，在 16–512 之间按上一批的实测耗时自适应，目标每批约 2.5 秒
    ——批量必须跟着库走：同样 512 条在一份库上 1.1 秒、在另一份上 8.9 秒，而越过 5 秒写请求就会
    失败。它不修改数据，可以重复执行，也可以中断。单轮最长 90 秒，未完成的部分留待下一轮；连续
    模式下批与批之间暂停 0.1 秒，使写入请求排队等待而不是失败。回收期间读取不受影响，写入请求
    会变慢。
- **整库重整（VACUUM）** 不要求 `auto_vacuum` 是哪个值。它把整个库重写一遍，一次把所有空闲页还
  干净，比增量回收快得多（同一份 7 GiB 的库实测：几乎全是空闲页时 **895 毫秒**，全是活页时
  **56 秒**——耗时跟**活数据量**走，不跟文件大小走），但整段过程独占数据库：读与写都进不来，写
  请求等满 5 秒的耐心就失败。它需要约 2 倍库大小的空闲磁盘（动手之前预检）并且**一旦开始无法
  中途停止**——一条语句没有"停下来"的时机。空洞很大（迁移、回滚、批量删除之后）时用它。
- **两种方式的分工**：空闲空间很大时用 VACUUM（一次完成，但需离线且需 2 倍磁盘）；日常产生的小
  空洞用增量回收（在线，不需要额外磁盘，但要先做上面那次转换）。

### 控制台

控制台「系统配置」页的**数据库压缩**卡片提供迁移进度与压缩比、数据库文件大小与可回收空间读数，
以及「开始迁移」「暂停」「回滚为明文」「回收空间」「立即重整」五个操作，并可在「调整策略」中配置
迁移策略（是否后台自动推进、每批行数、每批字节数、批间暂停、冷静期），在「回收策略」中配置回收
策略（是否后台自动回收、可回收空间门槛、检查周期）。两个回收入口在确认之前各说各的代价：回收说
写入排队变慢，重整说读写都进不来、写入请求会失败。输入项标题旁的「?」在悬停或键盘聚焦时给出
取值范围与越界行为。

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
36 秒，配合 VACUUM 后数据库文件 7.06 GiB → 1.47 GiB；增量回收平均约 1,500 页/秒。完整的测量
过程与取舍见 [docs/db-compression-phase0.md](docs/db-compression-phase0.md)（读路径基准）、
[docs/db-compression-phase3.md](docs/db-compression-phase3.md)（块表与去重）、
[docs/db-compression-phase4.md](docs/db-compression-phase4.md)（迁移与调度）、
[docs/db-compression-phase5.md](docs/db-compression-phase5.md)（存储层与增量回收）、
[docs/db-compression-phase6.md](docs/db-compression-phase6.md)（响应体两列的原地回填）、
[docs/db-compression-phase7.md](docs/db-compression-phase7.md)（整库重整、自适应批量，以及重整
期间写入请求的实测代价）、
[docs/db-compression-safety.md](docs/db-compression-safety.md)（帧格式与安全边界）。
“改用逐行标准 gzip”这一方案按实测体积评估后已否决，见
[docs/db-compression-replacement-evaluation.md](docs/db-compression-replacement-evaluation.md)。

## 配额与余量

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

克隆项目
   ```bash
   git clone https://github.com/enoch-robinson/llmio.git
   cd llmio
   ```
使用 go.mod 指定的 Go、Node 22.12+（22.x）和 webui/package.json 指定的 Bun：

前端使用 `webui/bun.lock` 冻结安装，依赖安装脚本默认禁用。`overrides` 将 Radix 弹层和滚动锁依赖各固定为一个版本，避免关闭菜单后页面无法点击或滚动。测试请用 `bun run test` 调用 Vitest，不要使用 Bun 内置测试器。
   ```bash
   make setup
   make dev
   ```
访问 `http://127.0.0.1:5173/`。开发后端默认监听 `127.0.0.1:17070`，数据库为 `.artifacts/dev.db`。`make preview` 改用一次性演示库（登录输入 `preview`），停止后删除。`make build` 构建内嵌管理台的正式二进制；`make run` 需要已有前端产物，默认使用实际库。

测试
   ```bash
   make check  # lint、类型检查与 vet
   make commit-check  # 按暂存内容分流，见 docs/commit-check.md
   make ci     # 完整源码门禁，报告在 .artifacts/checks.jsonl
   python e2e/run_matrix.py --upstream stub
   ```

- `go test ./...` 跑后端单测；前端单测与覆盖率门禁由 `bun run test:coverage` 执行，阈值写在 `webui/vitest.config.ts`，低于阈值即失败。
- `e2e/run_matrix.py` 是协议互转的端到端验收车，默认使用本地桩上游，不依赖外部凭据；加 `--upstream opencode` 可对真实上游跑小矩阵（会消耗用量）。`e2e/check_compression.py` 不信任接口自报的数，直接打开库文件核对压缩形态与 `auto_vacuum` 是否真的落在磁盘上。`e2e/check_vacuum.py` 量的是重整对并发流量的代价：复制一份库、删行造出空洞、重整，再数期间有多少写请求失败、最长等了多久。它拒绝指向仓库目录下的库，一切写入只落在自己的副本上；`--leave` 会备好一个"洞还没收"的实例交人手点。
- `.github/workflows/test.yml` 并行执行前端 lint 与测试、生产资源构建与 Go 检查。Go 全仓测试一次生成覆盖率，仍要求 ≥70%。

## API 端点

LLMIO 提供多供应商兼容的 REST API，支持以下端点：

| 供应商 | 端点路径 | 方法 | 功能 | 认证方式 |
|--------|----------|------|------|----------|
| OpenAI / OpenRouter | `/openai/v1/models`、`/openai/v1/models/{id}` | GET | 模型列表、详情及 OpenRouter 能力字段 | Bearer Token |
| OpenRouter | `/api/v1/models`、`/api/v1/model/{id}` | GET | 模型列表、单模型（`data` 包装） | Bearer Token |
| LiteLLM | `/v1/model/info`、`/openai/v1/model/info` | GET | 模型能力与公开报价，支持 `?model={id}` | Bearer Token |
| OpenAI | `/openai/v1/chat/completions` | POST | 创建聊天完成 | Bearer Token |
| OpenAI | `/openai/v1/responses` | POST | 创建响应 | Bearer Token |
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

发现请求只读本地配置和内存目录，按管理台展示顺序返回当前密钥有权使用、且存在已启用兼容关联的逻辑模型（含协议转换）。未授权和不存在的详情均返回 404。Chat 和 Responses 同时存在时默认描述 Chat；可用 `?endpoints=/v1/responses` 或 `?endpoints=/v1/chat/completions` 查询指定接口的模型和能力。如果 Responses 关联也可能进入 Chat 候选池，其限制会纳入 Chat 的自动聚合，但不会据此新增 Chat 功能。Anthropic 的 `capabilities.tool_use` 是扩展字段，不代表服务端工具。

**OpenCode V2**：在「密钥管理 → OpenCode 配置」复制单个提供商片段，加入现有 `providers`，不要覆盖同名项或替换整个文件。也可在浏览器本地选择 `opencode.json` 或 `opencode.jsonc`，检查新增项后下载合并副本；副本保留原文件中的凭据，不要分享。为 OpenCode 服务设置片段中 `env` 指定的环境变量（下例为 `LLMIO_API_KEY`，若 ID 是 `llmio-hk` 则为 `LLMIO_HK_API_KEY`），在 `/models` 中选择模型，不必修改默认模型。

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

使用 Chat Completions 时将 `package` 改为 `@opencode/ai/providers/openai-compatible`，`path` 改为 `/v1/discovery/chat/model/info`。`path` 从域名根目录起算，反向代理前缀也要包含在内。两个接口按当前网关密钥和协议过滤，实测 OpenCode 2.6.7 可识别上下文、输出上限和 `reasoning_effort_levels`，添加或移除模型无需修改配置。[客户端定期刷新](https://opencode.ai/docs/providers#gateway-model-discovery)，列表可能短暂滞后。已有静态 `models` 优先于发现结果，迁移时建议用新 ID 和独立环境变量。不要将网关密钥发送给不信任的地址。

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

LLMIO 根据端点类型使用不同的认证方式：

#### 1. OpenAI 格式端点（Bearer Token）
适用于：`/openai/v1/*` 和 `/v1/*` 中的 OpenAI 兼容端点
```bash
curl -H "Authorization: Bearer YOUR_TOKEN" http://localhost:7070/openai/v1/models
```

#### 2. Anthropic 格式端点（x-api-key 或 Bearer Token）
两种都收：Claude Code 在 `ANTHROPIC_API_KEY` 下发 `x-api-key`，在 `ANTHROPIC_AUTH_TOKEN` 下发 `Authorization: Bearer`。两个头同时出现时以 `x-api-key` 为准。
适用于：`/anthropic/v1/*` 和 `/v1/*` 中的 Anthropic 兼容端点
```bash
curl -H "x-api-key: YOUR_TOKEN" http://localhost:7070/anthropic/v1/messages
# 同一个 token，换成 ANTHROPIC_AUTH_TOKEN 的携带方式：
curl -H "Authorization: Bearer YOUR_TOKEN" http://localhost:7070/anthropic/v1/messages
```

#### 3. Gemini Native 端点（x-goog-api-key）
适用于：`/gemini/v1beta/*` 中的 Gemini 原生端点
```bash
curl -H "x-goog-api-key: YOUR_TOKEN" http://localhost:7070/gemini/v1beta/models
```

对于cc或者codex, 使用如下环境变量接入鉴权
```bash
export OPENAI_API_KEY=<YOUR_TOKEN>
export ANTHROPIC_API_KEY=<YOUR_TOKEN>
# 可选：也认 ANTHROPIC_AUTH_TOKEN（它以 Authorization: Bearer 发送）
export ANTHROPIC_AUTH_TOKEN=<YOUR_TOKEN>
export GEMINI_API_KEY=<YOUR_TOKEN>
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
