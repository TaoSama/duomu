package duomu

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkPersonalToneKey = "personal_tone"
	larkPersonalToneMax = 2000
	larkActionGetTone   = "get_personal_tone"
	larkActionSetTone   = "set_personal_tone"
)

func isLarkPersonalToneAction(name string) bool {
	return name == larkActionGetTone || name == larkActionSetTone
}

func normalizeLarkPersonalTone(raw any) string {
	s, _ := raw.(string)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func validateLarkPersonalTone(raw any) (string, error) {
	s := normalizeLarkPersonalTone(raw)
	if utf8.RuneCountInString(s) > larkPersonalToneMax {
		return "", fmt.Errorf("个人口吻最多 %d 个字", larkPersonalToneMax)
	}
	return s, nil
}

func (h *extHost) larkPersonalTone() string {
	if h == nil {
		return ""
	}
	return normalizeLarkPersonalTone(h.setting(larkxID).Config[larkPersonalToneKey])
}

func larkPersonalToneItem(tone string) []json.RawMessage {
	raw, _ := json.Marshal(map[string]string{larkPersonalToneKey: tone})
	return []json.RawMessage{raw}
}

func (h *extHost) doLarkPersonalToneAction(name string, args map[string]any) (*actionOut, error) {
	switch name {
	case larkActionGetTone:
		tone := h.larkPersonalTone()
		text := tone
		if text == "" {
			text = "（未设置飞书个人口吻）"
		}
		return &actionOut{ActionResult: extproto.ActionResult{
			Text:  text,
			Items: larkPersonalToneItem(tone),
		}}, nil
	case larkActionSetTone:
		rawTone, _ := args["tone"].(string)
		tone, err := validateLarkPersonalTone(rawTone)
		if err != nil {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "%v", err)
		}
		mode, _ := args["mode"].(string)
		mode = strings.ToLower(strings.TrimSpace(mode))
		if mode == "" {
			mode = "replace"
		}
		if mode != "replace" && mode != "append" {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "unsupported mode %q (replace | append)", mode)
		}
		if mode == "append" && tone == "" {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "追加内容不能为空")
		}
		var (
			next      string
			actionErr error
		)
		if _, err := h.configure(larkxID, func(x *ExtSetting) {
			candidate := tone
			if mode == "append" {
				cur := normalizeLarkPersonalTone(x.Config[larkPersonalToneKey])
				switch {
				case cur == "":
					candidate = tone
				case cur == tone:
					candidate = cur
				default:
					candidate = cur + "\n" + tone
				}
			}
			validated, verr := validateLarkPersonalTone(candidate)
			if verr != nil {
				actionErr = extproto.Errorf(extproto.ErrInvalidParams, "%v", verr)
				return
			}
			next = validated
			cfg := maps.Clone(x.Config)
			if cfg == nil {
				cfg = map[string]any{}
			}
			cfg[larkPersonalToneKey] = next
			x.Config = cfg
		}); err != nil {
			return nil, extproto.Errorf(extproto.ErrInternal, "保存飞书个人口吻失败：%v", err)
		}
		if actionErr != nil {
			return nil, actionErr
		}
		text := "已清空飞书个人口吻"
		if next != "" {
			text = "已更新飞书个人口吻：\n" + next
		}
		return &actionOut{ActionResult: extproto.ActionResult{
			Text:  text,
			Items: larkPersonalToneItem(next),
		}}, nil
	default:
		return nil, extproto.Errorf(errRefused, "%s has no action %q", larkxID, name)
	}
}
