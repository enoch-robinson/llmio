# Fork 维护流程

`origin` 是 `enoch-robinson/llmio`，`upstream` 是 `atopos31/llmio`。从默认分支 `main` 切出 `feat/*`、`fix/*` 或 `sync/*`，完成后合回 `main`。确认没有开放 PR、分支尖端已被 `main` 包含再删除。不要强推长期分支。版本使用 Git 标签，不保留 `release/*` 分支。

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

同步镜像不会更新产品。要引入上游变更，从最新 `origin/main` 创建 `sync/<版本或日期>`，合并 `origin/master`，核对定制功能、鉴权、数据库迁移和发布工作流，测试后向本仓库 `main` 提 PR。

## 发布 GHCR 镜像

只使用 `main` 的固定工作流。先确认 `main` 顶端的 `test.yml` **push** 运行成功，PR 检查不能替代。手动操作二选一：

```bash
# 仅构建，不推送镜像
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=false
# 明确获准发布时才运行：推送 sha-<提交前12位> 并更新 latest
gh workflow run cicd.yml -R enoch-robinson/llmio --ref main -f publish=true
```

正式发版时在通过测试的 `main` 顶端创建并单独推送新标签（如 `v0.10.4-enoch.10`），同时触发独立的 GitHub Release 流程。镜像保留版本标签和去掉 `v` 的别名。仅 `vX.Y.Z`、`vX.Y.Z-enoch.N` 和手动正式发布更新 `latest`，预发布版本不更新。不要移动旧标签或批量推送本地标签。

推送后工作流核对 Linux amd64、arm64 的架构、源码提交和版本，再按摘要提升同一镜像索引，并比对 `latest`。检查运行摘要，记录部署所用的 `ghcr.io/enoch-robinson/llmio@sha256:…`，回滚时直接使用上一份已验证的摘要。仅看到候选标签不代表发布成功。
