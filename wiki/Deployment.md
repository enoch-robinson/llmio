# 部署

LLMIO 是一个单二进制服务。控制台前端已经编译进二进制，启动后同时提供页面、聊天 API 和管理 API。数据保存在本地 SQLite 文件中。

![部署结构](images/deployment.svg)

## 升级前确认隐私保护已移除

**如果依赖旧策略，请先暂停流量，不要直接用新版打开原库。** 新版不再按隐私策略限制线路、拦截或遮盖请求、还原回复、执行 OCR 或写入审计。即使旧策略仍在生效，升级后原文也可能直接发给主路、备路或独立的 Token 计数端点。开启「记录 IO」的 AuthKey 还可能保存请求和响应正文。请先落实替代防护，逐项核对上游地址和 IO 设置。

1. 停止所有使用该库的实例，按[数据、备份与恢复](#数据备份与恢复)保留完整备份、对应密钥、配置和原版本。不要让新旧版本共用数据库。
2. 用独立副本验证。新版在启动迁移事务中删除 `privacy_revisions`、`privacy_events` 两表及全部数据，包括生效策略、历史版本、审计事件、原文片段和反馈。迁移失败会回滚并停止启动；迁移提交后，重启不会恢复这些数据。磁盘上的密钥和备份不会自动删除，仍需限制访问。
3. 核对普通业务数据、请求日志和已有 IO 均保留，重启后再次核对。没有保存的正文不会补录。移除旧管理接口调用和状态轮询；[按需分析](Logs-and-Compare.md#按需隐私分析)只能事后检查已保存的输入，不能替代实时保护。验证通过后再升级正式库，重复检查后恢复流量。

## 部署方式

| 方式 | 适用场景 |
|---|---|
| Docker Compose | 推荐。升级、挂载卷和环境变量都清晰。 |
| Docker | 单容器运行，参数直接写在命令行。 |
| 发布包 | 不使用 Docker，直接运行 Linux / Windows / macOS 二进制。 |
| 源码构建 | 需要修改代码或构建本 Fork 的 `main`；`master` 只镜像上游。 |

以下示例假定已在当前终端导出足够长的随机 `TOKEN`，不要把值写入仓库。留空会关闭管理和推理鉴权。容器只向本机发布端口，远程访问请先配置 [HTTPS 反向代理](#反向代理)。

本 Fork 的 GHCR 镜像使用 OCI Zstd 层，升级前确认运行时与镜像代理支持。镜像基于 distroless，没有 shell；用 `docker logs llmio` 或从宿主机检查数据卷。为兼容已有挂载，容器仍以 root 运行。ChatGPT 授权助手按需下载并校验 SHA256，离线部署见[只读挂载说明](../docs/chatgpt-oauth.md#设置服务)。

## Docker Compose

创建目录：

```bash
mkdir -p llmio && cd llmio
```

创建 `docker-compose.yml`：

```yaml
services:
  llmio:
    image: ghcr.io/enoch-robinson/llmio:latest
    container_name: llmio
    ports:
      - "127.0.0.1:7070:7070"
    volumes:
      - ./db:/app/db
    environment:
      - GIN_MODE=release
      - TOKEN=${TOKEN:?请先设置管理密钥 TOKEN}
      - TZ=Asia/Shanghai
    restart: unless-stopped
```

启动并检查：

```bash
docker compose up -d
docker compose ps
curl -H "X-LLMIO-Admin-Token: ${TOKEN:?请先设置管理密钥 TOKEN}" http://127.0.0.1:7070/api/version
```

执行下面的升级命令前，先完成[升级前检查和备份](#升级前确认隐私保护已移除)。支持的旧库会在[启动时迁移](../docs/db-schema.md#启动迁移)；未知结构或未来版本会被拒绝。

```bash
docker compose pull
docker compose up -d
```

容器重建会保留挂载的 `./db`。

## Docker

```bash
docker run -d \
  --name llmio \
  -p 127.0.0.1:7070:7070 \
  -v "$PWD/db:/app/db" \
  -e GIN_MODE=release \
  -e TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" \
  -e TZ=Asia/Shanghai \
  --restart unless-stopped \
  ghcr.io/enoch-robinson/llmio:latest
```

## 发布包

在[本 Fork 的 Releases](https://github.com/enoch-robinson/llmio/releases) 选择应用版本和平台，不要选 `auth-v*` 授权助手。没有对应附件时使用 GHCR 镜像或[从源码构建](#从源码构建)。以 Linux amd64 为例，把对应 `.tar.gz` 附件的下载地址设为 `ARCHIVE_URL`，在空目录中下载、核对后解压，保留可执行文件旁的 `helpers/`：

```bash
wget -O llmio.tar.gz "${ARCHIVE_URL:?请先设置发布包地址}"
tar -xzf llmio.tar.gz
GIN_MODE=release TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" ./llmio
```

正式二进制默认监听所有网络接口，启动前用防火墙限制访问。程序会在当前目录创建 `./db/llmio.db`。请让运行用户对 `./db` 有读写权限。

## 从源码构建

按[环境要求](Development.md#环境要求)准备 Go 和 Bun。在仓库根目录执行：

```bash
make doctor
make setup
make build
GIN_MODE=release TOKEN="${TOKEN:?请先设置管理密钥 TOKEN}" ./llmio
```

`make build` 先构建前端，再把 `webui/dist` 嵌入正式二进制。分步构建见[开发与测试](Development.md#构建前端)。`devui` 仅用于本地开发，不用于部署。

## 环境变量

| 变量 | 说明 | 默认值 | 备注 |
|---|---|---|---|
| `TOKEN` | 控制台登录与 API 鉴权令牌 | 空 | 公网部署必须设置。为空时管理接口和聊天接口不校验令牌。 |
| `LLMIO_ALLOW_ADMIN_TOKEN_INFERENCE` | 是否允许管理员令牌调用普通推理接口 | `true` | 先迁移到独立 AuthKey，再设 `false`；显式空值或非法值按 `false`，同值 AuthKey 也被拒绝。 |
| `LLMIO_TRUSTED_PROXIES` | 可信代理 IP 或 CIDR，逗号分隔 | `127.0.0.1/32,::1/128` | 直连可用 `none`。只信任受控代理。 |
| `GIN_MODE` | Gin 运行模式 | `debug` | 生产环境设为 `release`。 |
| `LLMIO_SERVER_PORT` | 服务监听端口 | `7070` | 只改监听端口，不改变容器映射。 |
| `TZ` | 时区 | 宿主机默认 | 影响日志时间、定时清理与峰谷计费的工作日判定。容器中建议显式设置。 |
| `DB_COMPRESS` | 新写入的请求正文是否压缩存储 | `true` | 设为 `false` 只影响新写入的行，历史压缩行仍可读。 |
| `DB_VACUUM` | 启动时执行一次 SQLite `VACUUM` | 不执行 | 设为 `true` 启用。需要独占写入与约 2 倍库大小的空闲磁盘。 |
| `DB_AUTO_VACUUM_REBUILD` | 既有库是否在启动时转换为增量回收模式 | `auto` | `auto` 只对空库设置；`on` 对既有库执行一次 `VACUUM` 完成转换；`off` 不修改。 |
| `LLMIO_QUOTA_CONFIG` | 配额配置文件路径 | `./db/quota.config.json` | 文件内容由控制台读写，不落数据库。 |
| `LLMIO_QUOTA_ALLOW_WRITE` | 是否允许配额写操作 | 允许 | 只有值为 `false`（区分大小写）时进入只读模式。 |
| `LLMIO_DB_PATH` | 数据库文件路径 | `./db/llmio.db` | 用于把数据库放到指定位置。 |
| `PORT` | 平台注入的监听端口 | 空 | 仅在未设置 `LLMIO_SERVER_PORT` 时使用。 |
| `LLMIO_DEMO_SEED` | 启动时灌入演示数据 | 不启用 | 只用于展示环境。会往空库写入演示提供商、模型与日志。 |
| `VERCEL` | Vercel 平台标记 | 空 | 平台自带。会启用演示数据与临时数据库路径。 |

其他变量和管理鉴权限流见 [README](../README_cn.md#环境变量)。压缩与回收见[数据库维护](Database-Maintenance.md)，配置接口与策略键见[配置说明](Configuration.md)。

## 反向代理

LLMIO 自身只监听 HTTP，不处理 TLS。公网部署时在前面放 Nginx、Caddy 或云负载均衡。

Nginx 示例：

```nginx
server {
    listen 443 ssl http2;
    server_name llmio.example.com;

    ssl_certificate     /etc/letsencrypt/live/llmio.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/llmio.example.com/privkey.pem;

    client_max_body_size 100m;

    location / {
        proxy_pass http://127.0.0.1:7070;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $remote_addr;

        # 流式响应必须关闭缓冲
        proxy_buffering off;
        proxy_cache off;

        # 大于模型配置的超时时间
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
```

要点：

- 边缘代理覆盖外部传入的 `X-Forwarded-For` 和 `X-Real-IP`。容器反代须按网关看到的实际代理地址设置 `LLMIO_TRUSTED_PROXIES`，以免所有客户端共用管理鉴权限额。保留 `X-LLMIO-Admin-Token`、`If-Match` 和响应的 `Retry-After`，不记录凭据。
- 关闭 `proxy_buffering`，否则 SSE 会被代理攒起来，客户端看不到逐字输出。
- `proxy_read_timeout` 要大于模型的超时时间。
- 如果客户端会发送大请求体，调大 `client_max_body_size`。
- 不需要 WebSocket 配置。
- 如果使用 Cloudflare 等 CDN，确认其没有缓冲 `text/event-stream`。

Caddy 示例：

```caddy
llmio.example.com {
    reverse_proxy 127.0.0.1:7070 {
        flush_interval -1
    }
}
```

`flush_interval -1` 让 Caddy 立即转发流式响应。

## 数据、备份与恢复

默认数据目录是 `./db`。备份要包含隐藏文件；自定义数据库、配额和密钥路径时，另行备份对应文件。

| 文件 | 内容 |
|---|---|
| `llmio.db` | 提供商、模型、关联、密钥、配置、请求日志、请求正文。 |
| `llmio.db.bak` | 数据库压缩迁移前的备份（如果按约定放置）。 |
| `quota.config.json` | 配额与余量数据源配置，包含凭据。 |
| `.credential.key` | 订阅凭据密钥，另存安全副本。 |
| 旧版 `.privacy.key` 或自定义密钥文件 | 恢复旧版策略时需要与备份匹配的密钥。新版不自动清理它。 |

程序不会自动备份或降级。以 Docker Compose 为例，停服后复制整个目录：

```bash
docker compose stop
cp -a db "db-backup-$(date +%Y%m%d-%H%M%S)"
```

日常备份后可执行 `docker compose start`。升级时保留原备份，用另一份副本验证启动和数据，停止验证实例后再升级正式实例。

**仅换回旧程序无法恢复已删除的数据。** 回退时先停服，另存升级后的数据目录，核对备份后的新增写入（不会自动合并）。恢复升级前的完整备份、配置和对应密钥，固定原版本再启动，验证策略和普通数据后再放行。用新版启动恢复的旧库会再次删除旧表。

`llmio.db.bak` 这个文件名有特殊含义：数据库压缩页面会自动探测它，并在迁移前检查它是否不小于当前数据库。不要把其他备份随意命名为这个文件。

## 资源与容量

- CPU 与内存：服务已在 100m CPU / 128Mi 内存的容器中启动并处理请求（Sealos 环境实测）。这是可运行的最低配置参考，不是性能承诺。
- 分析页：加载大量日志主要消耗 CPU 与磁盘 I/O。同一环境下，约 7.8 万条日志的分析页约需 22 秒。需要频繁查看大窗口时，应分配更多 CPU。
- 磁盘：主要由请求日志和请求正文占用。开启 IO 记录后，正文会显著增加占用。
- 数据库：SQLite 单写入者。不要对同一个 `db` 目录启动多个 LLMIO 实例。
- 文件句柄：大量并发流式请求会占用连接，按需调整容器的 `nofile` 限制。
- 日志保留：在控制台「系统配置」中设置保留天数与定时清理，避免磁盘无限增长。

## 安全建议

1. 设置足够长的随机 `TOKEN`，不要使用示例值。
2. 不要把 `7070` 直接暴露到公网；通过反向代理提供 TLS。
3. 为不同客户端创建独立的 AuthKey，按模型限制权限，并设置有效期。
4. 定期轮换 `TOKEN` 与上游 API Key。
5. 保护 `./db` 目录：数据库和配额配置中包含上游凭据。
6. 不需要 IO 记录时保持关闭，减少敏感请求正文的落盘。
