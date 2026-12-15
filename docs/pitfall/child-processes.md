# 子进程（`internal/duomu/sysmon_darwin.go`、`updates.go`、`herdr.go`、`docs/install.sh`）

## 常规子进程随 collie 退出

部署和开发实例会频繁重启 collie，也常被 `kill -9`，所以子进程不能指望 collie 退出时替它们收尾，得自己能退出：

- **常驻程序靠管道退出**。macOS 采样常驻的 `iostat`、`vm_stat` 每 10 秒写一行。collie 不在了，下一次写管道就收到 SIGPIPE 并退出。Go 只把启动时就被忽略的 SIGHUP、SIGINT 原样留给子进程，SIGPIPE 在子进程里总是默认行为。
- **不要用终端（`script`、pty）包常驻程序**。终端断开时只发 SIGHUP。用 `nohup` 或在已忽略 SIGHUP 的环境里启动的 collie 被杀后，nettop 收不到 SIGHUP，父进程变成 launchd，在已断开的终端上空转，每个占约 1.4 核。多个残留进程会显著增加系统负载，严重时 node 与 hub 断连，结束残留进程后可恢复。即使在正常运行时，`script` 下的 nettop 也一直占约 80% 的核。现在每次采样跑一次 `nettop -L 1`，耗时约 0.09 秒，网络速率用两次累计值相减得出。启动时 `endStaleNettops` 会结束旧版本留下的这类进程：父进程是 launchd，命令行是旧版本的那组参数。
- **自更新 exec 之后要回收旧子进程**。`syscall.Exec` 换成新版本后进程 ID 不变，旧版本启动的子进程还是它的子进程，但新代码不知道它们，结束后就成了僵尸。`execUpdated` 会带上 `COLLIE_UPDATED`，新进程启动时第一步运行 `reapInherited`，逐个 `wait4` 这些子进程。

验证（`sysmon_darwin_test.go`、`updates_test.go`）：`TestSysmonKilledLeavesNothing` 在忽略 SIGHUP 的子进程里启动采样，`kill -9` 之后确认 10 秒内没有子进程残留；`TestReapInherited` 在 exec 前留一个子进程，确认 exec 后它被回收，没有变成僵尸。

## herdr 和 pane 跨服务重启

Linux 上，Duomu 自动启动的 herdr 优先进入独立的 systemd 用户 scope。单独调用 `setsid` 会更换进程组，但进程仍在原 cgroup，服务默认停止整个 cgroup 时会一起结束。用户 scope 启动失败时，Duomu 仍可直接启动 herdr。安装器生成的 unit 使用 `KillMode=process`，保护直接启动的 herdr 和已在旧 unit 下运行的 pane。重装已有的持久 unit 时，先 `daemon-reload` 应用新配置，再停止服务。只换二进制时，原 unit 的停止策略仍然生效。

同名的旧式 `systemd-run` 临时 unit 在首次迁移时仍按旧配置停止。用 `systemctl --user show <service> -p Transient` 检查要迁移的 `collie-node` 或 `collie-hub`。若返回 `Transient=yes`，请等旧 cgroup 里的工作结束再迁移。

macOS 的 launchd 默认按进程组清理，Duomu 用 `setsid` 启动的 herdr 有独立进程组。
