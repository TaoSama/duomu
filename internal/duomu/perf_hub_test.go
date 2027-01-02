package duomu

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const (
	perfHubToken   = "perf-hub-test-token"
	perfConvs      = 1600
	perfDeepConvs  = 60
	perfDeepMsgs   = 80
	perfTasks      = 160
	perfDoneTasks  = 80
	perfWorkers    = 320
	perfLivePanes  = 60
	perfEntries    = 600
	perfTimers     = 60
	perfProjects   = 8
	perfTopics     = 48
	perfMutatePath = "/__perf/mutate"
)

// TestPerfHub serves a hub full of synthetic data for the browser benchmarks
// in scripts/bench. It runs until interrupted and is skipped unless
// DUOMU_PERF_ADDR is set. DUOMU_PERF_WEB serves another checkout's web/, so
// two front ends can be compared over the same backend and data.
func TestPerfHub(t *testing.T) {
	addr := duomuEnv("PERF_ADDR")
	if addr == "" {
		t.Skip("set DUOMU_PERF_ADDR")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("DUOMU_HOME", dir)
	t.Setenv("COLLIE_HOME", dir)
	f := newFakeHerdr(t)
	srv := &Server{herdr: newHerdr("", "perf", dir), token: perfHubToken, home: dir, web: web.FS, dataDir: dir}
	srv.herdr.local.conn.dial = f.dial
	if root := duomuEnv("PERF_WEB"); root != "" {
		srv.web = os.DirFS(root)
	}
	sp, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.setSuper(sp)
	defer func() { sp.releaseHubLiveLock(); sp.db.Close() }()
	srv.setExt(newExtHost(srv, sp, dir))
	sp.wb.ext = srv.currentExt()
	srv.auths = newAuth(sp.db, perfHubToken)
	srv.wbGate = newWBGate()
	if srv.kbPlacement, err = newKBPlacement(srv, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.currentExt().configure(featureWorkbench, func(x *ExtSetting) { x.Enabled = duomuEnv("PERF_WORKBENCH") != "0" }); err != nil {
		t.Fatal(err)
	}
	seedPerfHub(t, sp, f)

	var delay atomic.Int64
	routes := srv.Routes()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /__perf/latency", func(w http.ResponseWriter, r *http.Request) {
		ms, err := strconv.Atoi(r.URL.Query().Get("ms"))
		if err != nil || ms < 0 {
			http.Error(w, "ms must be a non-negative integer", http.StatusBadRequest)
			return
		}
		delay.Store(int64(ms))
	})
	var revision atomic.Int64
	mux.HandleFunc("POST "+perfMutatePath, func(w http.ResponseWriter, r *http.Request) {
		marker := fmt.Sprintf("PERF-CHANGE-%d", revision.Add(1))
		if err := mutatePerfHub(sp, r.URL.Query().Get("kind"), marker); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"marker": marker})
	})
	// One round trip per request; browsers without network emulation see the
	// same latency as the ones that have it.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if ms := delay.Load(); ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		routes.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- hs.Serve(ln) }()
	fmt.Printf("perf hub ready: http://%s cookie %s=%s\n", ln.Addr(), cookieName, perfHubToken)
	select {
	case <-stop:
		hs.Close()
		<-served
	case err := <-served:
		t.Fatal(err)
	}
}

func seedPerfHub(t *testing.T, sp *Super, f *fakeHerdr) {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	projects := make([]taskProject, perfProjects)
	for i := range projects {
		projects[i] = taskProject{ID: fmt.Sprintf("perf:project-%d", i), Name: fmt.Sprintf("sample-%d", i)}
	}
	must(t, os.MkdirAll(filepath.Join(sp.memDir(), "tasks", "done"), 0o700))
	statuses := []string{"working", "idle", "blocked", "done"}

	sp.mu.Lock()
	for i := range perfWorkers {
		w := &Worker{Name: fmt.Sprintf("sample-worker-%03d", i), Kind: "claude", Cwd: "/tmp/sample",
			Project: &projects[i%perfProjects], Task: perfText(i, 3), Thread: mainThread, CreatedBy: "router",
			CreatedAt: now.Add(-time.Duration(i) * 7 * time.Minute), Status: "done",
			Topic: perfTopic(i), LastReport: perfText(i+1, 4), ReportAt: now.Add(-time.Duration(i) * time.Minute)}
		if i < perfLivePanes {
			ws := fmt.Sprintf("w%d", i+1)
			w.PaneID, w.WorkspaceID, w.Status = f.add(ws, w.Name, w.Name, "claude", w.Cwd), ws, statuses[i%3]
			f.panes[w.PaneID].status = w.Status
		} else {
			w.Ended, w.EndedAt = true, w.CreatedAt.Add(time.Hour)
		}
		sp.st.Workers[w.Name] = w
	}
	for i := range perfEntries {
		role := "collie"
		if i%3 == 0 {
			role = "user"
		}
		e := &Entry{ID: sp.st.nextID("e"), Role: role, Thread: mainThread, Topic: perfTopic(i / 4),
			Text: perfMarkdown(i), At: now.Add(-time.Duration(perfEntries-i) * 4 * time.Minute)}
		if role == "collie" && i > perfEntries-30 && i%10 == 1 {
			e.Options = []string{"继续", "先停一下"}
		}
		sp.appendEntryLocked(e)
	}
	must(t, sp.advanceMainChatReadLocked(sp.mainRead.Latest))
	for i := range perfTimers {
		sp.st.Timers = append(sp.st.Timers, &Timer{ID: fmt.Sprintf("m%d", i+1), Spec: "every 2h", Thread: mainThread,
			Title: fmt.Sprintf("示例定时 %d", i+1), Text: perfText(i, 2), NextRun: now.Add(time.Duration(i+1) * time.Hour),
			Enabled: true, Paused: i%5 == 0, CreatedAt: now.Add(-24 * time.Hour)})
	}
	var followups []*TaskFollowup
	task := func(i int, done bool) {
		name := fmt.Sprintf("tasks/sample-task-%03d.md", i)
		status := &TaskFollowup{CreatedAt: now.Add(-time.Duration(i) * 11 * time.Minute), Status: "working",
			Projects: []taskProject{projects[i%perfProjects]}, LastProgressAt: now.Add(-time.Duration(i) * time.Minute), Version: 1}
		if done {
			name = fmt.Sprintf("tasks/sample-done-%03d.md", i)
			status.Outcome, status.Status = taskOutcomeDone, "done"
			status.ClosedAt = now.Add(-time.Duration(i) * time.Second)
		} else {
			w := sp.st.Workers[fmt.Sprintf("sample-worker-%03d", i)]
			status.Worker, status.WorkerCreated = w.Name, w.CreatedAt
		}
		status.Path = name
		file := name
		if done {
			file = taskArchivePath(name)
		}
		must(t, os.WriteFile(filepath.Join(sp.memDir(), file), []byte(perfTask(name, i)), 0o600))
		sp.st.TaskFollowups[name] = status
		followups = append(followups, status)
	}
	for i := range perfTasks {
		task(i, false)
	}
	for i := range perfDoneTasks {
		task(i, true)
	}
	must(t, sp.persistTaskFollowupsSilentLocked(followups))
	sp.changed()
	sp.mu.Unlock()

	st := sp.s.currentExt().store
	st.mu.Lock()
	defer st.mu.Unlock()
	tx, err := st.db.Begin()
	must(t, err)
	defer tx.Rollback()
	kinds := []string{"dm", "group", "group"}
	for i := range perfConvs {
		at := now.Add(-time.Duration(i) * 3 * time.Minute)
		c := &InboxConv{ID: fmt.Sprintf("larkx:sample-chat-%04d", i), Ext: larkxID, Chat: fmt.Sprintf("sample-chat-%04d", i),
			Name: fmt.Sprintf("示例会话 %04d", i), Kind: kinds[i%3], LastAt: at, Preview: perfText(i, 1), Handler: "collie",
			On: i%9 == 0, Muted: i%4 == 0, AtMe: i%50 == 0, Pinned: i < 5}
		if i%6 == 0 {
			c.Unread = i%17 + 1
			c.AppUnread = c.Unread
		}
		st.convs[c.ID] = c
		must(t, putInboxConv(tx, c))
		n := 3
		if i < perfDeepConvs {
			n = perfDeepMsgs
		}
		for k := range n {
			m := InboxMsg{ID: fmt.Sprintf("sample-%d-%d", i, k), Conv: c.ID, At: at.Add(-time.Duration(n-1-k) * time.Minute),
				Sender: fmt.Sprintf("sample-user-%d", k%7), SenderName: fmt.Sprintf("示例成员 %d", k%7), Mine: k%5 == 0, Text: perfText(i+k, 1+k%4)}
			b, err := json.Marshal(m)
			must(t, err)
			_, err = tx.Exec(`INSERT INTO ext_msgs(conv,id,at,data) VALUES(?,?,?,?)`, m.Conv, m.ID, m.At.UnixMilli(), string(b))
			must(t, err)
		}
	}
	must(t, tx.Commit())
}

// mutatePerfHub changes one row the way live traffic would, so a benchmark
// can switch to a tab right after its data moved and look for the marker.
func mutatePerfHub(sp *Super, kind, marker string) error {
	now := time.Now()
	switch kind {
	case "inbox":
		st := sp.s.currentExt().store
		st.mu.Lock()
		c := st.convs["larkx:sample-chat-0010"]
		c.LastAt, c.Preview = now, marker
		c.Unread++
		c.AppUnread++
		st.putConvLocked(c)
		st.mu.Unlock()
		st.notifyPending()
	case "tasks":
		name := "tasks/sample-task-000.md"
		if err := os.WriteFile(filepath.Join(sp.memDir(), name), []byte("# sample-task-000 · "+marker+"\n目标: 示例目标\n下一步: 示例步骤\n"), 0o600); err != nil {
			return err
		}
		// The page opens on its topics, so change what that list shows too.
		sp.mu.Lock()
		sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Topic: marker, Text: marker, Options: []string{"继续"}, At: now})
		sp.changed()
		sp.mu.Unlock()
		sp.bumpTasksVersion()
	case "chat":
		sp.mu.Lock()
		defer sp.mu.Unlock()
		sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: marker, At: now})
		sp.changed()
	case "worker":
		sp.mu.Lock()
		defer sp.mu.Unlock()
		w := sp.st.Workers["sample-worker-000"]
		w.LastReport, w.ReportAt = marker, now
		sp.changed()
	default:
		return fmt.Errorf("unknown kind %q: use inbox, tasks, chat or worker", kind)
	}
	return nil
}

func perfTopic(i int) string { return fmt.Sprintf("示例话题 %02d", i%perfTopics) }

func perfText(seed, sentences int) string {
	parts := []string{
		"示例数据：检查了列表渲染的顺序，结果符合预期。",
		"Sample update: the draft layout is ready for another look.",
		"这一段是虚构的说明文字，用来撑开两到三行的高度。",
		"下一步整理示例清单，并把数字补进表格。",
		"Placeholder note about a fictional release checklist.",
	}
	var b strings.Builder
	for i := range sentences {
		b.WriteString(parts[(seed+i)%len(parts)])
	}
	return b.String()
}

func perfMarkdown(i int) string {
	switch i % 6 {
	case 1:
		return perfText(i, 3) + "\n\n- 第一项 `sample.go:12`\n- 第二项 **重点**\n- 第三项\n\n" + perfText(i+2, 2)
	case 4:
		return perfText(i, 2) + "\n\n| 场景 | 前 | 后 |\n| --- | --- | --- |\n| A | 12 | 8 |\n| B | 30 | 9 |\n\n```go\nfunc sample() int { return 42 }\n```\n"
	default:
		return perfText(i, 1+i%4)
	}
}

func perfTask(name string, i int) string {
	slug := strings.TrimSuffix(filepath.Base(name), ".md")
	var b strings.Builder
	fmt.Fprintf(&b, "# %s · 示例任务 %03d\n目标: %s\n下一步: %s\n\n## 记录\n", slug, i, perfText(i, 2), perfText(i+3, 1))
	for k := range 12 {
		fmt.Fprintf(&b, "- %02d:%02d %s\n", 8+k%12, (i+k)%60, perfText(i+k, 2))
	}
	return b.String()
}
