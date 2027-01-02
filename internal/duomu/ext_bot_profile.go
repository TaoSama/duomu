package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	capBotProfile     = "bot_profile"
	maxBotAvatarBytes = 2 << 20
)

func (s *Server) extBotProfile(w http.ResponseWriter, r *http.Request) {
	run := s.currentExt().run(r.PathValue("id"))
	if run == nil || !run.man.has(capBotProfile) || !run.running() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "当前扩展未提供机器人资料编辑"})
		return
	}
	const maxForm = maxBotAvatarBytes + (16 << 10)
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseMultipartForm(maxForm); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无法读取表单，头像不能超过 2 MiB"})
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	var avatar []byte
	if file, _, err := r.FormFile("avatar"); err == nil {
		avatar, err = io.ReadAll(io.LimitReader(file, maxBotAvatarBytes+1))
		if errors.Join(err, file.Close()) != nil || len(avatar) > maxBotAvatarBytes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无法读取头像，头像不能超过 2 MiB"})
			return
		}
	} else if !errors.Is(err, http.ErrMissingFile) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无法读取头像"})
		return
	}
	if name == "" && len(avatar) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请填写机器人名称或选择头像"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	target := extBotTarget{Contribution: run.contribution(), BotID: r.PostFormValue("bot_id")}
	if !target.validFor(run.man) {
		writeJSON(w, 400, map[string]string{"error": "无效的机器人"})
		return
	}
	params := struct {
		extBotTarget
		Name   string `json:"name"`
		Avatar []byte `json:"avatar,omitempty"`
	}{target, name, avatar}
	if err := run.call(ctx, "connector.bot_profile.update", params, nil); err != nil {
		code := http.StatusBadGateway
		message := err.Error()
		var rpcErr *extproto.Error
		if errors.As(err, &rpcErr) {
			if rpcErr.Code == extproto.ErrInvalidParams {
				code = http.StatusBadRequest
			}
			message = rpcErr.Message
		}
		writeJSON(w, code, map[string]string{"error": message})
		return
	}
	if target.BotID != "" {
		run.refreshStatus(ctx)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
