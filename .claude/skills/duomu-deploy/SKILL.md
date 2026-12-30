---
name: duomu-deploy
description: |
  把已推送到 origin/main 的 Duomu 部署上线：发布 Release 后，按「先各台节点（Router 节点最后）→ 再备站 → 最后主站」的顺序经内置 API 原地升级，核对线上版本、备站同步、静态文件和 Router；程序退回时顺序相反（主站 → 备站 → 节点）。
  用户说“部署”“上线”“发版”“升级 hub / 备站 / node”“退回程序”“把 main 推到线上”“让所有电脑跑最新版”，或改动合并后需要让线上生效时，都用这个技能，即使只提到其中一步（只升备站、只升主站、只升某台 node、只做线上核对）。
  纯文档、skill 或 docs/ 站点的改动不需要部署，不用触发。
---

# Duomu 部署上线（节点 + 备站 + 主站）

## GitHub Actions 发布与单命令部署

切换前等现有单队列完成当时的发布与部署。合并代码和本流程后，在 Linux 部署机上准备发布说明定时任务，再开启仓库变量 `DUOMU_CI_RELEASE_ENABLED=true`。此后，合入 `main` 不会自动发版。发版时把 `release` 分支快进到选定的 `main` 提交（`git push origin "$TARGET":refs/heads/release`），它的 Go workflow 通过后，由 Publish desktop release 核对该提交已在 `main` 上检查通过，再串行构建、签名、装包核验并发布。`release` 上的新提交会替代尚未发布的旧提交。同一提交的公开 Release 已有六项完整资产时跳过。若只推了标签、留下草稿或资产不全，仅当该提交仍是 `release` 的最新提交时，重跑原作业才会复用该版本并补齐资产。例如创建请求返回 500 时，先查询现有草稿，再继续上传。CI 启用后停止手工打标签。单队列继续从已发布版本部署。

**先选部署路径**。优先用 `scripts/deploy_fleet.py` 经内置 API 按「节点 → Router 节点 → 备站 → 主站」全量原地 `exec` 升级（详见 `docs/runbook/fleet-upgrade.md`）。需要逐台控制、单独升级备站/主站，或版本过旧不支持 `/api/update` 时，按第 2–3 节手动分步执行。禁止修改主站/备站的 `sshd_config`，严禁读取主站的 `journalctl`。下文发布说明定时任务的日志命令仅限独立部署机。

### 首选：内置 API 全量分批升级（`scripts/deploy_fleet.py`）

通过主站与备站 HTTP API 全机并行预下载并做在线冷备（任一失败不重启任何机器），再按序原地 `exec` 切换：**非 Router 节点并行 → Router 节点 → 备站 →（若知识库在已升级节点上，等属主连续稳定 60 秒且在用备站完成同步）→ 主站 → 最终核对**。主站一次只允许一个升级任务。

- **有备站时必须同时传 `--standby` 和 `--standby-token-file`**，省略会跳过备站且切主站前不校验备站版本；在用备站地址可从主站 `GET /api/ha/status` 取 `.active_warm_id` 对应项的 `.url`。
- 主备令牌相同时，可经第 2.1 节 SSH 连接在主站本机以 `setsid nohup` 脱离终端运行并直读主站令牌文件，不外传令牌且断线不中断。
- 支持环境变量 `DUOMU_DEPLOY_HUB`、`DUOMU_DEPLOY_TOKEN_FILE`、`DUOMU_DEPLOY_STANDBY`、`DUOMU_DEPLOY_STANDBY_TOKEN_FILE`、`DUOMU_DEPLOY_URL`：

```sh
# 先加 --dry-run 只读预检，通过后去掉 --dry-run 执行；已有已验备份加 --backup-done；旧版无 /api/update/stage 或 /api/update/run 时仅首次加 --allow-direct
python3 scripts/deploy_fleet.py "$V" \
  --hub "http://$HUB_ADDR" --token-file "$HUB_TOKEN_FILE" \
  --standby "$STANDBY_URL" --standby-token-file "$STANDBY_TOKEN_FILE" \
  --public-url "$URL" --dry-run
```

- 退出码：`0` 完成；`10` 已有升级在进行（HTTP 409）或 Router 忙/未运行；`20` 网络、下载、备份或切换失败；`30` 预检或最终核对不通过（脚本不会自动降级，退回程序按第 3.4 节逆序处理）。
- **失败重跑前等 90 秒**：主备各自持有 90 秒升级锁，中途失败或被杀后立即重跑会被 409 拒绝；核对 `/api/version` 并修好原因、满 90 秒后原样重跑，已到 `$V` 的机器会自动跳过。

### 旧单站 SSH 部署脚本（`scripts/deploy.sh`，仅无备站且需 SSH 替换主站时）

`scripts/deploy.sh` 会先重启主站再逐台升节点且**不升级备站**；存在备站或主站禁用直连用户级 systemd 管理时不要使用。预置 `DUOMU_DEPLOY_SSH`、`DUOMU_DEPLOY_HUB_ADDR`、`DUOMU_DEPLOY_URL`（可传 `--ssh`、`--hub-addr`、`--url`、`--dry-run`），部署机直连 GitHub 缓慢或退 20 时按 `CLAUDE.local.md` 加 `DEPLOY_PROXY`（回环 API 调用已固定 `--noproxy '*'`）：

```sh
sh scripts/deploy.sh "$V"
HTTP_PROXY="$DEPLOY_PROXY" HTTPS_PROXY="$DEPLOY_PROXY" NO_PROXY="${NO_PROXY:-127.0.0.1,localhost}" sh scripts/deploy.sh "$V"
```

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
| `URL` | 主站的公网访问地址 |
| `HUB_SSH`、`HUB_SOCKET` | 主站 SSH 别名（或用下方 `HUB_HOST`/`HUB_PORT`/`HUB_USER`）及 ControlMaster 套接字路径 |
| `HUB_HOST`、`HUB_PORT`、`HUB_USER` | 主站的 SSH 地址、端口和登录用户 |
| `HUB_VAULT`、`HUB_ITEM` | 保存主站 SSH 字段的 1Password 保险库和条目 |
| `HUB_ADDR`、`HUB_TOKEN_FILE`、`HUB_ARGS` | 主站回环监听地址、主令牌文件路径及当前部署需要的启动参数 |
| `RELAY_SSH` | 直连主站超时时，用于 SSH 中转（`ProxyCommand`）或公网核对的可达中转机 SSH 别名 |
| `STANDBY_URL`、`STANDBY_TOKEN_FILE`、`STANDBY_SSH`、`STANDBY_SERVICE_SCOPE` | 备站 API 地址（也可从主站 `/api/ha/status` 取在用备站 `.url`）、令牌文件（与主站相同时可共用）、SSH 别名及 systemd 级别（系统级 `system` 或用户级 `user`） |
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

- **发布门禁改为「GitHub Go CI 通过即可」**：确认 Go workflow 对 `$TARGET` 的运行已完成且成功。`verify` 必须成功；被选中的分片测试、其他包、build/vet、前端检查必须 success，未选中的组件可 skipped。查询不到、仍在运行或失败时等待或修复，不用本地结果替代。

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

  发布后的独立下载复验可在升节点前完成，或与第 3.1 节节点升级并行启动，但必须在第 3.3 节切主站和第 4 步线上核对前收敛：`gh release download "$V"` 后 `shasum -a 256 -c checksums.txt`，四个二进制逐个 `go version -m` 核对 revision、`vcs.modified=false` 与 GOOS/GOARCH，再用 `gh release view` 断言 `isDraft=false` 且六个资产均 `state=uploaded`，并确认 `gh api repos/TaoSama/duomu/releases/latest --jq .tag_name` 等于 `$V`。校验不通过时停止后续升级并按失败处理，不允许带疑问继续铺开。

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

## 2. 连接主站（含中转）与升级前预检

主站启动横幅可能把主令牌写到标准输出。通过服务配置核对生产日志的输出方式，避免启动标准输出进入日志。例如使用 systemd 用户服务时可通过本地 drop-in 设置 `StandardOutput=null`，保留标准错误的诊断日志。用 `systemctl --user show duomu-hub -p StandardOutput -p StandardError` 核对生效值。排查用状态接口，避免把历史启动日志带入会话。

### 2.1 SSH 连接与中转（直连超时）

**SSH（需要登录主站或经主站调用回环 API 时）**：已有本机 SSH 别名 `$HUB_SSH` 时直接使用；需要从 1Password 读密钥时，先关闭命令跟踪（`set +x`），用 `op read "op://$HUB_VAULT/$HUB_ITEM/<字段>"` 写入 `mktemp` 创建的 `600` 临时文件 `$KEY`（使用完在收尾清理），连接变量只用于本次操作。

**直连超时走中转机**：建立持久化 `ControlMaster` 套接字 `$HUB_SOCKET`。先尝试直连；若连接超时或卡在 banner 交换（`Connection timed out during banner exchange`），改经另一台能连通主站的机器（`$RELAY_SSH`，配在 `CLAUDE.local.md`）以 `ProxyCommand="ssh ... -W %h:%p $RELAY_SSH"` 建同一条 `ControlPath` 隧道。内层中转连接必须禁用复用（`-o ControlMaster=no -o ControlPath=none`），避免复用到半开旧连接；中转机只转发加密 TCP 流，**不要把主站私钥或主令牌复制到中转机**。

```bash
# 使用 SSH 别名 $HUB_SSH；若用 1Password 临时私钥，把 "$HUB_SSH" 换成 -i "$KEY" -p "$HUB_PORT" "$HUB_USER@$HUB_HOST"
HUB_SOCKET="${HUB_SOCKET:-/tmp/duomu-hub-${USER}.sock}"
hub_up() {
  local relay_opts="-o BatchMode=yes -o ConnectTimeout=15 -o ControlMaster=no -o ControlPath=none"
  ssh -n -S "$HUB_SOCKET" -O check "$HUB_SSH" 2>/dev/null && return 0
  for _ in 1 2 3 4; do
    timeout 12 ssh -n -fN -o BatchMode=yes -o ConnectTimeout=8 \
      -o ControlMaster=yes -o ControlPath="$HUB_SOCKET" -o ControlPersist=2h \
      "$HUB_SSH" >/dev/null 2>&1 &&
      ssh -n -S "$HUB_SOCKET" -O check "$HUB_SSH" 2>/dev/null && return 0
    if [ -n "${RELAY_SSH:-}" ]; then
      timeout 35 ssh -n -fN -o BatchMode=yes -o ConnectTimeout=20 \
        -o ServerAliveInterval=10 -o ServerAliveCountMax=6 \
        -o ProxyCommand="ssh $relay_opts -W %h:%p $RELAY_SSH" \
        -o ControlMaster=yes -o ControlPath="$HUB_SOCKET" -o ControlPersist=2h \
        "$HUB_SSH" >/dev/null 2>&1 &&
        ssh -n -S "$HUB_SOCKET" -O check "$HUB_SSH" 2>/dev/null && return 0
    fi
    sleep 2
  done
  echo "cannot reach primary hub" >&2
  return 1
}
# 若主站由独立服务用户运行，按 CLAUDE.local.md 在远端命令前加授权提权并设置 $HUB_TOKEN_FILE
hub() { hub_up && ssh -S "$HUB_SOCKET" -o BatchMode=yes "$HUB_SSH" "$@"; }
# api <路径> [方法]：在主站本机回环调用 API，令牌经 stdin 传入（不进入命令行参数）
api() {
  local token_file="${HUB_TOKEN_FILE:-\$HOME/.duomu/token}"
  hub "printf 'Authorization: Bearer %s\n' \"\$(cat \"$token_file\")\" | \
    curl --noproxy '*' -fsS --max-time 65 -H @- ${2:+-X $2} 'http://$HUB_ADDR$1'"
}
```

直连不稳定且主备令牌相同时，可把 `scripts/deploy_fleet.py` 传到主站 `0700` 目录并以 `setsid nohup` 脱离终端在主站本机跑；断连后 `hub_up` 重连读日志即可（未配备站时去掉 `SB` 及 `--standby*` 参数，按需追加 `--dry-run` / `--backup-done`）：

```bash
RUN_DIR="${HUB_OPS_DIR:-/tmp}/duomu-fleet-$V-$(date +%H%M%S)"
hub "install -d -m 700 '$RUN_DIR' && cat >'$RUN_DIR/deploy_fleet.py'" < scripts/deploy_fleet.py
hub "bash -s -- '$RUN_DIR' '$V' 'http://$HUB_ADDR' '${HUB_TOKEN_FILE:-}' '${STANDBY_TOKEN_FILE:-}' '$URL'" <<'REMOTE'
set -euo pipefail
L=$1 V=$2 HUB=$3 TOK=${4:-$HOME/.duomu/token} S_TOK=${5:-${4:-$HOME/.duomu/token}} PUB=$6
SB=$(printf 'Authorization: Bearer %s\n' "$(cat "$TOK")" | \
  curl --noproxy '*' -fsS --max-time 15 -H @- "$HUB/api/ha/status" | \
  jq -er '.active_warm_id as $id | (.warm_standbys // [])[] | select(.id == $id) | .url')
setsid nohup bash -c 'python3 "$0/deploy_fleet.py" "$@" >"$0/log" 2>&1; echo $? >"$0/rc"' \
  "$L" "$V" --hub "$HUB" --token-file "$TOK" --standby "$SB" --standby-token-file "$S_TOK" \
  --public-url "$PUB" </dev/null >/dev/null 2>&1 &
REMOTE
# 重连查看结果：hub "cat '$RUN_DIR/rc' '$RUN_DIR/log'"
```

### 2.2 升级与退回顺序、升级前预检

**固定顺序（上游任一步失败即停，保留现场并报告，不推进下游）**：

- **升级**：`预检与备份 → 非 Router 节点 → Router 节点 → 备站 → 主站 → 线上核对`。先升节点与备站并验稳再动主站，失败时主站仍保持旧版，且切主站前已有同步正常的新版备站兜底。
- **退回程序（顺序相反）**：`主站 → 备站 → 节点（Router 节点先于其他节点）`，只换程序、不动数据库（详见第 3.4 节）。

**升级前预检**（升级请求只发给版本低于 `$V` 的机器；高于目标或版本不明立即停下）：

```bash
api '/api/version?refresh=1'   # latest 应为 $V，所有在线机器版本 <= $V
api /api/state | jq '{ok, machines: [.machines[] | {id, name, version, online, local, since}]}'
api /api/super | jq '{queued, queued_router, router: .router | {alive, status, pane_id, machine, handover, dreaming}}'
api /api/ha/status | jq '{role, sys, active_warm_id, failover: .failover.state, warm: [(.warm_standbys // [])[] | {id, url, reachable, synced, sync_lag_sec, last_sync_at}]}'
api /api/super/kb/settings | jq '{enabled: .settings.enabled, status, placement, ingestion: (.ingestion // {} | {pending, failed})}'
```

- 记下当前版本、Router `pane_id`/`machine`、知识库归属与 `ingestion.failed` 基线（SSH 替换主站时另记 `MainPID` 与 `ExecStart`）；确认已有已验备份（`deploy_fleet.py` 默认触发 `/api/ha/cold/snapshot`）。
- **Router 门禁（升 Router 节点与升主站前均需复核快照）**：`router.alive != true`、`queued_router > 0`、`handover == true`、`dreaming == true` 为硬阻塞，必须等清零；硬阻塞全为否时即使 `status == "working"` 也可切换，切换前留存快照并在报告注明瞬间 status。

## 3. 按顺序升级与程序退回

使用 `scripts/deploy_fleet.py` 时，脚本自动按 3.1 → 3.2 → 3.3 顺序推进；手动分步、单独升级某类机器或走兜底路径时按以下小节执行。

### 3.1 先升各台节点（非 Router 节点 → Router 节点）

除 Router 所在电脑外，对已在线且版本低于 `$V` 的远端机器**并行发起原地 exec**（如需保守逐台，可每次只发一台并确认 `online == true` 与 `version == $V` 后再发下一台），再统一轮询收敛；Router 所在的电脑（第 2.2 节记下的 `machine`）排除在本批次外，放到所有非 Router 节点稳定后单独升级：

```bash
# router_machine 取第 2.2 节 /api/super 的 .router.machine（机器 ID，对应 state 的 .id）
router_machine='<第 2.2 节记下的 machine>'
# 先确认全部机器在线、版本可比较且无高于目标者。Router 在主站本机时无需另升节点。
ids=$(api /api/state | jq -r --arg m "$router_machine" --arg V "$V" \
  '.machines[] | select(.local == false and .id != $m and .online == true and .version != $V) | .id')

# 并行发起，每台机器的响应各自留日志；单个请求失败不取消其他机器
for id in $ids; do
  machine_query=$(jq -nr --arg id "$id" '$id | @uri') || exit 1
  ( api "/api/update?machine=$machine_query&tag=$V" POST >"/tmp/duomu-update-$id.log" 2>&1 ) &
done
wait

# 收敛轮询：上限 5 分钟，对齐 node 掉线自动重连的最长退避
deadline=$(( $(date +%s) + 300 ))
while [ "$(date +%s)" -lt "$deadline" ]; do
  pending=$(api /api/state | jq --arg V "$V" --arg m "$router_machine" \
    '[.machines[] | select(.local == false and .id != $m
       and (.online != true or .version != $V))] | length')
  [ "$pending" = 0 ] && break
  sleep 10
done
api /api/state | jq --arg V "$V" --arg m "$router_machine" \
  '.machines[] | select(.local == false and .id != $m) | {id, name, online, version}'
```

- 批次结束后仍未到 `$V` 的机器，按下面的单台规则逐个补升，并在报告里列明；其他已收敛的机器不受影响、不重发。
- 确认所有非 Router 节点均已在线且达到 `$V` 后，复查 Router 门禁、机器 ID 与 pane。仅当 Router 位于仍待升级的远端节点时，将其 ID 按上例编码为 `machine_query`，单独调用 `api "/api/update?machine=$machine_query&tag=$V" POST`，等它 `online == true` 且 `version == $V` 并核对 Router 窗格未变。
- **全部节点达到 `$V` 且稳定前，不要升级备站或主站**；任何一台节点失败就停下排查。

- 升级后进程原地 exec 成新版本，herdr 和里面的 agent 继续运行。轮询 `/api/state`，直到这台 `online == true` 且 `version == $V`。
- 返回 `EOF` 或空响应不一定是失败：node 可能已经升好并 exec，只是没来得及回话。先等它重新上线，看 `/api/state` 里这台的 `version`，已经是 `$V` 就算完成，不要再发一次升级。
- **Linux node 升级禁止用 `systemctl restart/stop duomu-node`（含 `--user`），也不要跑 `install.sh node`**。安装器的 node 模式会停启服务。旧 unit 若仍是 `KillMode=control-group`，停服务会连同同一 cgroup 里的 herdr 和 worker 一起结束。
- node 自更新超时或失败时，先看 `/api/state`，确认是否已经切换。确认未切换且现有 node 进程能访问 GitHub 时，再用 `/api/update` 重试原地 exec。返回 409 时等正在进行的升级结束（或满 90 秒锁过期），再查状态。
- **自更新遇 GitHub 超时 / HTTP 502，或重试仍失败 / 返回 400（源码编译 `dev` 版本）时的签名资产补升**：
  1. 确认没有进行中的自更新且 `/api/state` 仍为旧版本。
  2. 从同一 Release `$V`（可由部署机经已验证代理下载后再 `scp` 到目标 node 当前二进制所在目录的临时文件，如 `~/.local/bin/duomu-darwin-arm64`，权限 `0755`）准备匹配目标平台的二进制与 `checksums.txt`，**在目标 node 上 `scp` 后、`mv` 前**完成全部校验：
     - `checksums.txt` 含全部资产，单资产校验先过滤对应行再核对 SHA-256（如 `grep "  $(basename "$bin")$" checksums.txt | shasum -a 256 -c -`，Linux 可用 `sha256sum -c -`；跨机传输前也可先在部署机过滤单行校验一次）；
     - macOS（`duomu-darwin-*`）必须在目标 macOS node 上额外验签：`codesign --verify --strict -R='identifier "<id>" and certificate leaf = H"<sha1>"' "$bin"`（与 `scripts/release.sh` 相同要求），且 `codesign -dvv "$bin"` 与 `codesign -dr - "$bin"` 含预期 `Identifier` 与 `Authority`；
     - 在目标 node 上执行 `"$bin" version` 确认输出为 `duomu $V`。
  3. 校验全部通过后，在同一目录用 `mv` 将该临时可执行文件原子替换到原路径（如 `~/.local/bin/duomu`）。
  4. **仅重启 node 进程，绝不杀 `herdr` PID**：
     - 先记录目标机 `herdr` PID（`pgrep -x herdr`）与 `duomu node` PID，确认两者不同；
     - macOS（`launchd` `com.duomu.node`，plist 带 `KeepAlive=true`）：不要跑 `install.sh node`，仅向旧 `duomu node` PID 发 `kill -TERM <node-pid>`，由 `launchd` 自动拉起新二进制（`ThrottleInterval=30`）；
     - Linux：始终严禁 `systemctl restart/stop duomu-node` 与 `install.sh node`；仅当已核实 `systemctl --user show duomu-node -p KillMode --value` 为 `process`、`Restart=always` 且 `Transient=no` 时，才可向旧 `duomu node` PID 发 `kill -TERM <node-pid>` 由 systemd 自动拉起（`RestartSec=5`）；否则不杀进程，保留磁盘已替换的新二进制并在报告中标注待切换，绝不触碰 `herdr` 进程；
     - 拉起后核对目标机 `herdr` PID 未变，并轮询 hub `/api/state` 与 `/api/version` 确认该 node `online == true` 且 `version == $V` 才算完成。
- 旧版本自更新后可能留下僵尸子进程（`docs/pitfall/child-processes.md`）。在那台电脑上看 `ps -o pid,ppid,stat,comm -A | awk '$3 ~ /Z/'`。父进程是 duomu 时，记录 PID 和 PPID，等下一次可用的原地自更新由新版本的 `reapInherited` 回收。
- node 掉线后自动重连有退避，最长约 5 分钟会自己恢复。先等，不要反复重启。

### 3.2 再升备站（全部节点完成后）

未配置温备时跳过本节。升级全程**不切主备、不改 `grace_min`**，原地保留备站的 `ha_local_state.json` 与 `ha-standby/herd.db.snap`。

- **路径 A（首选，内置 API 原地升级）**：备站允许在不传 `machine` 时调用 `POST /api/update`（只换自身程序，不触碰复制数据）。在主站本机（经 `hub`，主备令牌相同时免复制令牌）或持有 `$STANDBY_TOKEN_FILE` 且能直连备站的机器上执行：
  ```bash
  # 1) 取在用备站地址并预检：必须 ok=true、ready=true、role="standby" 且 version < $V（等于 $V 跳过，高于或角色不符停下）
  STANDBY_URL="${STANDBY_URL:-$(api /api/ha/status | jq -er '.active_warm_id as $id | (.warm_standbys // [])[] | select(.id == $id) | .url')}"
  curl --noproxy '*' -fsS --max-time 10 "$STANDBY_URL/api/ha/probe" | jq '{ok, ready, role, version}'
  # 2) 触发备站原地 exec（不传 machine；令牌经 stdin 传入）
  printf 'Authorization: Bearer %s\n' "$(cat "$STANDBY_TOKEN_FILE")" | \
    curl --noproxy '*' -fsS --max-time 310 -H @- -X POST "$STANDBY_URL/api/update?tag=$V"
  ```
  遇 `EOF`、超时或 409 先按下方双端验收轮询，不要盲目重发；确认未切换且遇 409 时，等备站内存锁满 90 秒过期后再处理。
- **路径 B（兜底，旧版 `/api/update` 返回 503 或无法直连 GitHub 时）**：按 `CLAUDE.local.md` 核对 `STANDBY_SERVICE_SCOPE`——备站可能是**系统级** systemd 服务（`/etc/systemd/system/duomu-hub.service`，用 `systemctl` 而非 `systemctl --user`），且主机可能未装 `jq`（用 `python3` 解析 JSON）。不要跑 `install.sh hub` 或任何 `duomu-node` 服务命令。确认角色为 `standby` 并留存旧版二进制与 `checksums.txt` 后，下载 `$V` 资产，校验 SHA-256 与 `"$tmp" version == "duomu $V"`，同目录 `install -m 0755` + `mv -f` 原子替换，按实际 systemd 级别单次重启 `duomu-hub.service`。
- **双端验收（全部通过才允许切主站）**：
  1. 备站端：轮询 `GET "$STANDBY_URL/api/ha/probe"` 直到 `ok == true`、`ready == true`、`role == "standby"`、`version == $V`，记下首次看到 `$V` 的时刻。
  2. 主站端：轮询 `api /api/ha/status | jq '.active_warm_id as $id | (.warm_standbys // [])[] | select(.id == $id) | {id, reachable, synced, sync_lag_sec, last_sync_at, policy_sync_pending}'`，确认 `reachable == true`、`synced == true`、`policy_sync_pending != true`，且 `last_sync_at` 晚于备站切到 `$V` 的时刻。

### 3.3 最后升主站（全部节点与备站验收后）

**切主站前复核**：全部远端节点 `online == true` 且为 `$V`、备站通过第 3.2 节双端验收、再次确认 Router 门禁无硬阻塞；若知识库启用且位于本次升级过的节点，确认该节点持续在线无重连、`/api/super/kb/settings` 中 `status == "on"`、`placement` 归属与代次不变、`ingestion.pending == 0`、`ingestion.failed` 未增且在用备站已完成同步（`deploy_fleet.py` 会自动等待 60 秒连续稳定窗口，满 180 秒未稳则停下不切主站）。

- **路径 A（首选，内置 API 原地升级）**：确认 `$V` 高于当前版本（`/api/update?tag=` 对格式无效返回 400、对不高于当前版本直接返回 200 `latest: true` 跳过，不能降级），调用 `api "/api/update?tag=$V" POST`（不传 `machine`）。主站校验 SHA-256 与版本后原子替换并 `syscall.Exec`（PID 通常不变）。即使遇 EOF、超时或 409，也先轮询 `/api/state`（`.ok == true`）、`/api/version`（主站 `.version == $V`、全机在线同版）与 `/api/super`（Router `alive == true`、机器与 `pane_id` 未变），未确认前禁止盲重发。
- **路径 B（兜底，SSH 替换重启主站）**：核对 `ExecStart` 带齐 `HUB_ARGS`（缺项先备份 unit 补齐并 `daemon-reload`；补完 `-wb-domain` 后 `api /api/wb | jq .proxy` 应为 `true`），确认 `MainPID` 与第 2.2 节一致（已变则先查版本，避免重复部署）。按 `uname -m` 选资产原子替换并单次重启（不要用 `install.sh hub`，会重启两次）：
  ```bash
  scp -o ControlPath="$HUB_SOCKET" dist/duomu-linux-amd64 docs/install.sh "$HUB_SSH:/tmp/"
  hub 'DUOMU_BINARY=/tmp/duomu-linux-amd64 DUOMU_NO_HERDR=1 DUOMU_NO_OPEN=1 sh /tmp/install.sh \
    && ~/.local/bin/duomu version && systemctl --user restart duomu-hub'
  ```
  核对 `systemctl --user is-active duomu-hub` 为 `active` 且新 `MainPID` 非零并与切换前不同，再轮询 `/api/state`、`/api/version` 与 `/api/super`（重启期间 pane 短暂显示 exited 后恢复属正常）。

### 3.4 程序退回（逆序：主站 → 备站 → 节点）

升级中途任一步失败先停下保留现场并报告，不擅自退回。确认需要退回程序（如主站起不来或严重回归）时按**升级逆序**执行，**只换程序、不动数据库**（回退 `herd.db` 会丢备份后全部新消息与状态，属独立事故处置）；**严禁覆盖、移动或删除主备各自的 `ha_local_state.json`**（主站序号倒退会被备站拒收，备站丢状态有双主风险）；`/api/update?tag=<旧版本>` 不会降级，不能用于退回。

1. **先退主站**（无协议/数据不兼容、仅主站回归时可先退主站止血）：取预留的旧版二进制 `$OLD_BIN` 及其官方 SHA-256 `$OLD_SHA`、版本号 `$OLD_V`（未预留时可从 `$OLD_V` 的 GitHub Release 下载并核对 `checksums.txt`），确认 `$BIN` 为普通文件且与服务 `ExecStart` 一致后原子替换并单次重启（按实际 systemd 级别用 `systemctl --user` 或 `systemctl`；经 `sudo` 管理独立用户态服务时按 `CLAUDE.local.md` 补齐 `XDG_RUNTIME_DIR`）：
   ```bash
   printf '%s  %s\n' "$OLD_SHA" "$OLD_BIN" | sha256sum -c -
   test "$("$OLD_BIN" version | awk '{print $2}')" = "$OLD_V"
   test -f "$BIN" && test ! -L "$BIN"
   tmp=$(mktemp "$(dirname "$BIN")/.duomu.rollback.XXXXXX")
   install -m 0755 "$OLD_BIN" "$tmp"
   printf '%s  %s\n' "$OLD_SHA" "$tmp" | sha256sum -c -
   mv -f -- "$tmp" "$BIN"
   systemctl --user restart duomu-hub
   ```
   轮询 `/api/version` 确认为 `$OLD_V`、`/api/state` 为 `ok: true`、Router 窗格恢复。
2. **再退备站**（需主备版本对齐或备站异常时）：原位保留 `ha_local_state.json` 与快照，按上法原子换回 `$OLD_BIN` 并按备站实际 systemd 级别（如系统级 `systemctl restart duomu-hub.service`）单次重启；核对备站 `/api/ha/probe` 为 `role == "standby"`、`version == $OLD_V`，且主站 `/api/ha/status` 看到备站重新同步。
3. **最后退节点（Router 节点先于其他节点；仅在协议不兼容或节点行为需回退时）**：
   - **不停机首选**：用旧提交签发更高序号纠错 Release，经正常 `/api/update` 原地 `exec` 恢复旧行为，不中断 `herdr` 与 worker。
   - **维护窗口精确退回旧版本**：按第 3.1 节校验并原子替换磁盘二进制后，macOS 仅对旧 `duomu node` PID 发 `kill -TERM`（由 `launchd` 拉起，绝不杀 `herdr`）；**Linux 仍严禁 `systemctl restart/stop duomu-node`（含 `--user`）和 `install.sh node`**，仅当已核实 `KillMode=process`、`Restart=always`、`Transient=no` 时才对旧 `duomu node` PID 发 `kill -TERM`，否则等会话自然收尾、节点退出后再换入启动。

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

   本机直连超时或受网络限制时，通过 `$RELAY_SSH` 中转机或主站本机对同一公网 `$URL` 运行第二次校验，只回传路径、状态码和摘要。保留公网域名与 TLS 校验，记录取样位置。只有回环结果、没有公网样本或任一哈希不一致时，标记公网核验未通过。

2. **认证接口正常**：`api /api/state | jq .ok` 为 `true`。
3. **全部 node 与备站在线且版本相同**：`.machines[]` 都是 `online: true`、`version: "$V"`（主站自己是 `local: true`，看 `/api/version` 的 `version`），`/api/version` 的 `outdated` 为空；配置了备站时，备站 `GET "$STANDBY_URL/api/ha/probe"` 为 `role: "standby"`、`version: "$V"`，且主站 `GET /api/ha/status` 显示在用备站 `reachable: true`、`synced: true`。
4. **Router 没换**：`/api/super` 的 `router.pane_id` 和第 2.2 节记下的一样，`alive: true`。

核对只用只读接口。不要在生产环境新建测试会话、测试 worker 或测试设备。上面四项通过即视为**部署完成**，可以继续发下一版，不必等浏览器验收。

## 5. 上线后异步浏览器验收

- 浏览器实测按 `duomu-web-verify` 技能的「异步验收模式」执行（`.claude/skills/duomu-web-verify/SKILL.md` 第 5 节），在部署完成后立刻开工，但**不阻塞发布队列**：不做完也允许下一版合并、构建和发布。
- 时效要求：部署完成后 30 分钟内出结论，截图与探针结果随发版报告归档。
- 失败处理：发现 pageerror、接口异常或显示回归时，按告警处理并决定是否热修（热修本身走同一套发布流程）。静态文件 hash、`/api/state`、node 版本与 Router 核对仍在第 4 步前置阻断，异步验收只承接浏览器层问题。
- 人明确要求「先验收再发下一版」时，按阻塞式执行，`duomu-web-verify` 的配对、截图、清理规则不变。

## 6. 收尾

- 清理本次临时构建目录 `$WT` 和私钥临时文件，用 `ssh -S "$HUB_SOCKET" -O exit "$HUB_SSH"` 关闭主连接。Lane B 的 warm builder 目录保留（下次复用），只确认其中没有残留私钥环境变量文件。
- 报告内容：`$V`、`$TARGET`、升级路径（`deploy_fleet.py` 或手动分步）、是否经中转机连接、各节点结果（含并行批次中补升的机器）、备站升级与同步结果、主站切换方式与前后版本/PID（无法读取时注明）、切换瞬间 Router status、第 4 步四项核对结论，以及第 5 步异步验收结论或「进行中」状态。按节点角色和版本汇报，省略私有地址、账号、凭证及完整启动参数。
