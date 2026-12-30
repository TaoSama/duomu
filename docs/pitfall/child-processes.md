# 子进程（`internal/duomu/sysmon_darwin.go`、`updates.go`、`herdr.go`、`herdr_host.go`、`docs/install.sh`）

## 常规子进程随 duomu 退出

部署和开发实例会频繁重启 duomu，也常被 `kill -9`，所以子进程不能指望 duomu 退出时替它们收尾，得自己能退出：

- **常驻程序靠管道退出**。macOS 采样常驻的 `iostat`、`vm_stat` 每 10 秒写一行。duomu 不在了，下一次写管道就收到 SIGPIPE 并退出。Go 只把启动时就被忽略的 SIGHUP、SIGINT 原样留给子进程，SIGPIPE 在子进程里总是默认行为。
- **不要用终端（`script`、pty）包常驻程序**。终端断开时只发 SIGHUP。用 `nohup` 或在已忽略 SIGHUP 的环境里启动的 duomu 被杀后，nettop 收不到 SIGHUP，父进程变成 launchd，在已断开的终端上空转，每个占约 1.4 核。多个残留进程会显著增加系统负载，严重时 node 与 hub 断连，结束残留进程后可恢复。即使在正常运行时，`script` 下的 nettop 也一直占约 80% 的核。现在每次采样跑一次 `nettop -L 1`，耗时约 0.09 秒，网络速率用两次累计值相减得出。启动时 `endStaleNettops` 会结束旧版本留下的这类进程：父进程是 launchd，命令行是旧版本的那组参数。
- **自更新 exec 之后要回收旧子进程**。`syscall.Exec` 换成新版本后进程 ID 不变，旧版本启动的子进程还是它的子进程，但新代码不知道它们，结束后就成了僵尸。`execUpdated` 会带上 `DUOMU_UPDATED`，新进程启动时第一步运行 `reapInherited`，逐个 `wait4` 这些子进程。

验证（`sysmon_darwin_test.go`、`updates_test.go`）：`TestSysmonKilledLeavesNothing` 在忽略 SIGHUP 的子进程里启动采样，`kill -9` 之后确认 10 秒内没有子进程残留；`TestReapInherited` 在 exec 前留一个子进程，确认 exec 后它被回收，没有变成僵尸。

## herdr 和 pane 跨服务重启

Linux 上，Duomu 自动启动的 herdr 优先进入独立的 systemd 用户 scope。单独调用 `setsid` 会更换进程组，但进程仍在原 cgroup，服务默认停止整个 cgroup 时会一起结束。用户 scope 启动失败时，Duomu 仍可直接启动 herdr。安装器生成的 unit 使用 `KillMode=process`，保护直接启动的 herdr 和已在旧 unit 下运行的 pane。重装已有的持久 unit 时，先 `daemon-reload` 应用新配置，再停止服务。只换二进制时，原 unit 的停止策略仍然生效。

同名的旧式 `systemd-run` 临时 unit 在首次迁移时仍按旧配置停止。用 `systemctl --user show <service> -p Transient` 检查要迁移的 `collie-node` 或 `collie-hub`。若返回 `Transient=yes`，请等旧 cgroup 里的工作结束再迁移。

macOS 的 launchd 默认按进程组清理，Duomu 用 `setsid` 启动的 herdr 有独立进程组。

## macOS 文件夹授权跟着最上层的进程走

macOS 把「下载」「文稿」等授权记在启动链最上层的「负责进程」名下。这个进程一退出，它的后代就各算各的，`fd`、`rg`、Python 会逐个弹窗。Homebrew 装的这些工具是临时签名，换版本后授权失效，又要重新问。

`duomu herdr-host`（`herdr_host.go`，launchd 服务 `com.duomu.herdr-host`）就是为此常驻的负责进程：它拉起 herdr 后不退出，用户只需给 `duomu` 开一次权限。改它时注意：

- **不能退出，也不要重启它**。它崩溃、被强杀或被卸载时，herdr 和面板照常运行（herdr 有独立进程组，不需要 `AbandonProcessGroup`），但不再算在它名下，要等 herdr 冷重启才恢复授权。安装脚本从不卸载它：已加载就不动，查不清状态就只提示。
- **跟着更新 exec**。`duomu` 文件被替换后，它校验新文件能运行 `herdr-host`，再用 `syscall.Exec` 换过去，进程 ID、herdr 和归属都不变。校验不过就留在旧版本。
- **拉起前先确认旧 herdr 已经没了**。热升级时旧进程先删 socket 文件，再等新进程就绪，最长 30 秒。这时再起一个，会抢走 socket，留下两个 herdr。旧进程还握着这个 socket（`lsof` 能看到），就不启动。
- **管不到脱离 herdr 启动链的进程**。Codex 默认由自己的常驻后台进程执行命令，不算在它名下；`--no-daemon` 才算。
- **先于 node 和 hub 安装；装了它，node 和 hub 就不自己启动 herdr**。判断依据是 plist 文件在不在，不看 launchd 是否已加载：登录时 node 可能早几秒运行，否则 herdr 会算在 node 或 hub 名下，它们一重启授权就断。

部署、试验和退回步骤见 `docs/runbook/herdr-host.md`。
