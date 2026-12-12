package collie

import (
	"net/http"
	"testing"
	"time"
)

func TestReportV2SourceTitleFallbacks(t *testing.T) {
	const (
		pane          = "wA:p1"
		node          = "sample-node"
		nativeSession = "private-native-session"
		nativeTitle   = "检查分页边界"
		taskTitle     = "验证末页"
		topicTitle    = "分页修复"
	)
	for _, tc := range []struct {
		name, summary, task, topic, want string
		paneID, workerSession            string
		cached                           paneSession
	}{
		{
			name: "summary beats session task and topic", summary: "  分页摘要  ",
			paneID: pane, workerSession: nativeSession,
			cached: paneSession{Title: nativeTitle, Session: nativeSession},
			task:   taskTitle, topic: topicTitle, want: "分页摘要",
		},
		{
			name: "remote session title beats task and topic", summary: " \t ",
			paneID: join(pane, node), workerSession: nativeSession,
			cached: paneSession{Title: " " + nativeTitle + " ", Session: nativeSession},
			task:   taskTitle, topic: topicTitle, want: nativeTitle,
		},
		{
			name:   "blank session title falls through to first nonempty task line",
			paneID: pane, workerSession: nativeSession,
			cached: paneSession{Title: " \t ", Session: nativeSession},
			task:   "\r\n \t\r\n  " + taskTitle + "  \r\n第二行", topic: topicTitle, want: taskTitle,
		},
		{
			name:   "session title from reused pane is ignored",
			paneID: pane, workerSession: nativeSession,
			cached: paneSession{Title: nativeTitle, Session: "other-session"},
			task:   taskTitle, topic: topicTitle, want: taskTitle,
		},
		{
			name: "unidentified worker session falls through", paneID: pane,
			cached: paneSession{Title: nativeTitle, Session: nativeSession},
			task:   taskTitle, topic: topicTitle, want: taskTitle,
		},
		{
			name:   "unidentified cached title falls through",
			paneID: pane, workerSession: nativeSession, cached: paneSession{Title: nativeTitle},
			task: taskTitle, topic: topicTitle, want: taskTitle,
		},
		{
			name:          "missing pane and blank task fall through to topic",
			workerSession: nativeSession, cached: paneSession{Title: nativeTitle, Session: nativeSession},
			task: " \t\n ", topic: " " + topicTitle + " ", want: topicTitle,
		},
		{
			name: "missing cache falls through to topic", paneID: pane, workerSession: nativeSession,
			topic: topicTitle, want: topicTitle,
		},
		{
			name:    "blank or missing fields never use internal worker name",
			summary: " ", task: "\n", topic: "\t", want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, instance := newV2ReportFixture(t)
			worker := sp.st.Workers["worker-1"]
			worker.SummaryTitle, worker.Task, worker.Topic = tc.summary, tc.task, tc.topic
			worker.PaneID, worker.Session = tc.paneID, tc.workerSession
			_, machine := split(worker.PaneID)
			cache := &titleCache{at: time.Now(), m: map[string]paneSession{}}
			if tc.cached != (paneSession{}) {
				cache.m[pane] = tc.cached
			}
			installTitleCacheForTest(t, machine, cache)

			status, result := postV2Report(sp, instance, newReportID(t), worker.Name, "回报正文")
			if status != http.StatusOK {
				t.Fatalf("report status %d: %+v", status, result)
			}
			entry := sp.st.Entries[0]
			if got := entry.ReportSource; got == nil || got.Title != tc.want || got.Worker != worker.Name {
				t.Fatalf("source snapshot = %+v, want title %q and worker %q", got, tc.want, worker.Name)
			}
		})
	}
}
