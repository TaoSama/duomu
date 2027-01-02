---
name: duomu-deploy
description: |
  把已推送到 origin/main 的 Duomu 部署上线：构建并发布 Release，按「先分批各台节点（每批 3 台，Router 节点最后）→ 再备站 → 最后主站」的顺序经内置 API 原地升级，核对线上版本、备站同步、静态文件和 Router；退回程序时按「备站 → 主站 → 节点」。
  用户说“部署”“上线”“发版”“升级 hub / 备站 / node”“退回程序”“把 main 推到线上”“让所有电脑跑最新版”，或改动合并后需要让线上生效时，都用这个技能，即使只提到其中一步（只升备站、只升主站、只升某台 node、只做线上核对）。
  纯文档、skill 或 docs/ 站点的改动不需要部署，不用触发。
---

# Duomu 部署上线（节点 + 备站 + 主站）

## GitHub Actions 发布与单命令部署

切换前等现有单队列完成当时的发布与部署。合并代码和本流程后，在 Linux 部署机上准备发布说明定时任务，再开启仓库变量 `DUOMU_CI_RELEASE_ENABLED=true`。此后，合入 `main` 不会自动发版。发版时把 `release` 分支快进到选定的 `main` 提交（`git push origin "$TARGET":refs/heads/release`），它的 Go workflow 通过后，由 Publish desktop release 核对该提交已在 `main` 上检查通过，再串行构建、签名、装包核验并发布。`release` 上的新提交会替代尚未发布的旧提交。同一提交的公开 Release 已有六项完整资产时跳过。若只推了标签、留下草稿或资产不全，仅当该提交仍是 `release` 的最新提交时，重跑原作业才会复用该版本并补齐资产。例如创建请求返回 500 时，先查询现有草稿，再继续上传。CI 启用后停止手工打标签。单队列继续从已发布版本部署。

**先选部署路径**。**首选**第 3.1 节分批脚本 `scripts/deploy_fleet.py`（在主站本机后台按「非 Router 节点每批 3 台 → Router 节点 → 备站 → 主站」经内置 API 原地升级），**备用**第 3.2 节手动顺序，跳过下方 SSH 部署脚本。禁止修改 hub 的 `sshd_config`，严禁读取 hub 的 `journalctl`。下文发布说明定时任务的日志命令仅限独立部署机。

有备站时不用下方 `scripts/deploy.sh`，它会先切主站且不升备站。需要通过 SSH 替换并重启 hub 时，从部署机仓库目录执行。预置 `DUOMU_DEPLOY_SSH`、`DUOMU_DEPLOY_HUB_ADDR` 和 `DUOMU_DEPLOY_URL`。SSH 别名用现有本机配置，地址和凭证走本地配置或授权的凭证存储。临时覆盖可传 `--ssh`、`--hub-addr`、`--url`。

```sh
sh scripts/deploy.sh "$V"
```

部署机直连 GitHub 下载 Release 资产（`gh release download`）缓慢、卡顿或以退出码 20 失败时，从本地 `CLAUDE.local.md` 读取该部署机已验证的代理配置，以环境变量前缀显式走代理重试：

```sh
HTTP_PROXY="$DEPLOY_PROXY" HTTPS_PROXY="$DEPLOY_PROXY" NO_PROXY="${NO_PROXY:-127.0.0.1,localhost}" sh scripts/deploy.sh "$V"
```

（`scripts/deploy-hub.sh` 调用 hub 回环 API 已固定带 `--noproxy '*'`，上述代理仅作用于部署机本机的 `git` / `gh` 拉取。）

追加 `--dry-run` 可核对待部署版本、全机在线、hub 可执行文件和 Router 空闲（`idle` 或 `done`）。正常部署固定使用该版本，校验来源提交、下载摘要和已安装版本。hub 的锁覆盖整个过程，Router 等待上限 10 分钟，hub 正常只重启一次，Router 节点最后处理。若 hub 启动核验失败，脚本恢复旧二进制后返回非零。

- 退出 0 时记录版本、hub PID 和核对结果。
- 退出 10 时检查是否已有部署或 Router 正忙。
- 退出 20 时核对网络、Release 发现及节点重连。确认状态后重跑同一命令。
- 退出 30 时核对版本与降级门禁、摘要、构建元数据、hub 启动和静态资源。若已恢复旧二进制，先排查启动故障。

### Linux 部署机发布说明定时任务

CI 发布页先展示现有安装说明。Duomu 的定时入口用于向 Router 或 worker 投递文本。这里沿用用户级 systemd oneshot，每次直接运行核对脚本，并补查机器离线期间的发布。

以本机实际路径填写 `~/.config/duomu/release-notes.env`。服务不会加载交互 shell。以下值为配置示例。

```ini
DUOMU_RELEASE_CHECKOUT=/absolute/path/to/duomu
PATH=/absolute/path/to/node/bin:/absolute/path/to/gh/bin:/absolute/path/to/claude-and-duomu/bin:/usr/bin:/bin
```

SSH、代理和 Claude 沿用本机已验证的配置。需要代理时在该文件设置 HTTP(S)_PROXY 和 NO_PROXY。需要指定已登录 Claude 的配置目录时设置 CLAUDE_CONFIG_DIR。服务使用现有 gh 与 Claude 登录。确保 PATH 上的 Duomu 含 `say --client-id`，并沿用设备配对目录或通过 DUOMU_HOME 指向它。不要把令牌写入环境文件。补写失败经该节点的已配对 CLI 投递到主对话，重试会用同一个消息 ID。安装以下两个用户级 unit。

```sh
install -d "$HOME/.config/systemd/user"
install -m 644 scripts/release-systemd/duomu-release-notes.* "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable --now duomu-release-notes.timer
```

每五分钟检查新 Release，按实际发布区间生成中英文并核对行为、平台与禁词，通过才写回。若收到失败事件，查看该部署机的 `journalctl --user -u duomu-release-notes` 和用户状态目录的 `rejected.json`，保留原安装说明直至人工核对。

回退时关闭仓库变量并停用上述 timer，等正在发布的作业结束，核对已有 tag 与 Release，再按下文恢复本地签名发布。


从仓库根目录的 `CLAUDE.local.md` 准备本次部署所需的配置。该文件受 Git 忽略，新 clone 和临时构建目录中通常没有。worktree 中可查看主工作区的本地配置。当前执行机缺少配置时，从有权访问的配置来源准备所需字段。

| 变量或配置 | 用途 |
| --- | --- |
| `URL` | hub 的公网访问地址 |
| `HUB_HOST`、`HUB_PORT`、`HUB_USER` | hub 的 SSH 地址、端口和登录用户 |
| `HUB_VAULT`、`HUB_ITEM` | 保存 SSH 字段的 1Password 保险库和条目 |
| `HUB_ADDR`、`HUB_ARGS` | hub 本机监听地址及当前部署需要的启动参数 |
| `HUB_SSH`、`HUB_TOKEN_FILE`、`HUB_EXEC` | hub SSH 别名（可替代 `HUB_HOST`/`HUB_PORT`/`HUB_USER`）、主令牌路径、独立服务用户提权命令（如 `sudo -n ... bash -s`） |
| `RELAY_SSH` | 直连 hub 超时时，用于 SSH 中转（`ProxyCommand`）的可达中转机 SSH 别名 |
| `STANDBY_URL`、`STANDBY_TOKEN_FILE`、`STANDBY_SSH`、`STANDBY_SERVICE_SCOPE` | 备站地址（也可从 hub `/api/ha/status` 取在用备站 `.url`）、令牌文件（与 hub 相同时可共用）、SSH 别名及 systemd 级别（`system` 或 `user`） |
| `DUOMU_DARWIN_CODESIGN_OP_VAULT`、`DUOMU_DARWIN_CODESIGN_OP_ITEM` | 保存 macOS 代码签名 `.p12` 与口令的 1Password 保险库和条目（也可改用 `DUOMU_DARWIN_CODESIGN_P12` 和 `DUOMU_DARWIN_CODESIGN_P12_PASSWORD_FILE`） |
| node 清单、执行机和目标 node 的网络配置 | 升级目标、Git 与 GitHub Release 的访问方式 |
| `DEPLOY_PROXY`（本地配置） | 部署机直连 GitHub Release 下载缓慢时传给 `HTTP_PROXY`/`HTTPS_PROXY` 的代理地址 |

公开示例使用变量和占位符。实际主机、账号、代理地址和凭证留在本地配置或授权的凭证存储中。以下命令用 Bash 执行。用 `${TARGET}:web/…` 引用 Git 对象，避免 shell 把冒号后的内容解释成变量修饰符。

## 0. 前提

- **只部署 `origin/main` 上已推送的提交**。`git fetch origin && TARGET=$(git rev-parse origin/main)`，本地未推送、未合并的改动不上线。选定 `TARGET` 后，整次部署不再变。
- **部署期间 `main` 照常合入**。升级、回滚或冻结主备切换时，只停住 `release` 分支，不停 `main`；新合入的改动进下一版。
- **同一时间只有一个 agent 部署**。多人同时改代码时，由一个 agent 在大家都推完后统一部署一次。并发部署会反复重启 hub。开始前先查两处：
  - `duomu list` 看有没有别的 worker 正在部署；
  - `gh release list --repo TaoSama/duomu --limit 3` 看最近有没有新发的版本。

  有人在部署，或者刚发了版但线上还没升完，就由发版的人部署到底，你不要再发版或切换 hub。等它完成后，只做第 4 步的核对。你的提交如果不在它发的版本里，就告诉它（`duomu send`），或在报告里写明还需要再部署一次。
- 只改了 `docs/`、`.claude/`、`*.md` 的提交不需要部署。
- **发版前核对开发节点上的 worker**。按第 2 步的认证方式读取 `GET /api/super`，用 `.workers[].machine` 对照本地配置里的开发节点，必要时在节点上用 `herdr agent list` 复核。还有 worker 在跑或状态无法确认时，先告知相关人员再发版。

## 1. 构建与发布 Release

node 的 `/api/update` 从 GitHub Release 下载二进制（`internal/duomu/updates.go` 的 `selfUpdate`），所以必须先发布 Release，node 才能升级。

如果执行机用 SSH 访问 GitHub 超时，在隔离构建区按本地配置选用可用的 HTTPS 远端和网络出口。分别检查 Git 拉取、推标签和 GitHub CLI 的连通性。

### 1.1 两条构建 lane（并行开工，Go 全量由 CI 承接）

- **Lane A 验证 lane（Linux 执行机，`/tmp` 全新 clone）**：目标提交的 GitHub Go CI 成功是唯一 Go 全量门禁；本地只做可编译、vet 和需要的受影响包增量检查，不再重复跑全量 `go test`。
- **Lane B 签名 lane（macOS）**：只做 `go build ./...` 可编译确认、四平台构建与 codesign/DR 校验，**不跑 `go test`**。Mac 的 `/private/var` 符号链接、CJK 临时目录长度等环境差异与发布正确性无关，Go 逻辑覆盖以 GitHub Go CI 为准；darwin 专属构建与签名在本 lane 校验。
- 两条 lane 都禁止用 worktree 构建（下面的 vcs 记错教训不变），可以同时开工，互不等待。

Lane A 在 `/tmp` 下用全新 clone：

```bash
WT=/tmp/duomu-deploy-$TARGET
git clone -q . "$WT" && cd "$WT"
git remote set-url origin "$(git -C "$OLDPWD" remote get-url origin)"   # release.sh 要把标签推到 GitHub
git fetch -q origin main && git checkout -q --detach "$TARGET"   # 本地 main 可能落后于 TARGET
```

- **发布门禁改为「GitHub Go CI 通过即可」**：确认 Go workflow 对 `$TARGET` 的运行已完成，且整轮结论为 success。被选中的分片测试、其他包、build/vet、前端检查必须 success，未选中的组件可 skipped。查询不到、仍在运行或失败时等待或修复，不用本地结果替代。

  ```bash
  gh run list --repo TaoSama/duomu --workflow go.yml --branch main --commit "$TARGET" --limit 5 \
    --json headSha,status,conclusion |
    jq -e --arg target "$TARGET" \
      'any(.[]; .headSha == $target and .status == "completed" and .conclusion == "success")'
  ```

- **发布 clone 必须保留完整历史**：更新说明由 `scripts/release-copy.mjs` 从上一个日期 tag 到当前提交的区间生成，浅克隆会把区间截断成只剩 tip 提交（通常是没有 feat/fix 条目的 merge 主题），发出只有安装命令的空说明。`release.sh --publish` 已内置 `git fetch --unshallow` 自愈和 `merge-base --is-ancestor` 区间守卫，失败会中止发布；不要用 `--depth` 克隆发布目录，若手工准备过浅克隆，先 `git fetch --unshallow` 再发布。
- Lane A 本地只跑：

  ```bash
  go build ./...
  go vet ./...
  ```

  需要补跑受影响测试时，把 `PREV_TARGET` 设为上一发布提交，再运行 `sh scripts/check.sh --base "$PREV_TARGET"`。该入口按路径选择测试，并保留全量 build/vet；不再把本地全量门禁作为发布前置。

- Go 测试统一由 `scripts/go_test_shards.py` 执行：`internal/duomu` 分四片，其他包逐包单片并发；首轮失败时只对失败顶层用例自动重跑一次，两轮都失败才算失败，恢复时记录 GitHub warning 或本地 `WARNING`。panic、fatal error、超时、data race、build failure 及无可识别失败用例时不自动重试。同一测试连续两个版本触发重跑，要在报告里挂账并安排修根因。

Lane B 在 macOS 上构建并签名（`release.sh` 会从 1Password 导入隔离临时钥匙串，给 `duomu-darwin-*` 签上固定标识符和叶证书，校验 `-dvv` 与精确 DR 后删除临时钥匙串，再算 `checksums.txt`）。优先复用固定 warm builder 目录，避免每次全新 clone 踩网络波动：

```bash
# Lane B：warm builder（首选）；目录不存在时才全新 clone
MB=${DUOMU_MAC_BUILDER_DIR:-/tmp/duomu-mac-builder}
if [ -d "$MB/.git" ]; then
  git -C "$MB" fetch -q origin main
  git -C "$MB" clean -fdxq                    # 保证工作区与全新 clone 等价
  git -C "$MB" checkout -q --detach "$TARGET"
else
  git clone -q "$(git remote get-url origin)" "$MB"
  git -C "$MB" checkout -q --detach "$TARGET"
fi
cd "$MB"
go build ./...                                # 只确认可编译，不跑 go test

# 版本号 vYYYY.MMDD.N：日期按北京时间，tag 筛选和续号与自动发版共用 helper
git fetch -q origin --tags
V=$(node scripts/release-version.mjs --next)

# 预先导出配置表中的 1Password 凭据变量，或本地 0600 的 .p12 与口令文件变量
DUOMU_DARWIN_CODESIGN_REQUIRED=1 sh scripts/release.sh "$V" --dry
go version -m dist/duomu-linux-amd64 | grep -E 'vcs\.(revision|modified)'
for b in dist/duomu-darwin-amd64 dist/duomu-darwin-arm64; do
  codesign -dvv "$b" 2>&1 | grep -E '^(Identifier|Authority)='
  codesign -dr - "$b" 2>&1
done
```

- `vcs.revision` 必须等于 `$TARGET`，`vcs.modified` 必须是 `false`，`duomu-darwin-amd64` 与 `duomu-darwin-arm64` 的 `codesign -dvv` 与 `-dr -` 必须含固定 `Identifier`、证书 `Authority` 和锁定叶指纹的精确 DR，有一项不符或没有输出就停下。
- 不要在主工作区构建，那里可能有别人未提交的改动。也不要用 worktree 构建，Go 会把提交记错：
  - 在 `.claude/worktrees/` 下的 worktree 里，Go 认不出 worktree 的 `.git` 文件，会往上找到主仓库，把主工作区的 HEAD 记成 `vcs.revision`；
  - 放在 `/tmp` 下的 worktree 则完全不记录提交。
- **发布路由先探直连**：`--publish` 前先无代理探测一次 GitHub API，可达则本次发布默认让 `gh` 直连（Git 推标签仍走已验证路由），不可达回退代理；选择结果必须落日志。代理上传实测 8–16 分钟，直连通常 2–3 分钟。

  ```bash
  if env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY \
      -u http_proxy -u https_proxy -u all_proxy \
      gh api rate_limit --silent; then
    gh() {
      env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY \
        -u http_proxy -u https_proxy -u all_proxy gh "$@"
    }
    export -f gh
    echo "PUBLISH_ROUTE=direct"
  else
    echo "PUBLISH_ROUTE=proxy"
  fi
  ```

- 确认后运行 `sh scripts/release.sh "$V" --publish`。脚本核对当前提交、标签、四平台产物、darwin 代码签名和校验和，再推送标签并把同一批产物上传到 Release（需要 `gh` 已登录，发布阶段不再读取私钥）。
- 资产上传或 Release 创建遇到代理超时、长时间停滞、HTTP 408/5xx 或连接中断，先终止仍在运行的发布命令。写操作报错不代表服务端没生效：先读远端实际状态再动手，**沿用同一版本号恢复，不顺延版本号、不重复创建 Release**。附注标签以 `^{}` 解引用后的提交为准：

  ```bash
  git ls-remote --tags origin "refs/tags/$V" "refs/tags/$V^{}"
  gh release view "$V" --repo TaoSama/duomu --json tagName,isDraft,assets \
    --jq '{tagName, isDraft, assets: [.assets[] | {name, size, state}]}'
  # view 查不到时再用 REST 复核；两条读路径都 404，才能认定 Release 不存在
  gh api "repos/TaoSama/duomu/releases/tags/$V" \
    --jq '{id, tag_name, draft, assets: [.assets[].name]}'
  ```

  按读到的状态分支处理：

  - **已发布且资产齐全**：标签解引用等于 `$TARGET`、`isDraft=false`、六个资产（四个平台二进制、`LICENSE`、`checksums.txt`）全部 `state=uploaded`，不重发，直接做独立下载复验，通过后继续部署。
  - **草稿存在，或已发布但资产不全**：沿用当前 `$V` 续传，不要重跑 `release.sh --publish`——脚本对已存在的 Release 会再次 `gh release create` 并以 422 失败。先确认本地 `dist/` 与 `checksums.txt` 一致、`go version -m` 仍是 `vcs.revision=$TARGET` 且 `vcs.modified=false`、darwin 签名校验不变；`dist/` 已销毁就用同一 `$V` 重新 `--dry` 并完成上述核对。然后只补缺的资产（已存在且大小一致的不重传，确需替换才带 `--clobber`，替换后重新核对校验和），再取消草稿完成发布：

    ```bash
    existing=$(gh release view "$V" --repo TaoSama/duomu --json assets --jq '.assets[].name')
    missing=''
    for f in duomu-darwin-amd64 duomu-darwin-arm64 duomu-linux-amd64 \
             duomu-linux-arm64 LICENSE checksums.txt; do
      printf '%s\n' "$existing" | grep -qx "$f" || missing="$missing dist/$f"
    done
    # $missing 需要按空格分词展开为多个文件参数
    gh release upload "$V" $missing --repo TaoSama/duomu
    gh release edit "$V" --draft=false --repo TaoSama/duomu
    ```

    续传或取消草稿再遇 5xx 时，不重复创建，回到读路径核对实际状态；没到位就幂等重试同一写操作，并保存响应头中的 `X-GitHub-Request-Id`。空响应体的 500 可能是写已生效、只是响应中断，一律以读路径结果为准。
  - **确认 Release 不存在**：`view` 与 REST 都返回 404 时才允许重新创建。标签仍在且指向 `$TARGET` 就用同一 `$V` 重跑发布；标签也缺失时重跑 `release.sh "$V" --publish`，脚本会重推标签再创建。
  - **归属不清就停下**：标签解引用不是 `$TARGET`、Release 属于并发部署，或状态反复查不到时，不动任何远端对象，先核对再继续。

  发布后的独立下载复验可在升级前完成，或与第 3 节节点阶段并行启动，但必须在切主站和第 4 步线上核对前收敛：`gh release download "$V"` 后 `shasum -a 256 -c checksums.txt`，四个二进制逐个 `go version -m` 核对 revision、`vcs.modified=false` 与 GOOS/GOARCH，再用 `gh release view` 断言 `isDraft=false` 且六个资产均 `state=uploaded`，并确认 `gh api repos/TaoSama/duomu/releases/latest --jq .tag_name` 等于 `$V`。校验不通过时停止后续升级并按失败处理，不允许带疑问继续铺开。

  确认故障出在代理上传、执行机又能直连 GitHub API 和资产上传入口时，可只让 `gh` 直连，Git 推标签继续走已验证的路由。这与上面的发布路由探测是同一个包装函数，下面给出故障恢复时的手动等价形式，续传分支在子 shell 里同样走 `gh release upload` / `gh release edit`；只有「确认 Release 不存在」的分支才重跑发布脚本：

    ```bash
    (
      gh() {
        env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY \
          -u http_proxy -u https_proxy -u all_proxy gh "$@"
      }
      export -f gh
      gh api rate_limit --silent &&
        gh release upload "$V" $missing --repo TaoSama/duomu &&
        gh release edit "$V" --draft=false --repo TaoSama/duomu
    )
    ```

- **多余空草稿的清理**只在同时满足以下条件时进行：`isDraft=true`、资产列表为空、标签解引用提交与本次构建记录一致（归属明确）、`/api/version` 与 `/api/state` 中没有任何 hub 或 node 运行该版本。删除用 `gh release delete "$V" --repo TaoSama/duomu --yes`（不带 `--cleanup-tag`，保留附注标签）。删除返回 5xx 时先回读确认，可能已经生效；仍存在就退避重试。持续失败则记录 Release ID 与请求 ID 作为遗留上报，不宣称清理成功，也不顺延版本号。

## 2. 连接 hub（含中转）与升级前预检

hub 启动横幅可能把主令牌写到标准输出。通过服务配置核对生产日志的输出方式，避免启动标准输出进入日志。例如使用 systemd 用户服务时可通过本地 drop-in 设置 `StandardOutput=null`，保留标准错误的诊断日志。用 `systemctl --user show duomu-hub -p StandardOutput -p StandardError` 核对生效值。排查用状态接口，避免把历史启动日志带入会话。

### 2.1 SSH 连接与中转（直连超时）

**SSH（仅需要时）** 从授权的 1Password 条目按字段读取所需值，例如 `op read "op://$HUB_VAULT/$HUB_ITEM/<字段>"`。读取前关闭命令跟踪（`set +x`）。将私钥写到 `mktemp` 创建的临时文件 `$KEY`，确认权限为 `600`，并用 `trap 'rm -f "$KEY"' EXIT` 清理。连接相关变量只用于本次操作。

直连超时或卡在 banner 交换（`Connection timed out during banner exchange`）时，经可达中转机 `$RELAY_SSH` 以 `ProxyCommand="ssh ... -W %h:%p $RELAY_SSH"` 复用同一 `ControlPath`（内层禁复用防止挂在半开连接；中转机只转发加密流，**不要把私钥或主令牌复制到中转机**）。`hub()` 把整段命令交给提权后的 `bash -s`，避免提权只作用于首条命令：

```bash
# 在部署机执行；用临时私钥时改 SSH_TARGET=(-i "$KEY" -p "$HUB_PORT" "$HUB_USER@$HUB_HOST")；独立服务用户改 HUB_EXEC=(sudo -n env HOME=/root XDG_RUNTIME_DIR=/run/user/0 bash -s)
SSH_OPTS=(-o BatchMode=yes -o ServerAliveInterval=10 -o ServerAliveCountMax=6 -o ControlMaster=auto -o "ControlPath=/tmp/duomu-hub-%C" -o ControlPersist=2h)
SSH_TARGET=("$HUB_SSH"); HUB_EXEC=(bash -s)
hub_up() {
  local r="-o BatchMode=yes -o ConnectTimeout=15 -o ControlMaster=no -o ControlPath=none"
  ssh -n "${SSH_OPTS[@]}" -O check "${SSH_TARGET[@]}" 2>/dev/null && return 0
  for _ in 1 2 3 4; do
    timeout 12 ssh -n -fN -o ConnectTimeout=8 -o ControlMaster=yes "${SSH_OPTS[@]}" "${SSH_TARGET[@]}" >/dev/null 2>&1 && ssh -n "${SSH_OPTS[@]}" -O check "${SSH_TARGET[@]}" 2>/dev/null && return 0
    if [ -n "${RELAY_SSH:-}" ]; then timeout 35 ssh -n -fN -o ConnectTimeout=20 -o ControlMaster=yes "${SSH_OPTS[@]}" -o ProxyCommand="ssh $r -W %h:%p $RELAY_SSH" "${SSH_TARGET[@]}" >/dev/null 2>&1 && ssh -n "${SSH_OPTS[@]}" -O check "${SSH_TARGET[@]}" 2>/dev/null && return 0; fi
    sleep 2
  done
  echo "cannot reach hub" >&2; return 1
}
hub() { hub_up && printf '%s\n' "$*" | ssh "${SSH_OPTS[@]}" "${SSH_TARGET[@]}" "${HUB_EXEC[@]}"; }
# api <路径> [方法]：在 hub 本机回环调用 API，GET 15s、POST 330s，令牌经 stdin 传入且先检可读非空
api() {
  local t=15 tok="${HUB_TOKEN_FILE:-\$HOME/.duomu/token}"; [ "${2:-}" = POST ] && t=330
  hub "set -euo pipefail; val=\$(cat \"$tok\"); [ -n \"\$val\" ]; printf 'Authorization: Bearer %s\n' \"\$val\" | curl --noproxy '*' -sS --max-time $t -H @- ${2:+-X $2} 'http://$HUB_ADDR$1'"
}
```

### 2.2 升级与退回顺序、升级前预检
- Resolve the Router host from `/api/super` at preflight and name it explicitly in the deployment plan. If it is a remote node being upgraded, put it in the final node batch by itself, including with `--hubs-first`. Use the final preflight to refresh the plan. If the Router moves between node batches, stop and rerun preflight before continuing.
- **升级顺序**：`预检与备份 → 非 Router 节点 → Router 节点 → 备站 → 主站 → 线上核对`（上游任一步未确认前不推进下游）。**退回程序的顺序**：`备站 → 主站 → 节点`（详见第 3.3 节）。
- **主备同步协议变了的版本，升级顺序改为 `备站 → 主站 → 非 Router 节点 → Router 节点`**。发布后、动手前在仓库里检查（`$OLD_V` 取线上版本，主站和备站不同就各查一次）：
  ```bash
  ( set -euo pipefail; W=$(mktemp -d); trap 'rm -rf -- "$W"' EXIT
  P=(internal/duomu/ha.go 'internal/duomu/ha_*.go' internal/duomu/kb_ha.go internal/snapdelta ':!*_test.go')
  ha_wire() { git grep -hoE '"X-Duomu-(HA|Outage)[A-Za-z-]*"|"/api/ha/[a-z/-]+|peer\("[A-Z]+ [^,]*|json:"[a-z_]+|"[a-z_]+": |(Version|Format|Capability) += "[^"]*"' "$1" -- "${P[@]}" | sort -u; }
  for v in "$OLD_V" "$V"; do git fetch -q origin "refs/tags/${v}:refs/tags/${v}" || { echo "取不到标签 ${v}，没有比较" >&2; exit 1; }; done
  ha_wire "$OLD_V" > "$W/old"; ha_wire "$V" > "$W/new"
  diff "$W/old" "$W/new" || [ $? = 1 ]   # 接口、请求头、字段、格式号
  git diff --stat "$OLD_V" "$V" -- "${P[@]}"; echo "比较完成" )
  ```
  - 没看到最后的「比较完成」就是没查成，先解决报错再查，不能当成没变。
  - `diff` 有输出就是变了，两条都没有就是没变。只有 `git diff` 有输出时读这些改动：影响主备之间的请求、快照的内容或编码、主站启动时向备站确认的，也算变了，拿不准按变了处理。
  - 变了时照第 3.1 节运行，`FLEET_EXTRA` 里加 `--hubs-first`（预检和正式执行都加）。脚本全部下好后先换备站，换好才换主站，节点都连回、会话都在，再分批换节点。**备站换好、主站没换成时会停下，备站留在新版，主站和节点仍是旧版；主站换好后有节点没连回或少了会话，也停下，两站已是新版，节点不动。查明原因后原样重跑，已换好的会跳过；要退回按第 3.3 节。** 脚本不可用时先做第 2.3 节，再按第 3.2 节的 2 → 3 → 1 手动升；备站双端验收没通过，不要升级或重启主站。
- **升级前预检**（在部署机执行；只有 SSH 替换主站路径检查 systemd、MainPID 和启动参数）：
```bash
api '/api/version?refresh=1'   # latest 应为 $V，所有在线机器版本 <= $V
api /api/state | jq '.machines[] | {id, name, version, online, local}'
api /api/super | jq '{queued, queued_router, router: .router | {alive, status, pane_id, machine, handover, dreaming}}'
api /api/ha/status | jq '{role, active_warm_id, warm: [(.warm_standbys // [])[] | {id, url, reachable, synced, last_sync_at}]}'
hub 'systemctl --user show duomu-hub -p MainPID; ~/.local/bin/duomu version; uname -m; systemctl --user cat duomu-hub | grep ExecStart'
```

- 记下 MainPID（仅 SSH 替换路径）、当前版本 `$OLD_V`、Router 的 `pane_id` 和 `machine`；并在主站与备站各留存当前旧程序 `$OLD_BIN`、官方 SHA-256 `$OLD_SHA` 与运行路径 `$BIN`（如 `readlink -e /proc/<pid>/exe`）供退回使用。
- Pre-upgrade backup depends on whether the release changes the database (`git diff "$OLD_V".."$V" -- internal/duomu/` for `CREATE`/`ALTER`/`DROP TABLE`, `migrate*`, or `kbSchemaVersion`):
  - **No database change**: take a verified local online SQLite backup on the primary (`herd.db.pre-upgrade` with `PRAGMA integrity_check == ok`; `deploy_fleet.py` does this automatically when `--database` is passed without `--cold-backup`). An off-site cold backup is not required.
  - **Database change**: pass `--cold-backup` in `FLEET_EXTRA` (or on the manual path, wait up to 180s for KB writes to settle—KB disabled or status `on`, zero pending ingestion/generation, generation state `ready` or `unbound`—then call `api /api/ha/cold/snapshot POST` and require `ok:true`). If the wait expires or cold backup is unavailable, stop and report. Verify any separately required KB recovery copy independently.
  - Use `--backup-done` only when the required backup for this run (local for no DB change, built-in cold backup for a DB change) is already verified.
- 切换门禁分两级（**仅用于第 3.2 节手动路径**；首选脚本默认等 Router 存活且空闲 `idle`/`done`，由脚本自动把关），先存档 `/api/super` 快照再判定：
  - **硬阻塞（命中就等）**：`queued_router > 0`、`handover == true`、`dreaming == true`。这三种状态下重启会丢队列或打断交接/做梦，必须等清零。
  - **允许放行**：`queued_router == 0` 且无 handover/dreaming 时，即使 Router `status == "working"` 也可切换。重启只打断当前轮次，Router 的 transient 重试会重新投递，pane 短暂 exited 后自动恢复；历史上 working 中重启未产生确认危害。该放宽的前提是快照留痕，报告里要写明切换瞬间的 status。
  - 切换前再读一次快照做最终预检：两次快照之间出现任一硬阻塞条件就回到等待，条件仍满足才执行切换。

### 2.3 所有机器先下好、校验过，再开始换

全部节点、备站和主站都备好 `$V` 之前，一台也不换（只单升某台时，只备那一台）。第 3.1 节的脚本自己会这样做；走第 3.2 节时先运行下面这段，它只下载、校验并试跑，不切换：

```bash
prep=$(mktemp -d)
api /api/version | jq -r --arg v "$V" '.machines[] | select(.version != $v) | if .local then "tag=\($v)" else "machine=\(.id | @uri)&tag=\($v)" end' > "$prep/todo"
while IFS= read -r q; do api "/api/update/stage?$q" POST > "$prep/$q.json" & done < "$prep/todo"; wait
while IFS= read -r q; do jq -e '.ok == true' "$prep/$q.json" >/dev/null || { echo "未备好：$q"; cat "$prep/$q.json"; }; done < "$prep/todo"
```

- 备站用第 3.2 节第 2 步的命令，只把末尾的 `/api/update?tag=` 换成 `/api/update/stage?tag=`，返回 `"ok":true` 才算备好。
- 超时或 502 时程序没有换，重跑同一段即可，`v2026.1231.3` 起会接着下。404 说明那台不支持预下载，轮到它时直接调 `/api/update`，会下载后在原进程内 `exec`。

**下载慢或下不动时，在本机从源码编包**。只适用于 Linux（macOS 的正式包带签名，要从别的机器取）。在 Linux 机器上从仓库目录执行：

```bash
ASSET=duomu-linux-amd64   # 按目标机的 uname -m 选
git fetch -q origin --tags; B=$(mktemp -d); git clone -q --no-checkout . "$B/src"
( set -e; cd "$B/src"; git checkout -q --detach "$V"
  GOTOOLCHAIN="go$(awk '/^go /{print $2}' go.mod)" sh scripts/release.sh "$V" --dry )
gh release download "$V" --repo TaoSama/duomu -p checksums.txt -D "$B"
( cd "$B/src/dist" && grep "  $ASSET\$" "$B/checksums.txt" | sha256sum -c - )   # 必须 OK
```

把 `$B/src/dist/$ASSET` 按 `docs/runbook/fleet-upgrade.md` 步骤 2 的命令放进目标机数据目录的 `incoming/`，再重跑预下载或脚本。目标机仍要从 GitHub 取 `checksums.txt` 核对，并要已在 `v2026.1231.3` 或更新。用完删掉 `$B`。

## 3. 按顺序升级与程序退回

### 3.1 首选：分批脚本（`scripts/deploy_fleet.py`，主站本机后台）

从部署机仓库根目录将 `scripts/deploy_fleet.py` 传到主站 `0700` 目录后台执行（顺序与退出码见 `docs/runbook/fleet-upgrade.md`）：**令牌只在主站本机读取、不外传，SSH 断线不影响执行**。非 Router 节点默认**每批 3 台**（`--batch-size` 可改），**第一批就是试水，不要先单独升一台**；一批全部在线、版本正确、稳定 10 秒且会话都在才升下一批，有一台不对就停，后续批次、Router 节点、备站与主站均不动（隔离环境推算 7 节点 3+3 分批约 90 秒，非线上实测）。切 Router 节点与主站前**默认等 Router 存活且空闲**（`idle`/`done` 且无队列、交接、做梦，各最多 10 分钟；急切时加 `--ignore-busy-router` 仅跳过“正在工作”）。**不再固定等 90 秒**：正常失败会立刻释放登记，查明原因可马上原样重跑（已升好的跳过，备站同版直接沿用）；**仅脚本被强杀或刚单独升过一台**才需等待，脚本会自动等满（上限 100 秒）。有数据库改动时加 `--cold-backup` 触发在线冷备（否则基于 `--database` 在主站做在线本地备份并校验 `integrity_check`），已有已验备份加 `--backup-done`；先以 `FLEET_EXTRA="--dry-run"` 预检，再设 `FLEET_EXTRA=""` 正式执行。**得到发版授权后不再逐项人工核对，也不等第二次确认**：条件由脚本检查，全过就直接换。**第一台重启之前有一项不过，就停下，一台也不换；开始换之后出错，就停在那一步，已换好的不退回，先看日志里 `STATE:` 那一行和 `/api/version`。**
- 有已同意还没执行完的 `/ai` 动作、草稿在写、消息在发，或 `/ai` 助手不空闲（查不到状态也算）时会等。第一台重启前、换主助手所在电脑前、换主站前各等一次，每次最多 3 分钟。**到时间还没空就停下（退出码 10），不会直接换。** 本人还没答复的确认单不用等，换完照样能确认。
- 演练等额外检查在别处做时，每项加一个 `--check 名称=文件`，文件写主站上的绝对路径。下载不等这些结果，第一台重启前要全部通过；失败、版本不对、超过 1 小时，或 30 分钟没等到，都停下。结果怎么写见 `docs/runbook/fleet-upgrade.md`。
- 执行下面的命令：

```bash
# 在部署机仓库根目录执行（传参见上文）
( set -euo pipefail
  test -s scripts/deploy_fleet.py; b64=$(base64 < scripts/deploy_fleet.py); [ -n "$b64" ]
  run_dir=".duomu-release-ops/fleet-$V-$(date +%H%M%S)-$$"; echo "run_dir=$run_dir"
  hub "set -euo pipefail; d=\"\$HOME/$run_dir\"; install -d -m 700 \"\$d\"
base64 -d > \"\$d/deploy_fleet.py\" <<'EOF_FLEET'
$b64
EOF_FLEET
htok=\"${HUB_TOKEN_FILE:-\$HOME/.duomu/token}\"; stok=\"${STANDBY_TOKEN_FILE:-\$htok}\"
hval=\$(cat \"\$htok\"); [ -n \"\$hval\" ]; sb=\"${STANDBY_URL:-}\"
[ -n \"\$sb\" ] || sb=\$(printf 'Authorization: Bearer %s\n' \"\$hval\" | curl --noproxy '*' -fsS --max-time 15 -H @- 'http://$HUB_ADDR/api/ha/status' | jq -r '.active_warm_id as \$id | (.warm_standbys // [])[] | select(.id == \$id) | .url // empty')
args=(\"$V\" --hub 'http://$HUB_ADDR' --token-file \"\$htok\" --database \"\$HOME/.duomu/herd.db\" --public-url '$URL' ${FLEET_EXTRA:-})
if [ -n \"\$sb\" ]; then sval=\$(cat \"\$stok\"); [ -n \"\$sval\" ]; args+=(--standby \"\$sb\" --standby-token-file \"\$stok\"); else echo 'no active warm standby; skipping standby upgrade (verify against 2.2 /api/ha/status)' >&2; fi
setsid nohup bash -c 'd=\$1; shift; python3 \"\$d/deploy_fleet.py\" \"\$@\" >\"\$d/log\" 2>&1; echo \$? >\"\$d/rc\"' _ \"\$d\" \"\${args[@]}\" </dev/null >/dev/null 2>&1 &"
  rc=; deadline=$(( $(date +%s) + 5400 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if rc=$(hub "cat \"\$HOME/$run_dir/rc\"" 2>/dev/null) && [ -n "$rc" ]; then break; fi
    hub_up || true; sleep 2
  done
  hub "cat \"\$HOME/$run_dir/log\""
  [ -n "$rc" ] || { echo "still running ($run_dir): keep watching log/rc, do NOT rerun or rollback" >&2; false; }
  [ "$rc" = 0 ] )
```

- 轮询上限 90 分钟（覆盖等外部结果 30 分钟、两次最多 10 分钟的 Router 等待、三次最多 3 分钟的 `/ai` 和消息等待及全量升级）；若 **`rc` 为空**，说明脚本仍在主站运行，先执行上面打印的 `run_dir=…` 那一行，再运行 `hub "cat \"\$HOME/$run_dir/log\"; cat \"\$HOME/$run_dir/rc\" 2>/dev/null || echo still-running"` 跟踪（断线或换终端亦同），**不要重跑或退回**。退出码非 0 先查 `/api/version` 与日志再决定原样重跑或按第 3.3 节退回。

### 3.2 备用：手动按顺序升级（节点 → 备站 → 主站）

仅在分批脚本不可用、单升某台机器或分步排障时使用（均在部署机经 `hub`/`api` 执行；上游未全部确认前不推进下游）。先做完第 2.3 节；主备同步协议变了时，步骤改为 2 → 3 → 1，第 2、3 步不要求节点已完成：

Before each node batch and before switching the standby, recheck the Router host. If it has moved, stop and rerun preflight before continuing, including when resuming a partial rollout.

1. **先升各台节点（非 Router 节点 → Router 节点）**：除第 2.2 节记下的 `router_machine` 外，对在线且版本低于 `$V` 的远端节点并行调用 `api "/api/update?machine=$(jq -nr --arg id "$id" '$id | @uri')&tag=$V" POST`，轮询 `/api/state`（上限 5 分钟，匹配 node 掉线重连退避）直到全员 `online == true` 且 `version == $V`（未收敛的逐台补升，已到 `$V` 的不重发）。确认后复查 Router 门禁，若 Router 位于待升远端节点则再单独调 `POST /api/update?machine=...&tag=$V` 等其到 `$V`；全部节点到 `$V` 前不推进备站和主站。
   - 进程原地 `exec` 后 herdr 和 agent 继续运行；返回 `EOF`/空响应不一定是失败，先轮询 `/api/state` 确认版本，409 等进行中的升级结束；node 掉线最长约 5 分钟自动重连，先等勿反复重启。
   - **Linux node 升级禁止用 `systemctl restart/stop duomu-node`（含 `--user`），也不要跑 `install.sh node`**。安装器的 node 模式会停启服务。旧 unit 若仍是 `KillMode=control-group`，停服务会连同同一 cgroup 里的 herdr 和 worker 一起结束。
   - **自更新遇 GitHub 超时 / HTTP 502，或重试仍失败 / 返回 400（源码编译 `dev` 版本）时的签名资产补升**（先用第 2.3 节的 `incoming/`；仍不行时，以下手动替换只限 macOS，Linux 停下报告，不结束节点进程）：
     1. 确认没有进行中的自更新且 `/api/state` 仍为旧版本。
     2. 从同一 Release `$V`（可由部署机经已验证代理下载后再 `scp` 到目标 node 当前二进制所在目录的临时文件，如 `~/.local/bin/duomu-darwin-arm64`，权限 `0755`）准备匹配目标平台的二进制与 `checksums.txt`，**在目标 node 上 `scp` 后、`mv` 前**完成全部校验：
        - `checksums.txt` 含全部资产，单资产校验先过滤对应行再核对 SHA-256（如 `grep "  $(basename "$bin")$" checksums.txt | shasum -a 256 -c -`，Linux 可用 `sha256sum -c -`；跨机传输前也可先在部署机过滤单行校验一次）；
        - macOS（`duomu-darwin-*`）必须在目标 macOS node 上额外验签：`codesign --verify --strict -R='identifier "<id>" and certificate leaf = H"<sha1>"' "$bin"`（与 `scripts/release.sh` 相同要求），且 `codesign -dvv "$bin"` 与 `codesign -dr - "$bin"` 含预期 `Identifier` 与 `Authority`；
        - 在目标 node 上执行 `"$bin" version` 确认输出为 `duomu $V`。
     3. 校验全部通过后，在同一目录用 `mv` 将该临时可执行文件原子替换到原路径（如 `~/.local/bin/duomu`）。
     4. **仅重启 node 进程，绝不杀 `herdr` PID**：
        - 先记录目标机 `herdr` PID（`pgrep -x herdr`）与 `duomu node` PID，确认两者不同；
        - macOS（`launchd` `com.duomu.node`，plist 带 `KeepAlive=true`）：不要跑 `install.sh node`，仅向旧 `duomu node` PID 发 `kill -TERM <node-pid>`，由 `launchd` 自动拉起新二进制（`ThrottleInterval=30`）；
        - 拉起后核对目标机 `herdr` PID 未变，并轮询 hub `/api/state` 与 `/api/version` 确认该 node `online == true` 且 `version == $V` 才算完成。
   - 旧版本自更新后可能留下僵尸子进程（`docs/pitfall/child-processes.md`）。在那台电脑上看 `ps -o pid,ppid,stat,comm -A | awk '$3 ~ /Z/'`。父进程是 duomu 时，记录 PID 和 PPID，等下一次可用的原地自更新由新版本的 `reapInherited` 回收。

2. **再升备站（全部节点完成后；未配温备跳过）**：全程不切主备，保留 `ha_local_state.json` 与 `ha-standby/herd.db.snap`；首选在部署机经 `hub` 于主站本机原地升级（遇 EOF/超时/409 先轮询，409 等备站内存锁满 90 秒）：
   ```bash
   hub "set -euo pipefail
     htok=\"${HUB_TOKEN_FILE:-\$HOME/.duomu/token}\"; stok=\"${STANDBY_TOKEN_FILE:-\$htok}\"
     hval=\$(cat \"\$htok\"); sval=\$(cat \"\$stok\"); [ -n \"\$hval\" ]; [ -n \"\$sval\" ]
     sb=\"${STANDBY_URL:-}\"
     [ -n \"\$sb\" ] || sb=\$(printf 'Authorization: Bearer %s\n' \"\$hval\" | curl --noproxy '*' -fsS --max-time 15 -H @- 'http://$HUB_ADDR/api/ha/status' | jq -er '.active_warm_id as \$id | (.warm_standbys // [])[] | select(.id == \$id) | .url')
     cur=\$(curl --noproxy '*' -fsS --max-time 15 \"\$sb/api/ha/probe\" | jq -er 'select(.ok == true and .ready == true and .role == \"standby\" and (.version | test(\"^v[0-9]+\\\\.[0-9]+\\\\.[0-9]+\$\"))) | .version')
     if [ \"\$cur\" = '$V' ]; then echo \"standby already at $V\"; exit 0; fi
     [ \"\$(printf '%s\n%s\n' \"\$cur\" '$V' | sort -V | tail -1)\" = '$V' ]
     printf 'Authorization: Bearer %s\n' \"\$sval\" | curl --noproxy '*' -sS --max-time 330 -H @- -X POST \"\$sb/api/update?tag=$V\""
   ```
   - **兜底换包（旧版 `/api/update` 返 503 或备站连不上 GitHub 时，在备站本机执行）**：按 `CLAUDE.local.md` 核对 `STANDBY_SERVICE_SCOPE`（备站可能是系统级 `/etc/systemd/system/duomu-hub.service`，用 `systemctl` 而非 `systemctl --user`，且可能无 `jq` 需用 `python3`；勿跑 `install.sh hub` 或 `duomu-node` 命令）。确认 `role == "standby"` 后，下载 `$V` 校验 SHA-256 与 `version`，同目录原子替换并单次重启 `duomu-hub.service`。
   - **双端验收（通过才切主站，在部署机执行）**：先取 `STANDBY_URL="${STANDBY_URL:-$(api /api/ha/status | jq -r '.active_warm_id as $id | (.warm_standbys // [])[] | select(.id == $id) | .url // empty')}"`；仍为空即未配温备，跳过探测不报错：`[ -z "$STANDBY_URL" ] || hub "curl --noproxy '*' -fsS --max-time 15 '${STANDBY_URL%/}/api/ha/probe'"` 确认备站端 `ok:true`、`ready:true`、`role:"standby"`、`version:"$V"`（记下切版时刻）；主站端 `api /api/ha/status | jq '.active_warm_id as $id | (.warm_standbys // [])[] | select(.id == $id) | {reachable, synced, last_sync_at, policy_sync_pending}'` 确认 `reachable:true`、`synced:true`、`policy_sync_pending!=true` 且 `last_sync_at` 晚于切版时刻（最多等 90 秒）。

3. **最后升主站（全部节点与备站验收后）**：确认全节点已到 `$V`、备站双端验收通过、Router 门禁无硬阻塞（知识库在本次升级节点上时，按 `docs/runbook/fleet-upgrade.md` 确认稳定），调 `api "/api/update?tag=$V" POST`（不传 `machine`；`/api/update?tag=` 格式错返回 400，不高于当前版本返回 200 `latest: true` 跳过，不能降级）。hub 校验 SHA-256 后同目录原子替换并 `syscall.Exec`，PID 通常不变。遇 EOF、超时或 409 先用 `hub_up` 重连，再轮询 `/api/state` 与 `/api/version`（最多等 90 秒）确认 `.ok == true`、`.version == $V`，并核对 `/api/super` 中 Router 存活且机器/pane 未变；超时停下排查下载、目录写权限和版本，禁止盲目重发。

#### 仅 SSH 替换路径（仅当主站无法走内置 API 时，在部署机执行）

- `ExecStart` 要带齐 `HUB_ARGS`。缺了哪个（比如工作台代理用的 `-wb-domain`）就先备份 `~/.config/systemd/user/duomu-hub.service`，在 `ExecStart` 末尾补上，再 `systemctl --user daemon-reload`。下面那次 restart 一并生效，不要单独多重启一次。补完 `-wb-domain` 后，`api /api/wb | jq .proxy` 应为 `true`。
- 如果 MainPID 和你开始时看到的不一样，说明有人刚部署过。先看线上版本，已经是 `$V` 或更新就不要再部署，只做第 4 步的核对。

**替换并重启**，按 `uname -m` 选 `duomu-linux-amd64` 或 `duomu-linux-arm64`：

```bash
scp "${SSH_OPTS[@]}" -P "$HUB_PORT" dist/duomu-linux-amd64 docs/install.sh "$HUB_USER@$HUB_HOST:/tmp/"
hub 'DUOMU_BINARY=/tmp/duomu-linux-amd64 DUOMU_NO_HERDR=1 DUOMU_NO_OPEN=1 sh /tmp/install.sh \
  && ~/.local/bin/duomu version && systemctl --user restart duomu-hub \
  && rm -f /tmp/duomu-linux-amd64 /tmp/install.sh'
```

- 不带模式运行 `install.sh` 只安装二进制：先写到 `duomu.new`，再 `mv` 到原位，替换是原子的，正在运行的 hub 不受影响。不要用 `install.sh hub`，它会重写 unit，然后先 `enable --now` 再 `restart`，hub 会重启两次。
- 由 systemd 用户 unit 只重启一次。用 `hub 'systemctl --user is-active duomu-hub && systemctl --user show duomu-hub -p MainPID'` 确认返回 `active`，且新 MainPID 非零并与切换前不同。然后轮询 `/api/state` 直到 `ok: true`，用 `/api/version` 确认 `version` 为 `$V`，用 `/api/super` 确认 Router 的 `pane_id` 与切换前一致且 `alive: true`。
- 重启期间所有 pane 会短暂显示 exited，随后恢复，这是正常现象。

### 3.3 程序退回（备站 → 主站 → 节点）

升级中途失败先停下保留现场并报告，不擅自退回。确认需退回程序时**先退备站，再退主站**（适用于从 `v2026.1231.5` 或更新的版本退回；退到 `v2026.1231.4` 或更早时，另按 `docs/runbook/ha-router.md` 的“退回旧版”做），**只退已升级的机器**（如备站失败时主站仍在旧版，不要动主站），**只换程序、不动数据库**；主库无版本号校验，旧程序不会自动拒绝新库，退回前先 `git fetch --tags` 并用 `git diff "$OLD_V".."$V" -- internal/duomu/` 比对建表/迁移改动（`CREATE`/`ALTER`/`DROP TABLE`、`migrate*`）与 `kbSchemaVersion`，有变化或拿不准就立刻停下报告，不要换程序。**严禁覆盖、移走或删除主备各自的 `ha_local_state.json`**；`/api/update?tag=<旧版本>` 不会降级。

1. **先退备站**（仅当备站已升级；在备站本机以服务用户执行，`$OLD_BIN`/`$OLD_SHA`/`$OLD_V`/`$BIN` 取第 2.2 节记录，未预留可从 `$OLD_V` Release 下载校验）：保留 `ha_local_state.json` 与快照，换回 `$OLD_BIN` 并单次重启：
   ```bash
   # 在备站本机执行，按 STANDBY_SERVICE_SCOPE 用 systemctl 或 systemctl --user；退主站时在主站本机执行
   ( set -euo pipefail
     printf '%s  %s\n' "$OLD_SHA" "$OLD_BIN" | sha256sum -c -
     test "$("$OLD_BIN" version | awk '{print $2}')" = "$OLD_V"; test -f "$BIN"; test ! -L "$BIN"
     tmp=$(mktemp "$(dirname "$BIN")/.duomu.rollback.XXXXXX"); install -m 0755 "$OLD_BIN" "$tmp"
     printf '%s  %s\n' "$OLD_SHA" "$tmp" | sha256sum -c -; mv -f -- "$tmp" "$BIN"; systemctl --user restart duomu-hub )
   ```
   确认 `/api/ha/probe` 为 `role:"standby"`、`version:"$OLD_V"` 才退主站，其间不要重启主站。
2. **再退主站**（仅当主站已升级；在主站本机以服务用户执行上段脚本）：重连并轮询（最多等 90 秒）确认 `/api/version` 为 `$OLD_V`、`/api/state` `ok:true`、Router 窗格恢复，且 `/api/ha/status` 显示备站重新同步；超时停下排查。
3. **最后退节点**（仅在协议或行为需回退时）：在 `main` 提交还原改动并按正常流程发更高版本号 Release，经 `/api/update` 原地 `exec` 切回（Linux 节点不手换磁盘文件、不重启 `duomu-node` 服务）。

## 4. 线上核对

全部满足才算部署完成：

1. **公网静态文件和 Service Worker（SW）校验**。在已确认运行 `$V` 的 hub 上以回环地址取基准，再从部署机访问公网。两侧分别用 Bash 执行以下函数，逐路径比较解压后响应体的 SHA-256。请求失败、非 200 或清单不全均不能通过。

   ```bash
   web_hashes() (
     body=$(mktemp) || exit 1
     trap 'rm -f "$body"' EXIT
     for path in /app.js /app.css /skins.css / /sw.js; do
       status=$(curl -fsS --compressed --max-time 30 -o "$body" -w '%{http_code}' "${1%/}$path") || exit 1
       [ "$status" = 200 ] && [ -s "$body" ] || exit 1
       digest=$(shasum -a 256 < "$body") || exit 1
       printf '%s %s %s\n' "$path" "$status" "${digest%% *}"
     done
   )
   # hub 本机运行，回环请求绕过代理
   NO_PROXY='*' no_proxy='*' web_hashes "http://$HUB_ADDR"
   # 部署机或可达节点运行
   web_hashes "$URL"
   ```

   在目标仓库用 `git show "${TARGET}:web/$f" | shasum -a 256` 逐个复核 `app.js`、`app.css`、`skins.css`。首页取 `/`，服务端会改写资源引用并向 `/sw.js` 注入构建标识和文件清单，这两项以 hub 实际响应为准，不能直接比源码。

   本机直连超时或受网络限制时，通过已有授权连接在 hub 本机或可达节点上对同一公网 `$URL` 运行第二次校验，只回传路径、状态码和摘要。保留公网域名与 TLS 校验，记录取样位置。只有回环结果、没有公网样本或任一哈希不一致时，标记公网核验未通过。

2. **认证接口正常**：`api /api/state | jq .ok` 为 `true`。
3. **全部 node 与备站在线且版本相同**：`.machines[]` 都是 `online: true`、`version: "$V"`（hub 自己是 `local: true`，看 `/api/version` 的 `version`），`/api/version` 的 `outdated` 为空；配置了备站时，备站 `/api/ha/probe` 为 `role: "standby"`、`version: "$V"`，且主站 `/api/ha/status` 显示在用备站 `reachable: true`、`synced: true`。
4. **Router 没换**：`/api/super` 的 `router.pane_id` 和第 2.2 节记下的一样，`alive: true`。

核对只用只读接口。不要在生产环境新建测试会话、测试 worker 或测试设备。上面四项通过即视为**部署完成**，可以继续发下一版，不必等浏览器验收。

## 5. 上线后异步浏览器验收

- 浏览器实测按 `duomu-web-verify` 技能的「异步验收模式」执行（`.claude/skills/duomu-web-verify/SKILL.md` 第 5 节），在部署完成后立刻开工，但**不阻塞发布队列**：不做完也允许下一版合并、构建和发布。
- 时效要求：部署完成后 30 分钟内出结论，截图与探针结果随发版报告归档。
- 失败处理：发现 pageerror、接口异常或显示回归时，按告警处理并决定是否热修（热修本身走同一套发布流程）。静态文件 hash、`/api/state`、node 版本与 Router 核对仍在第 4 步前置阻断，异步验收只承接浏览器层问题。
- 人明确要求「先验收再发下一版」时，按阻塞式执行，`duomu-web-verify` 的配对、截图、清理规则不变。

## 6. 收尾

- `rm -rf "$WT"`，删掉私钥临时文件，`ssh "${SSH_OPTS[@]}" -O exit "${SSH_TARGET[@]}"` 关掉主连接。Lane B 的 warm builder 目录保留（下次复用），只确认其中没有残留私钥环境变量文件。
- 报告内容：`$V`、`$TARGET`、hub 切换方式、前后版本及 PID（无法读取时注明）、切换瞬间 Router status、每台 node 的结果（含并行批次中需要补升的机器）、备站升级与同步结果、第 4 步四项核对的结论，以及第 5 步异步验收的结论或「进行中」状态。按节点角色和版本汇报，省略私有地址、账号、凭证及完整启动参数。
