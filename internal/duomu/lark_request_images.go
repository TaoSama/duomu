package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const larkOwnerImageFallback = `如果任务需要查看图片，先读取本次投递的图片附件。若只有图片占位或附件不可读，可用已获授权的 Lark CLI 用户身份回拉。用 lark-cli im +messages-search 按当前会话和触发消息正文定位原消息，再用 lark-cli im +messages-mget --download-resources 读取触发消息及其引用的附件。只读当前请求相关消息。Lark CLI 使用开放平台消息 ID，无法定位或无权限时说明卡点。
`

func (d larkDelivery) writeRequestImages(b *strings.Builder) {
	for _, path := range d.imagePaths {
		fmt.Fprintf(b, "  附件：%s\n", larkPromptData(path))
	}
	if d.imagesUnavailable {
		b.WriteString("  （部分飞书附件未能复制到当前执行机器）\n")
	}
}

// larkRequestImages is called after delivery authorization. The paths come
// from saved attachments, never from message text or from a caller's input.
func (sp *Super) larkRequestImages(ctx context.Context, machine string, paths []string) ([]string, bool) {
	if machine == "" || len(paths) == 0 {
		return paths, false
	}
	client, err := sp.s.herdr.Client(machine)
	if err != nil {
		log.Printf("larkx: open node connection for request images: %v", err)
		return nil, true
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var local []string
	for _, path := range paths {
		copied, err := copyLarkRequestImage(ctx, client, path)
		if err != nil {
			log.Printf("larkx: copy request image: %v", err)
			continue
		}
		local = append(local, copied)
	}
	return local, len(local) != len(paths)
}

// A remote upload may outlast a conversation permission change. Retry the
// journaled request through the regular gate if its authorized mode changed.
func (sp *Super) larkImageDeliveryCurrent(target string, t *Trigger, sent larkDelivery) bool {
	return sp.larkImageDeliveryCurrentWithApproval(target, t, sent, larkTicketApprovalDecision{})
}

func (sp *Super) larkImageDeliveryCurrentWithApproval(target string, t *Trigger, sent larkDelivery, approval larkTicketApprovalDecision) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	policy, err := sp.draftPolicyTriggerLocked(t)
	if err != nil || policy == nil {
		sp.finishDeliveryLocked(target, []*Trigger{t}, true, "")
		return false
	}
	current, allowed := sp.larkDeliveryLockedWithSnapshot(policy, nil)
	if allowed && sent.ticketApproval {
		if _, ok := sp.applyLarkTicketApprovalLocked(policy, &current, approval); !ok {
			allowed = false
		}
	}
	if t.Status == "queued" && allowed && current.mode == sent.mode &&
		current.ticketApproval == sent.ticketApproval &&
		current.ticketApprovalDept == sent.ticketApprovalDept {
		return true
	}
	sp.finishDeliveryLocked(target, []*Trigger{t}, true, "")
	return false
}

func copyLarkRequestImage(ctx context.Context, client *http.Client, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	query := url.Values{"name": {filepath.Base(path)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node/api/uploads?"+query.Encode(), file)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("node upload returned %s", resp.Status)
	}
	var result struct{ Path string }
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if !filepath.IsAbs(result.Path) {
		return "", fmt.Errorf("node upload returned no absolute file path")
	}
	return result.Path, nil
}
