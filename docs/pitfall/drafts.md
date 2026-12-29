# 输入框草稿

- 页面离开时 IndexedDB 的写入多半来不及提交。`pagehide` 和切后台时，没保存的字同步写进 localStorage，下次打开、Hub 确认账号后再并入已保存的草稿（`web/app-composer-drafts.js` 的 `stage` / `claimStagedDrafts`）。打字时不写。
- 键名：`duomu.draft-staged.<标签页>.<草稿>`，记着这一页自己的账号（`web/app-account.js` 的 `draftOwner`）。写之前核对设备当前的归属 `duomu.kept-account`，已经换人就不写。
- 退出登录保留，同一个人再登录能恢复。换人登录一律删掉，不留拿不准的。
- 带卡片或附件的消息送出前，存盘的草稿是「没送出的消息 + 输入框里的内容」（`storedDraft`），不要直接拿输入框覆盖。
- 输入法组字期间不存半截拼音，草稿停在组字前的文字，组字结束再存。
- 刷新会掐断没回来的请求，看起来和「没有收到确认」一样，而且可能早于 `pagehide`。带卡片或附件的消息收到不明结果后要等一下再清草稿，否则刷新会把草稿清掉。
- 测试别用停掉 IndexedDB 的办法模拟离开页面，那样测不到写进 IndexedDB 的内容会不会给下一个账号看到。
