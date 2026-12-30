package duomu

import "strings"

// convPriorWorkNote is for the session taking over a retry by hand after the
// earlier one used tools. Only that session sees it.
const convPriorWorkNote = "这条请求之前交给过另一个会话，它中途断了，可能已经改过文件或做过一部分。先核对现状，做过的不要重复，再接着做完。"

// hideConvPriorWorkNote drops the note from a delivery read back from an agent
// log, before it reaches a chat view, a quote or the search index. What people
// wrote is indented in a delivery, so the same words from them are kept.
func hideConvPriorWorkNote(text string) string {
	if !strings.Contains(text, "[collie] ") {
		return text
	}
	return strings.ReplaceAll(text, "\n"+convPriorWorkNote+"\n", "\n")
}
