# 用 release 分支发布桌面版

合入 `main` 只跑检查。把 `release` 快进到选定的 `main` 提交，才会构建、签名并公开 Release。发布和升级期间 `main` 可以照常合入。

## 发布

```bash
git fetch origin
TARGET=$(git rev-parse origin/main)   # 或 main 上任意一个更早、已全绿的提交
git push origin "$TARGET:refs/heads/release"
```

不要加 `--force`。普通 push 只接受快进，会直接拒绝倒退。远端不能再有 `release/` 开头的分支，否则 Git 会因目录与文件命名冲突拒绝推送 `release`。

推送后，Go workflow 在 `release` 上很快结束，它不选任何检查，只负责触发 Publish desktop release。它先运行一个没有密钥、只有读权限的校验作业，用 `main` 上的 `scripts/release_gate.py` 核对。以下条件都满足，才启动带签名密钥的发布作业：

- 提交仍是 `release` 的最新提交。已被更新的提交替代时正常结束，由新的那次发布。
- 提交在 `main` 上，并且包含上一个已打标签的版本。
- 该提交在 `main` 上的 Go 已通过。`main` 的每次 Go 检查都覆盖上一个全绿提交以来的全部改动，所以后来的文档提交不能替前面没通过的代码放行。
- Web replay 已通过。该提交没有自己的运行时，看它之前最近的一次，并且那之后没有改过 Web replay 覆盖的路径。它在每个分支上都完整运行，所以快进合入时，同一个提交在原分支上已经通过就直接放行，不等 `main` 再跑完。有合并提交时提交号是新的，仍要等 `main` 跑完。该提交在别处有任何一次没通过或没跑完、`main` 那次是重跑、或查询出错时，都不走这条捷径，以 `main` 的结果为准。`main` 上那次已经失败或取消时不放行。
- 检查还在跑就等，最多 15 分钟。失败、取消或查不到运行时拒绝发布。

被拒绝时不会产生标签、Release 或更新提示。在 `main` 上修复或重跑检查，变绿后重跑这次 Publish desktop release 的失败作业。

安卓和 iOS 仍由 `android-v*`、`ios-v*` 标签发布，与 `release` 无关。

## 第一次使用

`release` 不需要预先创建，第一次执行上面的 push 就会建立。`desktop-release` 环境只放行 `main`。发布作业由 `workflow_run` 触发，以默认分支身份运行，因此环境设置不用改。

`workflow_run` 始终读取 `main` 上的 workflow 文件。带来这套规则的提交合入 `main` 后：

- 该提交自己的检查变绿时，新规则已经生效，不会自动发布。
- 合入前已开始的发布作业仍按旧规则核对 `main` 的最新提交，发现已被替代就停止。
- 合入时还没发布的 `main` 提交不会再自动发布，会包含在下一次 `release` 发布里。

所以合入后需要推一次 `release`，新版本才会上线。

## 退回合入即发布

还原 `.github/workflows/publish-release.yml` 的改动并合入 `main`，该提交变绿后会按原规则自动发布。随后删除远端 `release` 分支。已有标签和 Release 不受影响。只想暂停发布时不推 `release` 即可。
