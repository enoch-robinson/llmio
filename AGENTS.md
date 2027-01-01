# LLMIO 仓库指南

## 从这里开始

- 开始或恢复任务用 `make status`，读取本地 Git 状态而不联网。开发、同步、清理分支或发布前读[维护流程](docs/fork-maintenance.md)。保留现有改动；获授权后从最新 `origin/main` 建工作分支。`main` 仅集成和发布，`master` 仅快进同步上游。
- 路由、协议、调度、订阅、隐私、存储查[任务地图与定向测试](docs/README.md)；管理台读[前端规则](webui/AGENTS.md)和[页面入口](webui/README.md)。
- 首次环境用 `make doctor`，依赖准备和安全启动见[开发指南](wiki/Development.md)。`make dev` 用开发库，`make preview` 用一次性演示库，`make run` 默认打开实际库。未经授权不操作真实数据或调用付费上游。凭据只放环境变量或未跟踪配置，不写入仓库、日志或回复。对外开放前开启访问控制，生产代理确认 TLS，分享权限后轮换 `TOKEN`。

## 改动与验证

- Go 用 tab、gofmt、UpperCamelCase 导出、lowerCamelCase 局部变量、snake_case JSON 标签；Go 1.26 优先 `new(true)` 等指针语法。显式检查 `err != nil`，用 `fmt.Errorf` 补上下文。可用时运行 gopls 诊断。React 组件及文件用 PascalCase，目录优先 kebab-case。
- 修复先写能复现的回归测试。Go 同目录 `*_test.go`，命名 `Test<Feature>`，路由、限流、供应商切换优先表驱动。增量功能覆盖相关中间件。开发用定向 `go test -tags=devui`，鉴权、隐私、流式补 `-race`，数据库看[结构检查](docs/db-schema.md)。工具用 `make test-tools`，工作流用 `make check-workflows`，影响不明用 `make ci`。
- 工作区先 `make check-plan`，按需 `make check-affected`。准备提交用 `make check-plan INTENT=commit`，核对暂存差异和敏感信息后在根目录执行 `make commit-check`；无需先重复跑工作区全量。失败或恢复用 `make check-status`，勿分享完整日志。只在同一会话且输入、依赖和环境不变时按[复用条件](docs/commit-check.md)复用；历史记录不授予权限。
- `go test ./...` 遇缓存权限不足时，在当前目录用 `GOCACHE=$PWD/.gocache` 重试，结束立即删除本次创建的缓存。

## 对外操作

- 分别确认提交、推送、合并、发布和部署的授权。仅提交核对过的暂存树，不用 `-a` 或路径提交。每次聚焦一个问题，使用 Conventional Commits，关联适用的 Issue 或需求编号。
- PR 仅向 `enoch-robinson/llmio` 的 `main` 分支，写明背景、改动、验证命令与结果，邀请维护者审阅。前端改动做构建或预览冒烟，记录手动步骤并附截图或录屏；同版本不重复。用 `make pr-status` 核对最新 head、审查及 `test`、`web-tests`，管理员也不得擅自绕过。合并后核对 main push CI。
- 定版本、发版或「发布新镜像」先 `make release-plan`，按[版本规则](docs/fork-maintenance.md#应用版本规则)提议并确认范围。默认同步发布标签、正式 Release 和 GHCR 镜像；仅明确要求才单发 SHA 镜像。发布前在干净目标提交重新执行完整 `make ci`，发布后 `make release-verify VERSION=...`。查询均不执行发布。
