# 开发与测试

在仓库根目录执行 `make help` 查看常用命令。目标定义见 [makefile](../makefile)，暂存检查的分流、隔离和复用条件见[本地提交检查](../docs/commit-check.md)。开始开发前先读[维护流程](../docs/fork-maintenance.md)。

## 工作区与环境诊断

`make status` 只读本地分支、HEAD、本地与远端跟踪的 main、领先/落后数、文件状态和工具版本。`origin/main` 是本地快照，不代表服务器的最新状态；新建分支前按[维护流程](../docs/fork-maintenance.md)刷新。`make check-status` 用于核对上一次检查和当前输入。查询可加 `FORMAT=json`，不安装依赖、不暂存或切换分支。

`make doctor` 检查项目固定的 Go/Bun 版本、基础工具、锁文件、离线 Go 依赖和前端直接依赖。首次缺依赖只提示，确认后用 `make setup`。`make doctor PROFILE=ci` 将缺依赖视为失败，并检查 Python、ShellCheck、语料等。`PROFILE=release` 还会用 `gh` 联网核对本仓库、默认分支、当前登录用户与写权限；不代表标签推送一定被允许。镜像由 Actions 构建，不要求本地有 Docker。

## 环境要求

| 工具 | 版本 |
|---|---|
| Go | 使用 [go.mod](../go.mod) 的 `go` 版本。 |
| Bun | 使用 [webui/package.json](../webui/package.json) 的 `packageManager` 指定版本。 |
| Python 3 | `make test-tools` 的端到端矩阵脚本单元测试使用 `python3` 标准库，无需额外安装 Python 包。 |
| ShellCheck | `make check-workflows`、`make check-fast` 和全量 CI 需要 `shellcheck`。优先使用本机 `actionlint`；缺少时通过 `go run` 运行 v1.7.12，首次需下载 Go 模块。离线开发请预装两者。 |
| SQLite | 不需要单独安装。项目使用纯 Go 驱动。 |

## 目录结构

| 目录 | 内容 |
|---|---|
| `main.go` | 启动服务、注册路由。正式构建由 `webui_embed.go` 嵌入前端，开发构建用 `webui_dev.go`。 |
| `handler/` | HTTP 处理与请求参数。 |
| `service/` | 调度、重试、记录、统计、压缩、配额等业务逻辑。 |
| `providers/` | 上游适配器。 |
| `balancers/` | Lottery、Rotor 与熔断。 |
| `bridge/` | OpenAI 与 Anthropic 的协议转换纯函数。 |
| `models/` | GORM 实体、数据库初始化、压缩存储。 |
| `quota/` | 配额数据源、内置适配器、脚本沙箱。 |
| `webui/` | React + TypeScript + Vite 控制台。 |
| `e2e/` | 端到端验收脚本与桩上游。 |
| `docs/` | 设计文档与测量记录。 |

## 本地启动

首次开发先检查工具、下载 Go 模块并按 `webui/bun.lock` 冻结安装前端依赖（禁用安装脚本）：

```bash
make doctor
make setup
make dev
```

`make dev` 和 `make preview` 通过 [scripts/dev.sh](../scripts/dev.sh) 同时启动 API 和 Vite，只监听本机，不需要 `webui/dist`。打开 <http://127.0.0.1:5173/>，API 默认监听 `127.0.0.1:17070`。演示模式登录时输入 `preview`。

两个目标都会覆盖 `LLMIO_DB_PATH` 和 `LLMIO_QUOTA_CONFIG`，即使启动时显式传入也不例外。配额配置独立于数据库，可能包含明文凭据。

| 命令 | 数据库 | 配额配置 | 退出后 |
|---|---|---|---|
| `make dev` | `.artifacts/dev.db` | `.artifacts/dev-quota.json` | 保留，供下次开发使用。 |
| `make preview` | `preview.db` | `preview-quota.json` | 两者都在本轮 `.artifacts/dev.XXXXXXXX/` 临时目录下，随目录删除。 |

**迁移旧配置**：脚本不会自动复制或改写旧文件。新路径没有文件时，配额列表初始为空，保存后才会创建文件。若以前显式指定了开发专用文件，可按下方示例单独启动 API 并沿用原路径，或核对后在开发控制台重新配置。不要把正式凭据复制到开发环境。

### 后端

单独启动 API 时，`devui` 不会自动隔离数据库或配额文件。请同时指定两条路径；已有开发专用配额文件时，将下面的 `LLMIO_QUOTA_CONFIG` 换成该文件的路径：

```bash
LLMIO_DB_PATH=.artifacts/dev.db LLMIO_QUOTA_CONFIG=.artifacts/dev-quota.json \
  LLMIO_SERVER_PORT=17070 go run -tags=devui .
```

`make run` 只执行 `go run .`，不会格式化、整理依赖或构建前端。它和不带 `devui` 的 `go build`、根包测试都需要先用 `make webui` 生成 `webui/dist/index.html` 和 `webui/dist/assets/`。正式模式默认监听所有接口的 `7070` 端口，使用实际库 `./db/llmio.db`。配额文件仍由 `LLMIO_QUOTA_CONFIG` 指定，未设置或仅含空白时使用 `./db/quota.config.json`。启动前设置随机 `TOKEN` 并限制网络访问。

### 前端开发服务器

```bash
cd webui
LLMIO_SERVER_PORT=17070 bun run dev
```

仅在分开启动时需要另开终端执行。Vite 支持热更新，将 `/api`、`/v1`、`/openai`、`/anthropic` 和 `/gemini` 代理到本机 API。两端的 `LLMIO_SERVER_PORT` 要一致，单独运行时未设置则默认 `7070`。

### 构建前端

```bash
make webui
```

等价于：

```bash
cd webui
bun install --frozen-lockfile --ignore-scripts
bun run build
```

产物在 `webui/dist`，会被 Go 的 `//go:embed` 嵌入二进制。

### 构建二进制

`make build` 先执行 `make webui`，再用 `CGO_ENABLED=0 go build -tags=nomsgpack -o llmio .` 构建正式二进制。Windows 手动构建时指定 `-o llmio.exe`。

新构建的程序可直接执行 `./llmio --version` 或 `./llmio --version --format=json`，无需打开数据库。`make build-info` 默认查询根目录 `./llmio`，也可用 `make build-info BINARY=.artifacts/llmio FORMAT=json` 检查本机 CI 产物。该命令会执行程序，只指定可信的本机二进制；旧版不支持此参数，请先重新构建。输出包含版本、提交、平台、工作区状态与构建模式；未能取得 VCS 状态时 `dirty` 为 `null`，不能当作干净构建。开发版本标识不改变管理 API 的版本契约。

### 浏览器冒烟

本地先构建最新的 `webui/dist`，并准备 Python Playwright（支持 `route_web_socket`）和 Chromium。运行 `make smoke-ui`，或用 `make smoke-ui PAGE=logs FORMAT=json` 只检查单页。支持 `providers`、`model-providers`、`logs`、`quickstart`，分别检查批量确认、关联高级设置、日志技术细节与快速配置示例。脚本不自动安装依赖、构建或启动后端。使用隔离浏览器和合成数据，拦截外部请求，验证桌面和窄屏交互、横向溢出和脚本异常，不验证真实上游或持久化。

报告在 `.artifacts/ui/report.json`，本轮截图以报告引用为准。单页重跑不会删除其他页面截图。失败时检查 `cases[].errors` 或 `error`，截图经人工核对后再用于 PR。

## 测试

以下目标都不要求已有 `webui/dist`：

| 命令 | 范围 |
|---|---|
| `make check-fast` | 格式、工作流和工具回归，不构建前端。 |
| `make check-workflows` | Bun 校验 Action 版本、运行时版本和发布依赖，用模拟 `gh` 执行发布预检，再运行 ShellCheck、Actionlint。不访问真实发布目标。 |
| `make check` | 前端 lint、类型检查和 Go vet。 |
| `make test-tools` | 提交检查工具与端到端矩阵脚本的回归测试。 |
| `make test` | 工具回归测试、Go 与前端单测。 |
| `make test-full` | 工具回归测试和两端覆盖率门禁。 |
| `make test-race` | 鉴权、隐私、流式改动的竞态检查。默认包见 [makefile](../makefile) 的 `RACE_PACKAGES`，按影响范围补测。 |

### Go 单元测试

```bash
go test -tags=devui ./...
```

单个包：

```bash
go test ./balancers/...
```

单个用例：

```bash
go test ./balancers -run '^TestLotteryPopSingle$'
```

Go 覆盖率门禁：

```bash
GOFLAGS=-tags=devui make cover
```

阈值为 70%，低于阈值或无法读取总覆盖率即失败。不带 `devui` 直接执行 `make cover` 前先构建前端。

如果遇到缓存权限问题：

```bash
GOCACHE="$PWD/.gocache" go test -tags=devui ./...
```

测试结束后删除 `.gocache`。

### 前端测试

```bash
cd webui
bun run lint
bun run typecheck
bun run test
bun run test:coverage
```

按改动范围可用 `bun run lint:changed` 和 `bun run test <测试文件>`。用 `bun run test` 调用 Vitest，不是 `bun test`。`test:coverage` 的阈值见 [webui/vitest.config.ts](../webui/vitest.config.ts)，低于阈值即失败。

### 协议互转端到端测试

```bash
GOFLAGS=-tags=devui LLMIO_DISCOVERY_AUTO=false python3 e2e/run_matrix.py --upstream stub
```

脚本内部执行 `go build`，上面的 `GOFLAGS` 让它无需 `dist` 即可在本机启动独立实例（`7200`）和桩上游（`7199`）。运行前清除指向实际库的 `LLMIO_DB_PATH` 等生产配置，脚本会重建 `e2e/.run/work-stub`。覆盖：

- 直连与双向互转。
- 流式与非流式。
- 工具调用、图片、多轮工具结果。
- 参数搬移、记账与拒绝。
- 候选池的直连优先与权重行为。
- 上游 400 后换家。

本地桩不需要外部凭据。核对末尾的通过数、总数和跳过数（如 `24/24 通过`），跳过不算通过。

真实上游小矩阵：

```bash
GOFLAGS=-tags=devui LLMIO_DISCOVERY_AUTO=false python3 e2e/run_matrix.py --upstream opencode
```

仅在获准访问真实上游并消耗额度时运行。密钥文件 `e2e/.run/opencode.key` 不得提交。

### 其他验收脚本

| 脚本 | 内容 |
|---|---|
| `e2e/check_compression.py` | 直接打开库文件，核对压缩形态与 `auto_vacuum` 是否真正落盘。 |
| `e2e/check_vacuum.py` | 复制库、删行制造空洞、执行重整，统计期间写入失败与最长等待。`--leave` 保留未重整的实例供手动测试。 |
| `e2e/backup_check.py` | 备用关联降级：主池失败后备用接管、主池健康时备用零请求、主备全部失败时的错误归因。 |
| `e2e/selfheal_check.py` | 参数自愈的正向与负向用例。 |

使用仓库外的测试库副本和独立工作目录，不要指向生产库。`check_vacuum.py` 的路径保护只覆盖特定目录，不替代人工核对 `--db` 和 `--workdir`。测试正式页面时先构建 `webui/dist`。

## 持续集成

本地 `make ci` 执行完整源码检查，结果索引在 `.artifacts/checks.jsonl`。[test.yml](../.github/workflows/test.yml) 在 push 与 PR 时并行运行 `web-tests` 与 `test`，覆盖：

- `make check-workflows` 工作流检查和 `make test-tools` 工具回归测试。
- 前端 lint。
- 前端单测与覆盖率门禁。
- 前端构建。
- `gofmt` 检查。
- `go vet`。
- Go 全仓测试与覆盖率门禁。
- 单二进制构建自检。

其他工作流：

- `cicd.yml`：镜像构建与发布。
- `releaser.yml`：发布包。
- `auth-helpers.yml`：独立发布授权助手。

## 新增上游类型

1. 在 `providers/` 实现 `Provider` 接口：
   - `BuildReq`：构造上游请求。
   - `Models`：拉取模型列表。
2. 在 `providers/provider.go` 的 `New` 工厂中注册。
3. 在 `consts/consts.go` 增加类型常量。
4. 在 `service/before.go` 增加请求解析器，提取模型名、能力与会话信息。
5. 在前端提供商表单与模型中增加该类型。
6. 补充单元测试与协议互转矩阵用例。

在 `service/bridge.go` 分别核对 `ServableTypes`（公开目录）、`inferenceTypes`（实际派发）和 `TranslatorFor`（协议互转），避免把只共享目录的类型当成可互转的类型。

## 新增管理接口

1. 在 `handler/` 添加处理函数。
2. 在 `main.go` 的 `/api` 组注册路由。
3. 在 `webui/src/lib/api.ts` 添加前端调用。
4. 补充处理函数测试与前端页面测试。
5. 如涉及新配置项，在[配置说明](Configuration.md)中加入键与默认值。

## 数据库变更

- 实体定义在 `models/`。变更前先读 [SQLite 启动与结构检查](../docs/db-schema.md)。启动时初始化空库、迁移支持的旧库，拒绝未知结构或未来版本。用副本验证[升级与重启](Deployment.md#升级前确认隐私保护已移除)。
- 新增大表或索引时，先在真实规模的库副本上测量，再提交。

## 提交规范

使用 Conventional Commits：

```text
feat(webui): add quota card
fix(stats): avoid full table scan
docs(protocol): describe max_tokens default
```

要求：

- 一个提交只解决一个问题。
- 提交前确认没有密钥、Token 或请求正文进入版本库。
- 前端改动至少通过 `bun run build` 或 `bun run preview` 验证。
- 后端改动通过 `go test -tags=devui ./...`。影响范围不明时执行 `make ci`。
- 暂存前先用 `make check-plan` 只读预览，`make check-affected` 可按工作区改动执行检查，不能替代正式检查。只暂存本次要提交的改动，核对 `git diff --cached` 后运行 `make commit-check`，只提交检查过的暂存树。提交、推送、发布分别授权。
- 从 `origin/main` 创建工作分支，向本 Fork 的 `main` 提 PR，等待 `test` 和 `web-tests` 通过。正式发布前另需 `main` 的 push 检查和完整 `make ci`，不能复用增量检查。
- PR 描述包含背景、变更点、验证命令与前端截图（如有界面变化）。
