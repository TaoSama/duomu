package duomu

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
)

// transcriptQuery is a lightweight pointer to a user turn outside the loaded view.
type transcriptQuery struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
}

type transcriptQueryPage struct {
	Queries    []transcriptQuery `json:"queries"`
	Generation string            `json:"generation"`
}

func compactQueryPreview(text string) string {
	text = oneLine(text)
	const limit = 160
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

func readEarlierQueries(ctx context.Context, path, format string, before int64, ordinary bool, cwd ...string) ([]transcriptQuery, error) {
	msgs, _, err := readEarlier(ctx, path, format, before, earlierPage, ordinary, cwd...)
	if err != nil {
		return nil, err
	}
	queries := make([]transcriptQuery, 0)
	for _, msg := range msgs {
		if msg.Kind != "user" || msg.compact {
			continue
		}
		text := compactQueryPreview(msg.Text)
		if text != "" {
			queries = append(queries, transcriptQuery{At: msg.at, Text: text})
		}
	}
	return queries, nil
}

// earlierPage is how many older messages one "load earlier" brings.
const earlierPage = 120

func queryOffset(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	return n
}

func earlierGeneration(w http.ResponseWriter, path, format, failText string) (string, bool) {
	generation, err := sourceGeneration(path, format)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeJSON(w, 500, map[string]string{"error": failText})
		return "", false
	}
	return generation, true
}

func writeEarlier(w http.ResponseWriter, r *http.Request, path, format string, before int64, ordinary bool, cwd ...string) {
	generation, ok := earlierGeneration(w, path, format, "读取会话记录失败")
	if !ok {
		return
	}
	want := r.URL.Query().Get("generation")
	changed := func() { writeJSON(w, 409, map[string]string{"error": "会话记录已变化"}) }
	if want != "" && want != generation {
		changed()
		return
	}
	if r.URL.Query().Get("queries") == "1" {
		writeQueryEarlier(w, r, path, format, before, ordinary, generation, cwd...)
		return
	}
	msgs, cursor, err := readEarlier(r.Context(), path, format, before, earlierPage, ordinary, cwd...)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "读取更早的消息失败"})
		return
	}
	current, ok := earlierGeneration(w, path, format, "读取会话记录失败")
	if !ok {
		return
	}
	if current != generation {
		changed()
		return
	}
	if msgs == nil {
		msgs = []*Message{}
	}
	writeJSON(w, 200, transcriptPage{Messages: msgs, Earlier: cursor, Generation: generation})
}

func writeQueryEarlier(w http.ResponseWriter, r *http.Request, path, format string, before int64, ordinary bool, generation string, cwd ...string) {
	queries, err := readEarlierQueries(r.Context(), path, format, before, ordinary, cwd...)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "读取更早的消息失败"})
		return
	}
	current, ok := earlierGeneration(w, path, format, "读取更早的消息失败")
	if !ok {
		return
	}
	if current != generation {
		writeJSON(w, 409, map[string]string{"error": "会话记录已变化"})
		return
	}
	writeJSON(w, 200, transcriptQueryPage{Queries: queries, Generation: generation})
}

func hasInitialUserTurns(msgs []*Message) bool {
	users := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Kind == "user" && !msgs[i].compact && !msgs[i].wbHidden {
			users++
			if users == minInitialUserTurns {
				return true
			}
		}
	}
	return false
}
