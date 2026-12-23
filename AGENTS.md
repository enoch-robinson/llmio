# Repository Guidelines

## 项目结构与模块组织
- `main.go` 负责启动 HTTP 服务与路由注册；核心业务拆分在 `service/` `handler/` `middleware/` 与 `providers/` ，对应业务服务、请求处理、拦截器和多模型供应商适配。
- `common/` 汇聚通用工具，`models/` 定义 GORM 实体并连接 `db/llmio.db` SQLite 数据库。
- 前端代码位于 `webui/` ，使用 React + TypeScript + Tailwind + Vite；构建产物输出至 `webui/dist/` 并由 Go 服务托管。
- 运维说明存放在 `docs/`，`balancers/` 封装调度策略；`internal/chatgpt/` 管理订阅账号，`internal/planbridge/` 适配协议。

## 构建、测试与开发命令
- 首次开发：`make doctor` 检查 go.mod、Node 22.12+（22.x）与 webui/package.json 指定的 pnpm；`make setup` 下载依赖。`make dev` 使用专用开发库，`make preview` 用一次性演示库。两者只监听本机。
- `make build` 构建正式二进制。已有 `webui/dist` 才能 `make run`（`go run .`，默认打开实际库）。启动和检查不做 fmt、tidy 或 git add。
- 开发中按范围验证：`go test -tags=devui ./handler -run 'Test名称'` 不依赖 dist；在 `webui/` 用 `pnpm lint:changed`、`pnpm test <文件>`、`pnpm typecheck`。鉴权、隐私、流式改动补定向 `go test -race`，数据库改动查 `docs/db-compat-ci.md`。
- 提交前 `make ci`，包含正式资源、前端 lint 与覆盖率、Go 全仓测试和覆盖率、vet、构建。失败看 `.artifacts/checks.jsonl` 指向的当次日志，勿上传凭据或完整敏感日志。
- 使用 `go test ./...` 若遇到权限不足，请在当前目录下设置 `GOCACHE=$PWD/.gocache` 后重试，测试结束立刻删除 `.gocache` 目录。

## 代码风格与命名约定
- Go 代码统一使用 `go fmt` 和 tab 缩进；导出符号使用 UpperCamelCase ，局部变量使用 lowerCamelCase ，JSON 标签使用 snake_case。
- 当前项目使用 Go 1.26；需要创建指针值时优先使用新版 `new(...)` 语法（例如 `new(true)` `new(false)` `new(ioLog)`），不要再引入 `boolPtr` 之类的辅助函数。
- 错误处理遵循 `if err != nil` 模式，返回具备上下文的 `fmt.Errorf` 消息。
- `webui/src/` 中 React 组件采用 PascalCase 文件和组件名，目录建议 kebab-case；提交前执行 `pnpm run lint` 保持 ESLint + TypeScript 规范。

## 测试指南
- Go 测试文件与实现同目录，文件名追加 `_test.go` ，函数命名 `Test<Feature>` 并优先采用表驱动验证路由、限流与供应商切换逻辑。
- 增量功能需补充针对中间件（鉴权、速率限制、流式响应）的覆盖；出现 bug 时先写回归测试再修复。
- 前端改动至少通过 `pnpm run build` 或 `pnpm run preview` 做冒烟验证，并在 PR 中记录手动检查步骤。
- 如果可用 `gopls` MCP，每次代码编写完成后运行一次 `gopls` 检查，确保无诊断错误。

## 提交与 PR 指南
- 本 Fork 在 `main` 开发，`master` 只快进同步 `upstream/master`。同步上游、清理分支或发布前先读 [维护流程](docs/fork-maintenance.md)。使用 `main` 上的 `cicd.yml`，不要创建临时构建分支。提交、推送和发布分别确认授权。
- 沿用 Conventional Commits 前缀，如 `feat:` `fix:` `refactor:` ，必要时追加模块范围（例如 `feat(webui): adjust theme`）。
- 每个提交聚焦单一问题，关联 Issue 或需求编号，可使用中文或英文摘要但需明确意图。
- PR 描述应包含背景、主要变更点、验证命令输出（`go test` `pnpm run build`），前端改动附截图或录屏，并邀请相关维护者审阅。
- 在提交前确认未泄露 API Key、Token 等敏感信息，必要时使用 `.env` 或 Secrets 管理。

## 安全与配置提示
- 供应商凭证放置于环境变量或未纳入版本控制的 `.env` 文件，通过管理后台或迁移脚本写入 `providers` 表。
- 分享访问权限时及时轮换 `TOKEN` ，生产部署通过反向代理时确认 TLS 终端配置正确，并对外暴露端口前启用访问控制。
