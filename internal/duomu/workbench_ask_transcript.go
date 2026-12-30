package duomu

import (
	"path/filepath"
	"strconv"
	"strings"
)

const (
	wbAskPromptIntro       = "Private Workbench question. Send each answer with `duomu reply --re "
	legacyWBAskPromptIntro = "Private Workbench question. Send each answer with `collie reply --re "
)

// Match the delivery envelope before the indented question and module data.
func isWBAskPrompt(text string) bool {
	const event = singleEventMark
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, sessionStartMark) {
		_, rest, ok := strings.Cut(text, "\n"+event)
		if !ok {
			return false
		}
		text = event + rest
	}
	header, ok := strings.CutPrefix(text, event)
	if !ok {
		return false
	}
	line, body, _ := strings.Cut(header, "\n")
	id, _, private := strings.Cut(line, " · "+wbAskSource+" · ")
	n := idNum(id)
	if !private || n <= 0 || id != "t"+strconv.FormatInt(n, 10) {
		return false
	}
	reply, ok := strings.CutPrefix(body, wbAskPromptIntro+wbAskReplyPrefix)
	if !ok {
		reply, ok = strings.CutPrefix(body, legacyWBAskPromptIntro+wbAskReplyPrefix)
	}
	ref, _, closed := strings.Cut(reply, "` and its text on stdin.")
	if !ok || !closed || len(ref) < 26 {
		return false
	}
	return strings.IndexFunc(ref, func(c rune) bool {
		return (c < 'A' || c > 'Z') && (c < '2' || c > '7')
	}) == -1
}

func (s *Server) privateWorkbenchPane(id string) bool {
	sup := s.currentSuper()
	if sup == nil {
		return false
	}
	sup.mu.Lock()
	defer sup.mu.Unlock()
	return sup.privateAskPane == id
}

func (s *Server) workbenchRouterDir() string {
	if s.node {
		return nodeRouterDir()
	}
	if sup := s.currentSuper(); sup != nil {
		return sup.routerDir()
	}
	return ""
}

func (s *Server) isWorkbenchRouterDir(cwd string) bool {
	router := s.workbenchRouterDir()
	if cwd == "" || router == "" {
		return false
	}
	if cwd == router {
		return true
	}
	router, err := filepath.Abs(router)
	if err != nil {
		return false
	}
	canonical, err := filepath.EvalSymlinks(router)
	if err != nil {
		return false
	}
	if cwd == canonical {
		return true
	}
	dir, err := filepath.EvalSymlinks(cwd)
	return err == nil && dir == canonical
}

// Tool calls and results belong to the preceding user message. A truncated
// transcript can begin mid-turn, so wait for the first known user boundary.
func withoutWBAskTurns(messages []*Message, partial bool) []*Message {
	private := partial
	var visible []*Message
	for _, m := range messages {
		if m.Kind == "user" {
			private = isWBAskPrompt(m.Text)
		}
		if !private {
			visible = append(visible, m)
		}
	}
	return visible
}
