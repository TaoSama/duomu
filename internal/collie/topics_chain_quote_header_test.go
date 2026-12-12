package collie

import "testing"

func TestChatQuoteEntryIDsWithMachineField(t *testing.T) {
	chatBlock := "[引用 2] 聊天消息 e37946 · Collie · 17:47\n> 条件任务 / 自动任务"
	cases := map[string]string{
		"legacy header":   "[引用 1] devbox:~/notes.md · 第 1–2 行 · 版本 3f9a1c2（17:47 读取）\n> 文本\n\n",
		"machine id":      "[引用 1] devbox:~/notes.md · 第 1–2 行 · 版本 3f9a1c2 · 机器 devbox（17:47 读取）\n> 文本\n\n",
		"cross-hub id":    "[引用 1] devbox:~/notes.md · 第 1–2 行 · 版本 3f9a1c2 · 机器 node-a!hub-a（17:47 读取）\n> 文本\n\n",
		"remote local id": "[引用 1] hub-a:~/notes.md · 第 1–2 行 · 版本 3f9a1c2 · 机器 !hub-a（17:47 读取）\n> 文本\n\n",
		"section quote":   "[引用 1] devbox:~/notes.md · 「结果」一节 · 版本 3f9a1c2（预览） · 机器 devbox（17:47 读取）\n> 文本\n\n",
	}
	for name, fileBlock := range cases {
		t.Run(name, func(t *testing.T) {
			got := chatQuoteEntryIDs(fileBlock + chatBlock)
			if len(got) != 1 || got[0] != "e37946" {
				t.Fatalf("chatQuoteEntryIDs = %v, want [e37946]", got)
			}
		})
	}

	// A machine-field file quote on its own has no chat id to recover.
	if got := chatQuoteEntryIDs(cases["machine id"] + "> 文本"); got != nil {
		t.Fatalf("file-only chain = %v, want nil", got)
	}
}

// A new-format file quote followed by a chat quote must still let topic
// inheritance walk through the chat entry after the file block is skipped.
func TestTopicInheritanceAcrossMachineFieldFileQuote(t *testing.T) {
	root := &Entry{ID: "e37946", Role: "collie", Thread: mainThread, Topic: "topic-a"}
	text := "[引用 1] devbox:~/notes.md · 第 1–2 行 · 版本 3f9a1c2 · 机器 node-a!hub-a（17:47 读取）\n" +
		"> 文本\n\n" +
		"[引用 2] 聊天消息 e37946 · Collie · 17:47\n> 条件任务 / 自动任务\n\n" +
		"新文件引用和聊天引用一起发"
	start := &Entry{ID: "e38002", Role: "user", Thread: mainThread, Text: text}
	lookup := func(id string) *Entry {
		if id == "e37946" {
			return root
		}
		return nil
	}
	walk := walkTopicAncestors(start, lookup, nil)
	if !walk.resolved || walk.topic != "topic-a" {
		t.Fatalf("walk = %+v, want resolved topic topic-a", walk)
	}
}
