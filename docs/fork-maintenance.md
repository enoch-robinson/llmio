# Fork 维护流程

`origin` 是 `enoch-robinson/llmio`，`upstream` 是 `atopos31/llmio`。只长期保留两条分支：`main` 用于产品集成与发布，`master` 只快进镜像上游。两者都禁止强推和删除。版本使用 Git 标签，不创建 `release/*` 或临时构建分支。

## 日常开发与合并

1. 先执行 `git status --short --branch`，有未处理改动时停下核对。执行 `git fetch origin --no-tags`，再用 `git switch --no-track -c <类型>/<主题> origin/main` 创建分支。不要直接在 `main` 开发或推送。
2. 新功能用 `feat/*`，修复用 `fix/*`，重构用 `refactor/*`，依赖、文档和工具链用 `chore/*`，上游集成用 `sync/*`，紧急生产修复用 `hotfix/*`。紧急分支本身不豁免检查。
3. 完成回归测试和必要的独立审查，核对暂存差异，按[本地检查](commit-check.md)执行 `make commit-check`。按授权提交并用 `git push -u origin HEAD` 推送工作分支。PR 明确指定 `--repo enoch-robinson/llmio --base main`，避免误投上游。
4. `main` 的保护要求 PR，人工批准数为 0。合并前分支须跟上最新 `main`，且 GitHub Actions 的 `test`、`web-tests` 两项检查均须成功。更新分支后重新检查。优先用合并提交保留工作分支历史。合并后等待 `main` 的 `test.yml` push 检查，发布另需明确授权。
5. 清理前重新获取远端状态，确认没有开放 PR 且 `git merge-base --is-ancestor origin/<工作分支> origin/main` 成功。本地有未推送提交时先核对。无法证明已合入时保留分支，不强删。

GitHub 保留管理员绕过能力，不自动判断是否紧急。管理员日常同样走 PR；仅在紧急情况另获明确授权后才可绕过，并记录原因、提交 SHA、跳过的检查和补验结果。绕过不授权改写历史或跳过发布门禁。

### 只读核对 PR

`make pr-status` 根据当前分支查本仓库唯一开放 PR，并核对本地 HEAD。`make pr-status PR=20` 直接查询指定 PR，不要求检出其分支。均可加 `FORMAT=json`。仅在最新 `main` 已包含于 head、目标为 `main`、GitHub 确认可合并、审查无阻断和未解决线程、必需的 PR 检查成功且其他检查也通过时返回成功。额外检查是本工具的保守要求，不代表分支保护强制要求。超过 100 条检查或审查线程、数据缺失、查询期间提交变化均不报就绪。

`ready=false` 时命令非零，包括已经合并的 PR。已合并时核对 `mergeSha` 和该提交的 `mainPush.status`；不得再次合并。工具不修改 PR。执行合并仍需授权并用 `--match-head-commit` 锁定已核验的 head SHA，不使用 `--admin`。

## 同步上游

先确认工作区干净，检查新增提交，尤其是工作流及其触发条件。只允许快进镜像，历史分叉时停止核对：

```bash
git fetch origin --no-tags
git fetch upstream master --no-tags
git log --oneline origin/master..upstream/master
git diff origin/master upstream/master -- .github/workflows
git switch master
git merge --ff-only origin/master
git merge-base --is-ancestor master upstream/master &&
  git merge --ff-only upstream/master &&
  git push origin master
git switch main
```

同步镜像不会更新产品。引入上游变更仍须从最新 `origin/main` 创建工作分支，核对定制功能、鉴权、数据库迁移和发布工作流，测试后向本仓库 `main` 提 PR。

- **完整同步**：用 `sync/<版本或日期>` 合并已核实的 `origin/master`。若目标是特定版本且镜像已前进，先核实目标标签对应的提交，只合并目标提交。
- **选择性移植**：用 `sync/<版本>-<主题>`，例如 `sync/v0.10.5-security`。原样移植用 `git cherry-pick -x <SHA>`；解决冲突后也要确认提交正文保留来源。手工适配在提交正文写 `Upstream-Commit: <完整 SHA>`，多个来源逐行列出。PR 记录版本、来源、已移植和跳过的内容、依赖及兼容调整。选择性移植不代表已合并整版，下次同步先核对这些记录。

## 应用版本规则

**1. 查基准。** 以 `enoch-robinson/llmio` 上一个正式应用 GitHub Release 为准，排除草稿、预发布和独立计版的 `auth-vX.Y.Z`。不依据本地最高标签、镜像 `latest` 或上游版本推算。`v0.10.4-enoch.12` 是最后一个沿用上游编号的版本；从 `v1.0.0` 起独立编号，保留历史版本，不再创建 `-enoch.N` 标签。

**2. 定级。** 对比基准标签与待发布的 `origin/main`，覆盖其间全部变更，包括已单独发布 SHA 镜像的提交。按实际兼容性从上到下取首个适用级别，低位归零。仅改文档、测试或内部流程不单独触发应用发版。

| SemVer 级别 | 判定条件 | 假设基准为 `v1.1.0` |
|---|---|---|
| 主版本 Major | 原契约下有效的客户端、配置或数据不再兼容 | `v2.0.0` |
| 小版本（次版本）Minor | 新增向后兼容的功能，或宣布弃用公开能力 | `v1.2.0` |
| 修订版本 Patch | 只有兼容的缺陷修复或性能优化 | `v1.1.1` |

例如，单独修复缓存计量用 Patch；同时新增向后兼容的无 IO 诊断用 Minor。若还改变了原有配置的有效性，先核实旧契约，不能仅凭 `fix:` 或 `feat:` 决定版本。用户说「小版本」时，用具体版本号说明是 Minor 还是 Patch。

**3. 确认范围。** 给出「基准 → 建议版本、定级理由、目标提交、发布产物」。用户说「发布新镜像」时默认提议正式发版；若未明确授权推送该版本标签、创建 GitHub Release 并更新 GHCR `latest`，先确认。只讨论版本、同意规则、合并 PR 或同步上游都不授权发布。

正式标签为 `vX.Y.Z`；候选版为 `vX.Y.Z-rc.N`，例如 `v1.1.0-rc.1`，同一目标版本从 1 递增。主版本从 1 开始，各段不得有前导零。候选版标记为 GitHub 预发布，不更新镜像 `latest`。转正时另建正式标签，不移动候选标签。

发版前核对本仓库 Release、本地及 `origin` 同名标签；如有冲突，先查明来源，不覆盖或强推。发布说明列出不兼容变化、升级步骤和回滚限制。

### 只读发布助手

`make release-plan` 用 `gh` 查询上一个正式应用 Release 与 GitHub 上当前 `main` 的变更、主分支 push CI、当前 `latest`、回滚镜像和候选版本冲突。可用 `VERSION=v1.4.0` 或 `VERSION=v1.4.0-rc.1` 检查指定版本。路径提示仅供审查，版本仍按实际兼容性选择。没有变更时查询可成功，但不建议发布。GitHub 比较结果达到 300 个文件或数据不完整时先人工复核，不能按完整差异处理。

`make release-verify VERSION=v1.3.0` 核对远端标签、发布类型、校验清单及 GitHub 提供的八个附件摘要、同一提交的工作流和镜像别名。双架构证据来自该次 `build-image` 验证步骤，必须从对应任务日志提取唯一的 `DIGEST` 并与当前镜像索引比对；日志过期或无法读取时不报通过，需按摘要直接核验两种架构。这不等同于重新拉取镜像或本地执行归档。最新正式版要求 `latest` 一致，历史正式版不要求；候选版不能占用 `latest`。回滚摘要核对上一正式版双别名，回滚前另查数据兼容性。

两条命令都可加 `FORMAT=json`，只访问本仓库和 GitHub Packages，需要 `gh` 可读取 Actions、Release 和容器包。遇到冲突、缺失或部分失败返回非零，检查 `checks` 和 `recovery`；恢复操作仍按下文单独授权。计划与验收都不会创建标签、重跑工作流、推送或部署。

## 独立发布授权助手

助手版本和六个文件的 SHA256 固定在 `handler/auth-helpers.sha256`，与应用版本独立。首次切换到精简镜像或更新助手时，先用 `go.mod` 指定的 Go 版本在干净目录构建并核对清单。升级时首行换成未使用的 `# auth-vX.Y.Z`，之后是 `sha256sum` 输出；不要修改旧标签或替换旧附件。更新示例（在仓库根目录执行，先审查输出再更新清单）：

```bash
out=$(mktemp -d)
GOTOOLCHAIN="go$(awk '$1 == "go" {print $2}' go.mod)" sh scripts/build-auth-helpers.sh "$out" &&
  (cd "$out" && export LC_ALL=C && sha256sum llmio-auth-*)
```

在清单随源码推送、`main` 的 push 测试通过且获准发布助手之后，运行 `gh workflow run auth-helpers.yml -R enoch-robinson/llmio --ref main`。工作流重新构建并对照清单，生成独立的 GitHub 预发布版本，不更新应用的 Latest Release，也不触发 `v*.*.*` 工作流。保留旧版本供已部署网关使用。助手未变时直接复用，不必重复发布。

## 发布 GHCR 镜像

**发布前**：只使用 `main` 的固定工作流，不创建临时构建分支。确认 `main` 顶端的 `test.yml` **push** 运行成功，PR 检查不能替代。在干净的同一提交上运行完整 `make ci`，不能复用增量检查。发布前再次确认远端 `main` 未前进，否则按新提交重新核验变更范围、版本和授权。

发布前会从公开下载地址校验固定版本的全部助手，缺失或摘要不符会阻止推送。镜像使用 BuildKit 的 OCI Zstd 输出（级别 19）；发布时两种架构的主程序层都必须是 Zstd 才能更新 `latest`。请先确认目标运行时和镜像代理支持 Zstd；不支持时保留上一份 gzip 镜像摘要。

**正式发布（默认）**：按[应用版本规则](#应用版本规则)确认版本和授权后，在已核验的 `main` 提交上创建并单独推送该版本标签。一次标签推送同时触发 [releaser.yml](../.github/workflows/releaser.yml) 和 [cicd.yml](../.github/workflows/cicd.yml)，分别生成 GitHub Release 和版本镜像。不要再手动推送 SHA 镜像覆盖 `latest`。候选版走同一标签流程，但只生成预发布和候选镜像。

**手动操作（例外）**：仅构建，或用户明确只要 SHA 镜像并同意更新 `latest` 时，按需选择一条命令。`publish=true` 不创建应用版本标签或 GitHub Release，镜像内置版本为 `sha-<提交前12位>`，不能报告为正式发版。

```bash
# 仅构建，不推送镜像
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=false
# 仅发布 SHA 镜像并更新 latest
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=true
```

**验收与恢复**：三个发布工作流都先运行只读的 `release-preflight.yml`，核对仓库、来源、当前 `main` 和同一提交的 push 检查。

- 正式版须确认两个工作流均成功、GitHub Release 已正式发布且标签对应目标提交，GHCR 的 `vX.Y.Z`、`X.Y.Z`、`latest` 指向同一镜像索引摘要。候选版核对预发布、候选标签及去掉 `v` 的别名，确认未更新 `latest`。仅发布 SHA 镜像时核对 SHA 标签与 `latest` 的摘要一致。
- 核对 Linux amd64、arm64 的源码提交和版本验证步骤。报告版本、提交、Release 与工作流链接（如适用）、`ghcr.io/enoch-robinson/llmio@sha256:…` 和上一份已验证的回滚摘要。
- 任一环节失败或未确认时，分别报告已发布和未完成的产物。先核对远端状态，不移动旧标签、不批量推送标签。手动重跑 GitHub Release 时选择原版本标签而非分支；该标签仍须指向当前 `main`。
