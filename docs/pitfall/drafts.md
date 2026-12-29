# 输入框草稿

- 页面离开时 IndexedDB 的写入多半来不及提交。`pagehide` 和切后台时，没保存的字同步写进 localStorage，下次打开、Hub 确认账号后再并入已保存的草稿（`web/app-composer-drafts.js` 的 `stage` / `claimStagedDrafts`）。打字时不写。
- 键名：`duomu.draft-staged.<标签页>.<草稿>` 是暂存，带账号；`duomu.draft-account` 是上次确认的账号（`/api/session` 的 `principal`）。
- 账号没确认时（登录信息慢、失败或刚失效），暂存记在上次的账号名下并标为不确定。换人登录时，确定是别人的删掉，不确定的不显示、留 7 天，等原账号回来。退出登录不删。
- 刷新会掐断没回来的请求，看起来和「没有收到确认」一样，而且可能早于 `pagehide`。带卡片或附件的消息收到不明结果后要等一下再清草稿，否则刷新会把草稿清掉。
- 测试别用停掉 IndexedDB 的办法模拟离开页面，那样测不到写进 IndexedDB 的内容会不会给下一个账号看到。
