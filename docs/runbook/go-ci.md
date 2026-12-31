# Go CI 与增量门禁

## 本地使用

在仓库任意目录运行同一个入口：

```bash
sh scripts/check.sh                         # 全量门禁；internal/duomu 本地四进程并行
sh scripts/check.sh --base origin/main      # 相对目标分支的增量门禁，包含未提交改动
sh scripts/check.sh --base origin/main --plan  # 只输出 JSON 计划，不执行检查
```

前端门禁要求 Node.js 和 npm。首次运行会从 npm 和 Playwright 下载固定版本的测试工具及 Chromium Headless Shell，后续复用本机缓存。构建产物写到临时目录并与 `docs/demo/` 核对。浏览器用临时产物测试消息操作栏，覆盖真实鼠标轨迹、触控命中和相邻消息间距。源码改动后用 `sh scripts/demo.sh` 更新提交里的演示产物。

```bash
sh scripts/check.sh --component frontend       # 语法、设计规则、Node 测试和浏览器用例
sh scripts/check.sh --component frontend-unit  # 不含浏览器用例
sh scripts/check.sh --component browser --shard-index 0 --shard-count 8
sh scripts/check.sh --component browser-daily  # 每天跑一次的版式用例，见下文
```

已安装可用的 Playwright 和 Chromium 时，可传 `COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright` 复用。Linux 首次配置如缺浏览器系统依赖，按 [Playwright 浏览器依赖说明](https://playwright.dev/docs/browsers#install-system-dependencies) 安装 Chromium 依赖。CI 用 `scripts/setup-browser.sh` 准备浏览器，见下文。

浏览器用例统一用 Noto Sans CJK 量中文，CI 会装 `fonts-noto-cjk`。运行前先打印浏览器实际用的中文字体：CI 上不是这套字体就失败；本机不是这套字体时给出警告并继续，失败时再提示一次，因为文字宽度不同，本机的结果可能和 CI 不一致。Debian 和 Ubuntu 用 `sudo apt install fonts-noto-cjk` 安装。用例在临时 HOME 下运行，只装在用户目录里的字体不会生效。逐页检查界面布局的用例（`scripts/test/ui-invariants/`）自带英文字体，不受本机英文字体影响。

`--base` 先取与 `HEAD` 的 merge-base，再比较工作区，因此包含已提交、暂存、未暂存和未跟踪文件。基线无效时直接失败，不自动降级为空计划。无参数始终全量；没有受影响检查时要确认基线是否符合预期。

单独调试一个分片（编号从 0 开始）：

```bash
python3 scripts/go_test_shards.py --package ./internal/duomu --shard-index 0 --shard-count 2 --procs 4
```

## CI 结构

`.github/workflows/go.yml` 在 `main`、`release`、`ship/**`、`ci/**` 的 push、PR 和手动触发时运行。`plan` 输出路径计划，一台机器依次跑 build/vet、前端检查和其他受影响 Go 包，`internal/duomu` 四分片和浏览器用例十分片同时进行；整轮结论为成功才算通过：任何一项失败、超时或取消，整轮都不会是成功，只有不影响检查结果的 `candidate` 例外。GitHub 把跳过的作业也算成功，所以各作业的启动条件逐字登记在 `scripts/test_ci_workflow.py` 的 `CONDITIONS`，改动或新增条件时用例会红，先确认选中的检查不会因此被跳过，再更新登记。

分片和 `plan` 同时启动，先装环境，再用 `scripts/ci_selection.py` 读 `plan` 的结果：没选中就退出，60 秒内读不到就全部跑。整轮重跑只认这一次 `plan` 的结果；只重跑失败的作业时 `plan` 不会再跑，沿用上次的结果。主分支例外，分片等 `plan` 结束再启动（`internal-duomu-main`、`browser-main`，步骤与前者共用），因为主分支多数直接复用已有结果，同时启动会白占机器、挤慢发版。`release` 不跑分片，所以在它上面一旦选中分片（推了不在主分支上的改动，或手动触发），`plan` 直接失败。

其他分支推送后不自动运行，免得占满机器让待合入分支排队。需要时手动触发，或开 PR：

```bash
gh workflow run go.yml --ref 分支名        # Go、前端和浏览器用例，始终全量
gh workflow run web-e2e.yml --ref 分支名   # Web replay
```

Web replay、Android、iOS 和 Release candidate 的自动触发也只限这些分支（`release` 除外），并且仍按改动路径决定跑不跑。手动触发的结果不会被合入后的运行复用，`ship/` 分支的才会。

免费账号同时最多 20 台机器，超出的作业排队。待合入分支一轮检查要几台，看改了什么（全部检查都选中时）：

| 场景 | 开头 | `plan` 结束后最多 |
|---|---|---|
| 只有 Go 检查：分片 14 台，加 `plan`、`candidate`；之后 `plan` 换成 `build`、`larkx` | 16 | 17 |
| 另触发 Web replay（改了 `web/`、`internal/duomu/` 等），多 1 台 | 17 | 18 |
| 另触发 Release candidate（改了 `go.yml` 或发版脚本等），先 1 台，编译完换成 2 台 macOS | 17 | 19 |
| 两者都触发 | 18 | 20 |

- 单独一轮不会超出。
- 另一轮检查同时进行时，后一轮的大部分分片要等前一轮的分片跑完。几分钟内连推几轮时，最后一轮可能多等五分钟以上。
- 发版一般占 5 台，发版相关文件有改动时短暂占 7 台，也可能和检查同时跑。手机端的检查另算。

加分片前先按这张表重算。

- 主分支 push：与它之前最近一个全绿的 `main` 提交比较（`scripts/ci_runs.py`）。前一次 push 失败、取消或还在跑时，它的改动会一起检查。查不到时检查全部。
- `ship/**`、`ci/**` push：与 `origin/<默认分支>` 的 merge-base 比较。
- PR：与目标分支 SHA 的 merge-base 比较。
- 手动触发：不使用增量，始终全量。
- 主分支每个提交各跑各的，互不排队、互不取消，因为任何一个都可能被选去发版；功能分支和 PR 的新运行会取消同一 ref 的旧运行。
- `release` 分支 push 不重复检查，只用来触发发布，见 `docs/runbook/release-branch.md`。

`.github/actions/setup-go` 按 `go.mod` 装 Go，并恢复依赖的源码和编译结果。这份缓存只由 `main` 上的 `go-cache.yml` 写，依赖变化时更新，每天检查一次是否还在；分支只读。以前每个分支各存一份，加起来超过 10 GB 上限，会互相顶掉。缓存键包含 runner 镜像版本，镜像更新后由 `main` 另存一份。缓存不在或没恢复完整时清空重来，只是慢一些。本项目自己的包每次都变，不存。所有 CI 组件和本地入口调用同一组 Python 脚本。

### 每天跑一次的版式用例

只看版式、间距和绘制开销的浏览器用例登记在 `scripts/check.py` 的 `DAILY_BROWSER_TESTS`，由 `.github/workflows/daily-layout.yml` 每天北京时间 03:37 在默认分支上跑一次，也可以手动触发。合入检查不跑它们，只有一种例外：改动了其中某个用例，或它直接引用的文件时，那个用例照跑。多数用例共用的 `activity-log-browser-harness.mjs` 不算，否则等于全跑。

新用例放哪边，看它坏了用户会怎样：会丢内容、发错、误操作、看到不该看的，或者某个操作做不成，放 `BROWSER_TESTS`；只是难看或变慢，放 `DAILY_BROWSER_TESTS`。手机主对话的版式例外，用户最常看，也放 `BROWSER_TESTS`。两边都没登记时检查会失败。

定时运行失败时，GitHub 只给最后修改定时设置的人发邮件。改了版式较多的分支，合入前可手动跑一次：

```bash
gh workflow run daily-layout.yml --ref 分支名
```

### 复用同一代码树的结果

分支 push 时，`plan` 会上传名为 `go-plan-<树 SHA>` 的记录，内容是当次实际选中的检查。它只用来找到那次运行，不代表通过；整轮重跑时用新的覆盖旧的，复用了别处结果的运行记的是什么都没选。之后任何 push（通常是合入主分支）的 Git 树与它完全一致时，`plan` 用 `scripts/ci_reuse.py` 核对原运行：同仓库、同一 workflow、push 触发、整条成功，并且当时选中的检查覆盖这次需要的全部检查。都满足才跳过，运行摘要会给出原运行链接。树有任何差异、记录缺失或过期（保留 7 天）、查询失败时照常检查。PR 和手动触发不复用，需要强制重跑时用手动触发。

### 发布候选

主分支、`release` 和 `ship/` 开头的集成分支 push 时，`candidate` 与检查同时在 Linux 上编译四个平台，产物只作为未签名的 workflow artifact 保存，名称包含预计版本号和提交。这个作业没有任何密钥，失败也不影响检查结果。

发布作业用 `scripts/find_candidate.py` 查出确切的 artifact 编号再下载。来源必须是本仓库上述分支、同一提交的 Go workflow，由 push 触发且整条成功；同一次运行有多个同名候选时不采用。`release.txt` 不在校验和清单里，由这项来源核对保证可信。下载后用 `scripts/release-candidate.sh` 核对版本号、提交、校验和与构建信息，再签名、装包核验，最后才推标签和公开 Release。候选缺失或核对不通过时，发布作业在 macOS 上编译。`release.yml` 会核对两种系统编出的字节一致。

已有可用候选时，后面的 push 不再编译。期间有别的版本占用了预计版本号，或跨过北京时间零点时，下一次 `main` 或 `release` 的 push 会重新编译。

### 浏览器缓存

`.github/actions/setup-browser` 缓存固定版本的 Playwright、Chromium Headless Shell 和所需系统包，缓存键包含 runner 镜像版本。命中时不访问网络。未命中时从 npm、Playwright CDN 和 Ubuntu 软件源安装，每步单次限时 60 秒、最多三次，系统包重试时换用镜像列表里的下一个源。安装后立即写缓存，后面的测试失败不影响下次命中。分支只能读到自己和主分支的缓存。

## 分片与重试

每个分片只编译一次测试程序，再用它枚举顶层 Test、Example 和 Fuzz 用例，按 `scripts/go_test_weights.json` 记录的秒数从长到短依次放进当前最空的一组。组数等于分片数乘以每片进程数，每个用例恰好属于一组，结果与枚举顺序无关。未记录的用例按 0.06 秒计，记录过期只影响均衡，不会漏跑。Benchmark 不因普通 `go test` 而运行，所以不纳入分片。

编译测试时用 `-vet=off`：只要选中 Go 测试，build 组件就会对全仓库运行 `go vet ./...`，已包含 `go test` 默认的检查子集。同时关掉内联、不带调试信息，编译约快三分之一；失败和 panic 的行号不受影响。正式包由 `scripts/release.sh` 另行编译，不用这些参数。

浏览器用例按文件分十片，每片同时跑三个文件，耗时记录在 `scripts/browser_test_weights.json`。日志会打印每个文件和每个测试进程的用时，用来更新这两份记录。每片先跑最长的文件。没有记录的浏览器用例按最长的一条计算并最先开始，跑完打印一条警告，写明实际用时；看到警告就把它补进记录。每片结束时还会列出实际用时和记录相差至少 25% 且至少 15 秒的文件，只提示，不算失败；单轮波动大，连着几轮都列出同一个文件再改，取这几轮的中位数。

多数浏览器用例打开的是脚本已写进 HTML 的页面（`scripts/test/inline-scripts.mjs`），省去每次打开时的约 280 个脚本请求。这只发生在测试自己的页面服务里，网页源码和 `docs/demo/` 不变。`inline-scripts.test.mjs` 核对脚本清单、顺序和内容与原页面一致，`page-scripts-browser.test.mjs` 对照两种打开方式并测脚本加载失败。专看加载过程的用例要用原页面：`installDemoRoute(context, { separateScripts: true })`。

其他受影响 Go 包也通过同一 runner 逐包并发执行，每包为 1/1 单片；无测试包由 other 组件显式传 `--allow-empty` 跳过。`internal/duomu` 不允许空枚举，避免分片器失效时静默漏测。

每组在独立进程和独立数据目录中运行一次，本片全部结束后处理失败：

- 只收集失败事件中的顶层测试名，失败的子测试随所属顶层测试重跑；已通过的顶层用例不重跑。
- 本片所有失败顶层用例合并重跑一次，不重新编译。重试通过则发出 GitHub warning 并留名，但整体不判失败；再次失败则保持失败。
- 没有可识别失败用例，或出现 panic、fatal error、超时、data race、build failed 等包级错误时，不自动重试。
- 分片使用独立测试进程。新增测试不得依赖固定端口、共享临时路径或跨用例执行顺序。

## 飞书扩展测试

全量检查自动准备临时目录。单独运行时，指定一个可写的上游缓存目录，使用装有 pip 的 Python 和 curl。

```bash
LARKX_UPSTREAM="$HOME/.cache/duomu/larkx/$(git hash-object extensions/larkx/duomu-extension.json)" sh scripts/check.sh --component larkx
```

CI 的 `larkx` 作业等 `plan` 选中后才占用一台机器，与其他检查并行。它按 `extensions/larkx/requirements.in` 安装依赖，按扩展清单锁定的提交下载上游文件，缓存命中也逐个核对 SHA-256。测试只加载通过校验的文件，无需登录。没有发现用例或任何用例跳过都会失败。

## 增量规则

飞书测试单独选择。无基线时全跑，有基线时仅在改动 `extensions/larkx/`、扩展协议 `internal/extproto/`、扩展嵌入入口或相关门禁代码（见 `scripts/check.py` 的 `selects_larkx`）时运行。下表的全量范围指 Go 和前端。

| 改动路径 | 执行内容 |
| --- | --- |
| `web/**` 非 Go 文件 | 全量 Go build/vet + 前端语法、设计规则、Node 测试与 Chromium 回归 |
| `*.go` | 全量 Go build/vet + 被改包及模块内全部反向依赖的测试 |
| `go.mod`、`go.sum`、`scripts/**`、`extensions/**`、Go workflow | 全量门禁 |
| 嵌入式模板、未知资源或无法映射到 Go 包的 `.go` 文件 | 全量门禁，避免漏跑 |
| `docs/**`（嵌入二进制页面除外）、根目录 Markdown、`.claude/**` | 跳过此门禁 |
| `android/**`、`ios/**`、其他平台 workflow | 跳过此门禁，由对应平台检查负责 |

只要混入需要全量的路径，就按全量执行。平台文件与普通 Go 文件同时改动时，普通 Go 规则仍然生效。

## 脚本自测

全量门禁和 CI build 组件都会运行：

```bash
python3 -m unittest discover -s scripts -p 'test_go_ci.py' -v
python3 -m unittest discover -s scripts -p 'test_find_candidate.py' -v
python3 -m unittest discover -s scripts -p 'test_ci_workflow.py' -v
```

覆盖路径分类、反向依赖、分片完整性与稳定性、JSON 失败解析，并用临时 Go 模块实测 flaky 重试和持续失败。临时模块由测试自动清理。
