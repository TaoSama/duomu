# macOS：让 Agent 的文件夹授权只问一次

原理见 `docs/pitfall/child-processes.md`。`duomu herdr-host` 常驻并拉起 herdr，「完全磁盘访问权限」只给 `duomu`。开了以后，herdr 面板里的所有 Agent 和命令都能读这台电脑上几乎所有个人文件。

## 独立试验

不碰正在用的 herdr：用单独的目录、配置、socket 和 launchd 任务名。整段在同一个终端里按顺序执行；要操作试验用的 herdr，一律用下面的 `h`，直接运行 `herdr` 会动到正式的。

**1. 准备。** 按部署技能配好签名环境变量，构建两个版本：

```sh
T=$HOME/duomu-permission-trial; L=com.duomu.permission-trial
mkdir -p "$T/bin" "$T/cfg/herdr"
for v in 1 2; do
  DUOMU_DARWIN_CODESIGN_REQUIRED=1 sh scripts/release.sh "v$(TZ=Asia/Shanghai date +%Y.%m%d).90$v" --dry
  cp "dist/duomu-darwin-$(uname -m | sed s/x86_64/amd64/)" "$T/duomu-v$v"
done
cp "$T/duomu-v1" "$T/duomu"
codesign -d -r- "$T/duomu-v1" "$T/duomu-v2"   # 两份的 designated 要求必须相同
cp "$(readlink -f "$(command -v fd)")" "$T/bin/fd"
cp "$(readlink -f "$(command -v rg)")" "$T/bin/rg"
```

**2. 用户授权（只有这一步要人点）。** 系统设置 → 隐私与安全性 → 完全磁盘访问权限 → ＋ → 按 ⌘⇧G，粘贴 `$T/duomu` 的完整路径 → 打开。系统会要求输入密码或指纹，加完确认开关已开。先授权再启动，正常情况下后面不会出现任何弹窗。

**3. 启动试验用的 herdr。**

```sh
cat > "$T/job.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>$L</string>
  <key>ProgramArguments</key><array>
    <string>$T/duomu</string><string>herdr-host</string>
    <string>--socket</string><string>$T/cfg/herdr/herdr.sock</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>$PATH</string>
    <key>XDG_CONFIG_HOME</key><string>$T/cfg</string>
    <key>XDG_STATE_HOME</key><string>$T/state</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>StandardErrorPath</key><string>$T/host.log</string>
</dict></plist>
PLIST
launchctl bootstrap "gui/$(id -u)" "$T/job.plist"
h() { env -u HERDR_SESSION -u HERDR_PANE_ID -u HERDR_CLIENT_SOCKET_PATH XDG_CONFIG_HOME="$T/cfg" XDG_STATE_HOME="$T/state" HERDR_SOCKET_PATH="$T/cfg/herdr/herdr.sock" herdr "$@"; }
sleep 12; h status server; cat "$T/host.log"
h workspace create --cwd "$T"; h pane list     # 记下 pane_id
P=<pane_id>
```

**4. 三个工具各读一次。** 只数条目，不输出文件名：

```sh
cat > "$T/probe.sh" <<'PROBE'
cd "$(dirname "$0")" || exit 1
for d in Downloads Documents; do
  echo "fd $d $(./bin/fd -u -d 1 . "$HOME/$d" | wc -l)"
  echo "rg $d $(./bin/rg --files -uu --max-depth 1 "$HOME/$d" | wc -l)"
  echo "python $d $(python3 -c 'import os,sys; print(len(os.listdir(sys.argv[1])))' "$HOME/$d")"
done
echo "probe done $1"
PROBE
h pane run "$P" "sh $T/probe.sh first"; sleep 8; h pane read "$P"
```

**5. 换掉 `fd` 的版本再跑。** 重新签名会改变它的 cdhash，在系统看来等同于换了版本：

```sh
codesign -dvvv "$T/bin/fd" 2>&1 | grep ^CDHash=
codesign -f -s - -i fd-next "$T/bin/fd"
codesign -dvvv "$T/bin/fd" 2>&1 | grep ^CDHash=   # 必须和上面不同
h pane run "$P" "sh $T/probe.sh new-fd"; sleep 8; h pane read "$P"
```

**6. 换掉 `duomu` 的版本再跑。** 面板必须还在，两个进程 ID 都不变：

```sh
pgrep -fl "$T/duomu herdr-host"; pgrep -P "$(pgrep -f "$T/duomu herdr-host")"
cp "$T/duomu-v2" "$T/duomu.new" && mv -f "$T/duomu.new" "$T/duomu"; sleep 8
pgrep -fl "$T/duomu herdr-host"; pgrep -P "$(pgrep -f "$T/duomu herdr-host")"; tail -3 "$T/host.log"
h pane run "$P" "sh $T/probe.sh new-duomu"; sleep 8; h pane read "$P"
```

**7. 看系统记录。**

```sh
/usr/bin/log show --last 15m --info --style compact --predicate 'process == "tccd" AND (eventMessage BEGINSWITH "AUTHREQ_ATTRIBUTION" OR eventMessage BEGINSWITH "AUTHREQ_PROMPTING")' |
  grep -E 'permission-trial|/fd|/rg|[Pp]ython' | grep -oE '^.{19}|AUTHREQ_[A-Z]+|service=[A-Za-z]+|(responsible|accessing)=.TCCDProcess: [^}]*'
```

通过的标准：全程没有弹窗；三轮都列出了条目，没有 `Operation not permitted`；没有这三个工具的 `AUTHREQ_PROMPTING`；凡有 `AUTHREQ_ATTRIBUTION`，`responsible` 都是试验用的 `duomu`。系统可能不为已放行的访问逐次记日志，没有记录时以前两条为准。

如果弹窗，点「不允许」，记下弹窗里的程序名，停止试验。

**8. 清理。**

```sh
h server stop; launchctl bootout "gui/$(id -u)/$L"; pgrep -fl "$T"   # 应为空
rm -rf "$T"
```

再到「完全磁盘访问权限」里选中试验用的 `duomu`，点 －。

## 正式启用

1. 发布并升级这台电脑的 `duomu`，再重跑 `sh docs/install.sh node`（hub 用 `hub` 和原来的参数）。它会加上 `com.duomu.herdr-host`，不动正在运行的 herdr；但会照常重启 node 或 hub 服务。
2. 按试验第 2 步，把正式的 `duomu`（默认在 `~/.local/bin/duomu`）加进「完全磁盘访问权限」。
3. 等 Agent 都空闲后运行 `herdr server stop`。这会结束所有面板。`herdr-host` 约 6 秒后拉起新的 herdr。热升级不能代替这一步：新进程会沿用旧的归属。

## 退回

```sh
launchctl bootout "gui/$(id -u)/com.duomu.herdr-host"
rm ~/Library/LaunchAgents/com.duomu.herdr-host.plist
```

正在运行的 herdr 不受影响，以后仍由 node 或 hub 启动它。重跑 `install.sh node` 或 `hub` 会再装回来。最后在系统设置里关掉 `duomu` 的权限。
