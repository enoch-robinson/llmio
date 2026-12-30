# Fork 维护流程

`origin` 是 `enoch-robinson/llmio`，`upstream` 是 `atopos31/llmio`。只长期保留两条分支：`main` 用于产品集成与发布，`master` 只快进镜像上游。两者都禁止强推和删除。版本使用 Git 标签，不创建 `release/*` 或临时构建分支。

## 日常开发与合并

1. 先执行 `git status --short --branch`，有未处理改动时停下核对。执行 `git fetch origin --no-tags`，再用 `git switch --no-track -c <类型>/<主题> origin/main` 创建分支。不要直接在 `main` 开发或推送。
2. 新功能用 `feat/*`，修复用 `fix/*`，重构用 `refactor/*`，依赖、文档和工具链用 `chore/*`，上游集成用 `sync/*`，紧急生产修复用 `hotfix/*`。紧急分支本身不豁免检查。
3. 完成回归测试和必要的独立审查，核对暂存差异，按[本地检查](commit-check.md)执行 `make commit-check`。按授权提交并用 `git push -u origin HEAD` 推送工作分支。PR 明确指定 `--repo enoch-robinson/llmio --base main`，避免误投上游。
4. `main` 的保护要求 PR，人工批准数为 0。合并前分支须跟上最新 `main`，且 GitHub Actions 的 `test`、`web-tests` 两项检查均须成功。更新分支后重新检查。优先用合并提交保留工作分支历史。合并后等待 `main` 的 `test.yml` push 检查，发布另需明确授权。
5. 清理前重新获取远端状态，确认没有开放 PR 且 `git merge-base --is-ancestor origin/<工作分支> origin/main` 成功。本地有未推送提交时先核对。无法证明已合入时保留分支，不强删。

GitHub 保留管理员绕过能力，不自动判断是否紧急。管理员日常同样走 PR；仅在紧急情况另获明确授权后才可绕过，并记录原因、提交 SHA、跳过的检查和补验结果。绕过不授权改写历史或跳过发布门禁。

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

`v0.10.4-enoch.12` 是最后一个沿用上游版本号的正式版。下一个正式版为 `v1.0.0`。此后按 SemVer 独立编号，以上一个本仓库正式应用 Release 为基准，不按本地最高标签或上游版本推算。同步上游只记录来源，不自动发版。保留历史标签、Release 和镜像，不再创建 `-enoch.N` 标签。授权助手 `auth-vX.Y.Z` 单独计版。

按本次全部变更中影响最大的一级递增，低位归零：

| 变更 | 从 `v1.0.0` 升级示例 |
|---|---|
| 主版本：现有客户端、配置或数据无法按原契约继续使用 | `v2.0.0` |
| 次版本：新增向后兼容的功能或宣布弃用公开能力 | `v1.1.0` |
| 修订版本：兼容的缺陷修复或性能改进 | `v1.0.1` |

正式标签为 `vX.Y.Z`；候选版为 `vX.Y.Z-rc.N`，例如 `v1.1.0-rc.1`，同一目标版本从 1 递增。主版本从 1 开始，各段不得有前导零。候选版标记为 GitHub 预发布，不更新镜像 `latest`。转正时另建正式标签，不移动候选标签。

发版前核对本仓库 Release、本地及 `origin` 同名标签；如有冲突，先查明来源，不覆盖或强推。发布说明列出不兼容变化、升级步骤和回滚限制。

## 独立发布授权助手

助手版本和六个文件的 SHA256 固定在 `handler/auth-helpers.sha256`，与应用版本独立。首次切换到精简镜像或更新助手时，先用 `go.mod` 指定的 Go 版本在干净目录构建并核对清单。升级时首行换成未使用的 `# auth-vX.Y.Z`，之后是 `sha256sum` 输出；不要修改旧标签或替换旧附件。更新示例（在仓库根目录执行，先审查输出再更新清单）：

```bash
out=$(mktemp -d)
GOTOOLCHAIN="go$(awk '$1 == "go" {print $2}' go.mod)" sh scripts/build-auth-helpers.sh "$out" &&
  (cd "$out" && export LC_ALL=C && sha256sum llmio-auth-*)
```

在清单随源码推送、`main` 的 push 测试通过且获准发布助手之后，运行 `gh workflow run auth-helpers.yml -R enoch-robinson/llmio --ref main`。工作流重新构建并对照清单，生成独立的 GitHub 预发布版本，不更新应用的 Latest Release，也不触发 `v*.*.*` 工作流。保留旧版本供已部署网关使用。助手未变时直接复用，不必重复发布。

## 发布 GHCR 镜像

只使用 `main` 的固定工作流。先确认 `main` 顶端的 `test.yml` **push** 运行成功，PR 检查不能替代。在干净的同一提交上运行完整 `make ci`，不能复用增量检查。发布前再次确认远端 `main` 未前进，否则按新提交重新核验。

发布前会从公开下载地址校验固定版本的全部助手，缺失或摘要不符会阻止推送。镜像使用 BuildKit 的 OCI Zstd 输出（级别 19）；发布时两种架构的主程序层都必须是 Zstd 才能更新 `latest`。请先确认目标运行时和镜像代理支持 Zstd；不支持时保留上一份 gzip 镜像摘要。手动操作二选一：

```bash
# 仅构建，不推送镜像
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=false
# 明确获准发布时才运行：推送 sha-<提交前12位> 并更新 latest
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=true
```

三个发布工作流都先运行只读的 `release-preflight.yml`，核对仓库、来源、当前 `main` 和同一提交的 push 检查。手动重跑 GitHub Release 时选择原版本标签，而非分支；该标签仍须指向当前 `main`。正式发版时在通过测试的 `main` 顶端创建并单独推送新标签（见[应用版本规则](#应用版本规则)），同时触发独立的 GitHub Release 流程。镜像保留版本标签和去掉 `v` 的别名。仅正式版本标签和手动正式发布更新 `latest`。不要移动旧标签或批量推送本地标签。

推送后工作流核对 Linux amd64、arm64 的架构、源码提交和版本，再按摘要提升同一镜像索引，并比对 `latest`。检查运行摘要，记录部署所用的 `ghcr.io/enoch-robinson/llmio@sha256:…`，回滚时直接使用上一份已验证的摘要。仅看到候选标签不代表发布成功。
