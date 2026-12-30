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

const larkOwnerImageFallback = `If the task needs images, read the image attachments on this event first. If you see only placeholders or can't read the files, you may fetch them as the authorized Lark CLI user. Find the original message by chat and message text with lark-cli im +messages-search. Then read the attachments on it and on the messages it quotes with lark-cli im +messages-mget --download-resources. Read only messages related to this request. Lark CLI uses Open Platform message IDs. If you can't locate the message or lack permission, say what blocked you.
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
	return sp.larkImageDeliveryCurrentBatch(target, []*Trigger{t}, sent)
}

func (sp *Super) larkImageDeliveryCurrentBatch(target string, list []*Trigger, sent larkDelivery) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, t := range list {
		current, allowed := sp.larkDeliveryLocked(t)
		if t.Status != "queued" || !allowed || current.mode != sent.mode {
			sp.finishDeliveryLocked(target, list, true, "")
			return false
		}
	}
	return true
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
