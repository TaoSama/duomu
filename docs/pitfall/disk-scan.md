# 磁盘扫描

## 端点审核会拖慢 macOS 上的目录扫描

在启用了端点审核的 macOS 上，自编译程序打开和读取目录可能需要等待审核。用同一目录树比较遍历方式和并发数，记录 real 与 sys 的差异。

- 同一段 fts 遍历自己编译后要 61 秒，Apple 的 `find` 只要 7.8 秒。real 远大于 sys，时间花在等待上。
- 单个 getattrlistbulk 遍历：open 平均约 150 µs，每读一次目录约 200 µs。
- 并发 1/2/4/8/12 时整棵 home 分别用 53/21/11/7.0/9.9 秒，8 最稳。

所以在 Mac 上：

- **每个目录的 open 次数是第一成本。** 不要每批都从根把祖先目录逐级重开一遍（这一项曾占 78% 的时间）。darwin 用 `fcntl(F_GETPATH)` 比对内核记录的当前路径，对不上才逐级重开（`internal/duomu/disk_scan_read_darwin.go`）。
- **吞吐靠并发数**，worker 数在 `disk_scan_read_*.go` 里按平台设置。
- **一个大根会拖住整次扫描**。基准中最大的根目录耗时接近其余 job 的三倍。有空闲槽时把子目录 fork 出去，父目录读完自己的列表后再 join（`internal/duomu/disk_scan_fork.go`）。helper 定期发布部分合计，父目录在等待 join 时继续采样，所以进度和截止时的回退快照都包含还没 join 的子树。
- **描述符按 walker 数 × 目录深度增长。** 测量时记录 launchd 的软限制和硬限制。Go 运行时会尝试提高软限制，实际可用上限受系统和硬限制约束。如果硬限制本身很低，`diskScanSlots` 按限制减少 walker 数。open 返回 EMFILE 时停止 fork，先 join 当前目录的 fork 再重试。慢 open 的 helper 遇到 EMFILE 时也停止 fork，等拿到槽位（说明有 walker 扫完、还回了描述符）后从根重开一次。
- 用 getattrlistbulk 一次取回名字和分配大小，就不用逐个文件 stat。压缩文件、dataless 占位文件和 firmlink 仍走 fstatat，结果与 stat 一致（`internal/duomu/disk_bulk_darwin.go`）。
- dataless 目录（被 iCloud 或其他文件提供者移出的目录）不要打开：读它的目录项会让提供者把内容下载回来。

自己写的基准跑出来的数字，与 collie node（launchd 拉起）的实际表现可能差好几倍。比较前后版本时，要在同一台机器、同一种启动方式下对比。

## 隐私授权弹窗会让读取一直卡住

launchd 拉起的 collie 第一次读到受 TCC 保护的目录（Desktop、Documents、Downloads、Pictures、Music、Movies、iCloud Drive、照片、其他 App 的容器）时，macOS 会弹授权框，open 要等人点完才返回，可能卡上几分钟。当扫描卡在这些目录时，后续请求可能一直返回「正在扫描」。终端里的进程沿用终端的权限，测不出这个问题。

- 心跳判卡死：job 和 fork 各在自己的 goroutine 里跑，每处理一条和每次采样都发心跳。超过 `diskStallLimit`（10 秒）没进展就放弃这棵子树，已扫到的部分合计保留，扫描照常结束，并打一行 log。walker 会记下自己正在处理的目录，只把真正卡住的那个目录记为无法读取，记进 `diskStalledPaths`。系统调用返回之前，后续扫描都跳过这个目录，不会把整个 `~/Library` 跳掉。截止之后才放弃的（阈值 1 秒）不算无法读取。代码在 `internal/duomu/disk_scan_stall.go`。
- 放弃时把 walker 的槽位还给本次扫描，卡住的 walker 不占并发。
- 只有当前还卡着的目录才延后：所在的根在之后的扫描里排到最后。被放弃的 walker 返回（通常是人点了授权）后就移除记录，按常规顺序扫，避免 Documents 每次都被排到扫描时限之后。记录只在内存里。
- iCloud Drive（`Library/Mobile Documents`）、`Library/CloudStorage`、`Library/Group Containers` 和照片容器在 Mac 上作为独立的根（`internal/duomu/disk_scan_read_darwin.go`）。`Library/Containers` 本来就是独立的根。
- 被放弃的 walker 可能活得比扫描还久，所以 job 和 fork 各自 dup 一份根目录描述符，不会用到扫描已经关掉的那份。

## 受保护目录多了，等待会排队吃光时限

在同一目录树上用未获授权的服务进程复现，并分别记录普通目录与受保护目录的 open 延迟。普通目录约 1 毫秒以内，受保护目录的调用可能等数秒才返回，常见错误为 EINTR 或 EPERM。多个等待会占满 walker 槽位，父目录逐个打开子项还会增加排队时间。无人处理授权弹窗时，node 最多等 10 秒就放弃该子树。

- open 超过 `diskOpenWait`（20 毫秒）还没返回，walker 就不再等：子目录交给一个不占槽位的 fork，open 返回后再拿槽位扫；job 根目录等待期间把槽位还回去（`internal/duomu/disk_scan_open.go`）。job goroutine 数是槽位的 4 倍，几个 job 都在等也不会把调度堵住。这类 helper 从 fork 到扫完，总数不超过 `diskPendingOpens`（1024），也不超过剩余描述符的四分之一。受保护目录多时，较低的挂起上限会让等待重新排队，增加扫描耗时。
- 只在 macOS 上这样开目录（`openDiskChildWithin`，`internal/duomu/disk_scan_read_darwin.go`）。每次 open 多一次 dup、一个 goroutine 和一个计时器，在 Linux 基准中慢 8%–18%，而 Linux 没有这种等待，所以直接同步 open。
- 内联扫完的目录如果还有 fork 没结束，就整体交给 helper 去 join（`detach`，`internal/duomu/disk_scan_fork.go`），父目录接着列兄弟项。否则每个容器都要等它的 `Data` 返回。
- 同机同目录树对照中，修复后约 11 秒扫完，修复前到 120 秒仍未结束。用不含受保护目录的目录树作对照时，前后用时基本一致。
- 用 `du -x -k -s` 作对照，扫描普通目录时，按子目录分成 8 路后约为单路耗时的三成，和扫描器持平。扫描含受保护目录的树时，串行 `du` 的耗时约是扫描器的 17 倍。
- 探针要注意：不要用 `os.NewFile` 包装借来的描述符取路径。被 GC 回收时 finalizer 会关掉它，扫描随后报大量 EBADF，看起来像丢了整棵子树。

## 扫描和请求时限

目录扫描最多 120 秒，hub 等 node 流最多 130 秒，浏览器等整个请求最多 140 秒。后两层留出的时间用于建立连接、保存结果和传输最终帧。扫描期间每 750 毫秒采样，浏览器用样本里的已用时间更新进度条。
