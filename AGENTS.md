# Repository Guidelines

## 按任务定位
- 路由、调度、协议、订阅、隐私与存储：先查[任务地图和定向测试](docs/README.md)。HTTP 注册在 `main.go`，拦截器在 `middleware/`，公共工具在 `common/`，GORM 实体在 `models/`。
- 管理台：读 [前端规则](webui/AGENTS.md) 和[页面入口](webui/README.md)。开发环境与操作手册见 [Wiki](wiki/Home.md)。

## 构建、测试与开发命令
- 首次开发：`make doctor` 检查 go.mod 与 webui/package.json 指定的 Bun；`make setup` 下载依赖。`make dev` 使用专用开发库，`make preview` 用一次性演示库。两者只监听本机。
- `make build` 构建正式二进制。已有 `webui/dist` 才能 `make run`（`go run .`，默认打开实际库）。启动和检查不做 fmt、tidy 或 git add。
- `make check-plan` 只读预览分流，`make check-affected` 不用暂存即可验证工作区，不能替代 `make commit-check`。开发中用 `go test -tags=devui ./handler -run '^TestModelProviderWeight$'` 这类定向命令，不依赖 dist；前端命令见[管理台验证](webui/README.md#验证)。工具与示例用 `make test-tools`，CI/CD 用 `make check-workflows`，两者连同格式检查可用 `make check-fast`。鉴权、隐私、流式改动补定向 `go test -race`，数据库改动查 [SQLite 启动与结构检查](docs/db-schema.md)。
- 普通提交先核对暂存差异和敏感信息，在仓库根执行 `make commit-check`。仅提交检查过的暂存内容，不用 `git commit -a` 或路径参数。检查失败先解决，不能顺带暂存或清理他人的改动。分流、隔离和复用条件见 [本地检查](docs/commit-check.md)。
- 同一会话已通过 `make commit-check` 且 HEAD、暂存树、工作区输入、依赖和环境均未变时，复用结果。鉴权、隐私、流式和数据库仍需上面的专项验证；影响不明时执行 `make ci`。
- Push / PR 由 `test.yml` 跑全量检查。正式发布前必须执行 `make ci`，不复用增量结果。失败看 `.artifacts/checks.jsonl` 指向的当次日志，勿上传凭据或完整敏感日志。
- 使用 `go test ./...` 若遇到权限不足，请在当前目录下设置 `GOCACHE=$PWD/.gocache` 后重试，测试结束立刻删除 `.gocache` 目录。

## 代码风格与命名约定
- Go 代码统一使用 `go fmt` 和 tab 缩进；导出符号使用 UpperCamelCase ，局部变量使用 lowerCamelCase ，JSON 标签使用 snake_case。
- 当前项目使用 Go 1.26；需要创建指针值时优先使用新版 `new(...)` 语法（例如 `new(true)` `new(false)` `new(ioLog)`），不要再引入 `boolPtr` 之类的辅助函数。
- 错误处理遵循 `if err != nil` 模式，返回具备上下文的 `fmt.Errorf` 消息。
- `webui/src/` 中 React 组件采用 PascalCase 文件和组件名，目录建议 kebab-case。

## 测试指南
- Go 测试文件与实现同目录，文件名追加 `_test.go` ，函数命名 `Test<Feature>` 并优先采用表驱动验证路由、限流与供应商切换逻辑。
- 增量功能需补充针对中间件（鉴权、速率限制、流式响应）的覆盖；出现 bug 时先写回归测试再修复。
- 前端界面变更做一次构建或预览冒烟验证，在 PR 中记录手动检查步骤；相同版本提交时不重复。
- 如果可用 `gopls` MCP，每次代码编写完成后运行一次 `gopls` 检查，确保无诊断错误。

## 提交与 PR 指南
- `main` 仅用于集成与发布，不直接开发或推送；`master` 仅快进同步 `upstream/master`。开始开发、同步上游、清理分支或发布前先读 [维护流程](docs/fork-maintenance.md)。从最新 `origin/main` 创建工作分支，通过本仓库 PR 合入 `main`，等待 `test` 与 `web-tests` 成功。管理员也遵守此流程，紧急绕过须另获明确授权。
- 提交、推送和发布分别确认授权。定版本、发版或「发布新镜像」时，先按[应用版本规则](docs/fork-maintenance.md#应用版本规则)提议版本和发布范围，再按[发布流程](docs/fork-maintenance.md#发布-ghcr-镜像)执行。默认方案是版本标签、GitHub Release 和 GHCR 镜像同步发布；仅在用户明确要求时单独发布 SHA 镜像。
- 沿用 Conventional Commits 前缀，如 `feat:` `fix:` `refactor:` ，必要时追加模块范围（例如 `feat(webui): adjust theme`）。
- 每个提交聚焦单一问题，关联 Issue 或需求编号，可使用中文或英文摘要但需明确意图。
- PR 描述应包含背景、主要变更点、验证命令输出（`go test` `bun run build`），前端改动附截图或录屏，并邀请相关维护者审阅。
- 在提交前确认未泄露 API Key、Token 等敏感信息，必要时使用 `.env` 或 Secrets 管理。

## 安全与配置提示
- 供应商凭证放置于环境变量或未纳入版本控制的 `.env` 文件，通过管理后台或迁移脚本写入 `providers` 表。
- 分享访问权限时及时轮换 `TOKEN` ，生产部署通过反向代理时确认 TLS 终端配置正确，并对外暴露端口前启用访问控制。
