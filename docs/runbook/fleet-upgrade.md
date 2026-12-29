# 升级所有电脑和 hub

`scripts/deploy_fleet.py` 把节点、备站和主站升到一个已发布的版本。它只调用 hub 的 HTTP API，每个程序都在原进程内换成新版，不重启系统服务。

## 用法

地址和 token 文件通过参数或环境变量传入：

| 参数 | 环境变量 | 内容 |
| --- | --- | --- |
| `--hub`、`--token-file` | `DUOMU_DEPLOY_HUB`、`DUOMU_DEPLOY_TOKEN_FILE` | 主站地址和 token 文件，必填 |
| `--standby`、`--standby-token-file` | `DUOMU_DEPLOY_STANDBY`、`DUOMU_DEPLOY_STANDBY_TOKEN_FILE` | 备站，没有就不传 |
| `--public-url` | `DUOMU_DEPLOY_URL` | 公网地址，用来核对静态文件 |

```bash
python3 scripts/deploy_fleet.py "$V" --dry-run   # 只检查，不改动
python3 scripts/deploy_fleet.py "$V"
```

## 步骤

1. **预检**。所有电脑在线，版本不高于目标，备站仍是备站。
2. **下载和备份同时进行**。每台电脑下载、校验并试跑新版，但不切换。主站同时做一次在线冷备，由冷备电脑验完才算完成。任何一项失败就停下，此时还没有程序重启。
3. **切换节点**。Router 所在电脑以外的节点一起切换，全部上线后再切 Router 所在电脑。切它之前等 Router 的队列、交接和做梦结束，最多 10 分钟。
4. **切换备站，再切换主站**。
5. **核对**。电脑名单不变、全部在线且版本正确，Router 回到原窗格，公网静态文件和主站一致。

每一步都轮询实际状态，满足就往下走。结束时输出各步用时。

## 例外情况

- 没开冷备时，先自己做好备份并验证，再加 `--backup-done`。
- 从没有 `/api/update/stage` 的旧版本升级时会报 404 并停下。加 `--allow-direct` 后，这些电脑在切换时才下载。只有第一次需要。
- 中途失败可以原样重跑，已经是目标版本的电脑会跳过。

| 退出码 | 含义 |
| --- | --- |
| 0 | 完成 |
| 10 | Router 一直忙 |
| 20 | 某台电脑或网络没有答复，或下载、备份失败 |
| 30 | 预检或最终核对不通过 |

退出码不是 0 时先看 `/api/version` 里各台电脑的版本，再决定重跑还是回退。脚本不会自动降级。
