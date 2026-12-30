package duomu

import (
	"log"

	"github.com/TaoSama/duomu/internal/extproto"
)

func larkChatRequest(t *Trigger) bool {
	return t != nil && t.Source == larkSource && t.LarkRequest != nil && !t.LarkRequest.OtherTrigger && !isLarkDocTrigger(t) && t.WatchReplyMode == ""
}

// A failure notice is progress, not a final answer. It has no model footer
// and leaves the owner free to retry the original request from Duomu.
func (sp *Super) notifyLarkNoAnswer(request *Trigger) {
	if !larkChatRequest(request) || sp.s.ext == nil {
		return
	}
	_, conv, _ := channelOf(request.Thread)
	answered, err := hasActiveTriggerAnswerExec(sp.db, conv, request.ID)
	if err != nil {
		log.Printf("lark: check answer for %s: %v", request.ID, err)
		return
	}
	if answered {
		return
	}
	if _, err := sp.s.ext.sendOut(request.Thread, "这次模型没有回答，可以换个说法再试。", extproto.KindProgress, runInfo{}, request.ID); err != nil {
		log.Printf("lark: queue no-answer notice for %s: %v", request.ID, err)
	}
}
