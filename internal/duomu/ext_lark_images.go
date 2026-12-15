package duomu

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const (
	capSendImages      = "send_images"
	capSendFiles       = "send_files"
	larkImageMost      = 10 << 20
	larkImageBatchMost = 20 << 20
)

func larkImageReply(thread, to string, files int) bool {
	ext, _, ok := channelOf(thread)
	return files > 0 && (to == larkxID || (to == "" && ok && ext == larkxID))
}

var errLarkOtherFiles = errors.New("飞书扩展当前版本只支持文字和图片，文件发送需要更新扩展")

// validateLarkMedia runs before the outbox takes ownership of staged uploads.
// The detected MIME is authoritative, including when the browser resized or
// converted the original file before uploading it. Non-image files pass only
// when the running extension declared the send_files capability.
func (h *extHost) validateLarkMedia(files []sendFile, allowFiles bool) error {
	var imageTotal int64
	for i := range files {
		f := &files[i]
		head, size, err := h.larkImageHeader(*f)
		if err != nil {
			return err
		}
		mime := http.DetectContentType(head)
		isImage := strings.HasPrefix(mime, "image/") || strings.HasPrefix(f.Mime, "image/")
		if !isImage {
			if !allowFiles {
				return errLarkOtherFiles
			}
			if size == 0 {
				return fmt.Errorf("不能发送空文件：%s", uploadName(f.Name))
			}
			f.Mime = mime
			continue
		}
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return fmt.Errorf("飞书仅支持 PNG、JPEG、GIF 和 WebP 图片，或图片内容已损坏")
		}
		if size > larkImageMost {
			return fmt.Errorf("单张飞书图片不能超过 %d MiB", larkImageMost>>20)
		}
		imageTotal += size
		if imageTotal > larkImageBatchMost {
			return fmt.Errorf("一次发送的飞书图片合计不能超过 %d MiB", larkImageBatchMost>>20)
		}
		f.Mime = mime
	}
	return nil
}

func (h *extHost) larkImageHeader(f sendFile) ([]byte, int64, error) {
	if f.ID == "" {
		b, err := base64.StdEncoding.DecodeString(f.Data)
		return b[:min(len(b), 512)], int64(len(b)), err
	}
	path, ok := h.stagedPath(f.ID)
	if !ok {
		return nil, 0, fmt.Errorf("附件不可用：%s", uploadName(f.Name))
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	header, readErr := io.ReadAll(io.LimitReader(file, 512))
	info, statErr := file.Stat()
	if err := errors.Join(readErr, statErr, file.Close()); err != nil {
		return nil, 0, err
	}
	return header, info.Size(), nil
}
