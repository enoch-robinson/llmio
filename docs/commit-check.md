# 本地提交检查

## 暂存前预览

在仓库根运行 `make check-plan`。它合并列出已暂存、未暂存和未跟踪（不含忽略项）的路径，说明选择范围、原因和预计执行的命令。同一文件有两种状态时分别显示。预览只用 Git、Make 和 Bun，不写索引、不输出文件内容，不做提交检查，也不运行 Go 或测试。**预览不是通过记录。**

Go 包及反向依赖在正式检查时由 `go list` 解析。仅改测试文件时只查所在包；定位不到时转全量。前端列出传给 Vitest 的源码和显式测试，实际关联集由 Vitest 决定。部分暂存时，预览的合并范围不等于提交范围，正式检查仍要求工作区隔离。

准备提交时用 `make check-plan INTENT=commit`。有暂存内容时只按暂存范围分流，并列出需要隔离的工作区输入；没有时以工作区估算，提示先核对并暂存本次文件。无需为了提交先跑一遍同范围的 `make check-affected`。两种预览都可加 `FORMAT=json`，查看 `basis`、`changes`、`scope`、`reasons`、`steps`、`blockers` 和 `next`。预览成功只表示计划生成成功；有阻断项时先解决再执行 `next`，计划中的包范围是说明而非可直接执行的参数。

## 开发中验证

在仓库根执行 `make check-affected`，使用 `check-plan` 列出的已暂存、未暂存和未跟踪范围，直接检查工作区当前内容。部分暂存时读取磁盘版本，不修改索引。普通文档没有受影响测试；受检文档、代码、敏感路径和未知文件沿用下表分流，可能触发 `-race` 和完整 `make ci`。失败返回非零状态。它不做提交凭据检查，也不签发暂存树通过记录。

## 正式检查

按 `make doctor` / `make setup` 准备工具和依赖。只暂存准备提交的文件，检查 `git diff --cached`，在仓库根运行：

```sh
make commit-check
```

成功时输出 `commit-check OK: <暂存树 ID>`。这是本地命令，不安装 Git hook，不暂存、提交或推送。空暂存区、检查出错或检查期间暂存树改变都会失败。差异检查会拦截空白错误、常见凭据文件名和部分密钥格式，不替代人工检查。

凭据检查只看文件名和新增文本行，不解析二进制或编码内容。合成测试值也可能命中；请在测试里用固定前缀和重复字符构造明显的假值，不要将真实凭据写入夹具或日志。找不到 Bun 时，确认 `PATH` 中有 `webui/package.json` 指定的版本。

| 暂存内容 | 本地检查 |
| --- | --- |
| 仅普通 Markdown | 只查暂存差异，不启动 Go 或测试。`.impeccable.md` 是设计测试输入，走全量 |
| `scripts/checked-docs.mjs` 列出的文档（含 Agent 入口和任务地图） | 运行 `bun test scripts/docs.test.mjs`，单改这些文档不需要 Go 或全量构建 |
| 普通 Go 包 | `gofmt -l`、`go vet`、`go test`；使用 `devui` 标签，通过 `go list` 追踪反向依赖和测试导入。仅改测试时 Go 只跑所在包；改动 `*_test.go` 还会检查文档中的具名测试示例 |
| 普通前端 TS/TSX | 增量 lint、TypeScript 增量类型检查、Vitest `related`（含同名测试、映射测试、改动的测试和直接读取源码的 `design-tokens.test.ts`） |
| 普通前后端混合 | 两组都跑 |
| 非文档删除或改名、共享入口、配置、锁文件、既无同名测试也无映射的前端源码、映射测试缺失、其他未知路径 | `make ci` |
| 匹配鉴权、隐私、流式或数据库等敏感路径 | 全量检查；敏感 Go 文件另按受影响包跑 `-race`，删除或无法定位时跑全仓 `-race` |

`webui/src/lib/api.ts` 和 `webui/src/lib/api/` 下的所有文件都是共享入口，即使有同名测试也走全量。`service/routes.go` 处理线路更新事务，与 `service/selfheal.go`、`service/discovery.go` 及三者的同名 `_test.go` 一样，先跑 `-race` 再跑全量。

`scripts/commit-check.mjs` 的 `pageTests` 只按完整相对路径匹配，不按目录推断。例如 `quota-card.tsx` 对应 `quota.test.tsx`，`model-providers/model-provider-form-dialog.tsx` 同时跑页面和表单回归测试。增加映射前核对页面导入和实际交互断言；映射不覆盖高风险规则，也不取代同名测试。

路径和静态依赖不能判断全部影响。涉及动态加载、跨语言契约、运行时资源或未被路径规则识别的高风险逻辑，主动执行全量和相应专项检查。依赖变化先按锁文件准备依赖。选择器本身执行失败会中止；排除环境问题后重新检查，无法确定范围时使用 `make ci`，不要忽略已失败的测试。

## 暂存与复用

- Git 差异来自暂存区，编译器和测试读取工作区。文档测试会读取清单中的所有文档和示例包的 `*_test.go`。除普通 Markdown 外，存在未暂存或未跟踪文件时，文档、代码和全量检查都会在执行前或结束时中止。不要用 `git add .` 或清理他人的文件来绕过；需要部分提交时，在隔离的干净副本中还原同一暂存差异、安装对应依赖并检查，核对 HEAD 与 `git write-tree` 一致。忽略文件中的本地环境和依赖由使用者确认。
- 开发收尾时可直接用 `make commit-check` 做最后一轮验证。同一会话提交前核对 `git rev-parse HEAD`、`git write-tree`、`git status --short` 和依赖、工具、环境均未变，可沿用刚才的通过记录；不确定就重跑。不跨会话缓存整轮成功标记。重复运行利用 Go 测试缓存及 TypeScript 增量缓存。
- 只提交核对过的暂存树。`git commit -a` 和按路径提交可能带入未检查内容。提交、推送和发布分别授权。

`make ci` 在格式、工具和 lint 通过后，并行执行前端覆盖率与「前端构建 → Go vet → Go 覆盖率」。Go 需要嵌入本轮构建的管理台；两路都通过才构建单二进制。`.artifacts/checks.jsonl` 按完成顺序记录各阶段，耗时有重叠，不能相加当作总耗时。

## 恢复检查现场

`make check-status` 或 `make check-status FORMAT=json` 只读最近一轮记录，返回成功须同时满足 `result=passed` 和 `changed` 为空。失败、未完成、输入不符、记录缺失或损坏都不能视作通过。`kind` 区分 `check-affected`、`commit-check` 和 `ci`；只有正式提交检查才会核验暂存树和凭据。工作区没有测试要执行时不生成通过记录。

- 每轮在 `.artifacts/checks/<id>/` 留下 `summary.json`、阶段记录 `checks.jsonl`（有阶段时）和全量 CI 的分项日志。`.artifacts/latest-check.json` 指向最近状态；根目录下的 `.artifacts/checks.jsonl` 保留最近全量检查的汇总。中断后 `running` 只代表没有完成记录；`make check-status` 会列出已经写完的阶段。不要并发运行多个构建，它们共用 `webui/dist`、覆盖率和二进制输出。
- 对比 HEAD、Git 索引、未暂存与未跟踪文件内容、平台、Go/Bun 版本及选定构建变量的摘要。已跟踪的锁文件和检查脚本也在范围内。忽略的依赖安装目录、外部语料内容和完整环境不在范围内。不要凭摘要跨会话跳过验证；这些文件不具备授权或防篡改能力。日志仅留本地，分享前脱敏。

## 工具回归测试

`make test-tools` 要求 [makefile](../makefile) 声明的工具测试全部存在并通过：

- Bun 内置测试器：检查分流与证据、文档、环境诊断、PR 状态、发布计划及产物验收。远端场景使用离线夹具。
- Python 3 标准库 `unittest`：`e2e/test_run_matrix.py` 模拟子进程和 HTTP 请求，不启动服务或运行端到端矩阵。

缺文件或测试失败都会阻断 `make test`、`make test-full`、`make ci` 和 Push / PR 的 `test` 作业。全量检查通过 `test-tools` 运行一次文档测试，本地 `make ci` 将这一步记为 `tools`。正式发布前仍运行 `make ci`。
