package duomu

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// openTaskCard files a card under Build and an open task on it: bound to a
// worker that has ended, or waiting on the card.
func openTaskCard(t *testing.T, sp *Super, options []string, waiting bool) (*Entry, *TaskFollowup) {
	t.Helper()
	card, _, err := sp.reply(mainThread, "Confirm the plan first; final acceptance comes later", "", options, len(options) == 0, nil, nil, "", "", "Build")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	task := &TaskFollowup{Path: "tasks/build.md", CreatedAt: at, Version: 1}
	if waiting {
		task.Waiting, task.Decision = true, card.ID
	} else {
		w := &Worker{Name: "builder", Topic: "Build", Status: "gone", CreatedAt: at}
		w.markEnded(at.Add(time.Minute))
		sp.st.Workers[w.Name] = w
		task.Worker, task.WorkerCreated = w.Name, at
	}
	sp.st.TaskFollowups = map[string]*TaskFollowup{task.Path: task}
	return card, task
}

func wantTopic(t *testing.T, sp *Super, name, state string, doneAt time.Time) {
	t.Helper()
	if v := topicViewByName(sp, name); v.State != state || !v.DoneAt.Equal(doneAt) {
		t.Fatalf("topic %s = %q, done at %v, want %q, %v", name, v.State, v.DoneAt, state, doneAt)
	}
}

func TestTopicWithOpenTaskStaysOpenAfterDecision(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, waiting)
			wantTopic(t, sp, "Build", topicPending, time.Time{})
			if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "Go", "re": card.ID, "pick": true}); rec.Code != http.StatusOK {
				t.Fatalf("say = %d: %s", rec.Code, rec.Body)
			}
			wantTopic(t, sp, "Build", topicDoing, time.Time{})

			closedAt := time.Now().Add(time.Minute)
			changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: task.Path, Outcome: taskOutcomeDone, Detail: "accepted"})
			wantTopic(t, sp, "Build", topicDone, closedAt)
		})
	}
}

func TestTopicWithOpenTaskStaysOpenAfterCheckAck(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			card, _ := openTaskCard(t, sp, nil, waiting)
			if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "An ordinary follow-up", "topic": "Build"}); rec.Code != http.StatusOK {
				t.Fatalf("say = %d: %s", rec.Code, rec.Body)
			}
			if !sp.st.Dismissed[card.ID] {
				t.Fatal("check is not seen")
			}
			wantTopic(t, sp, "Build", topicDoing, time.Time{})
		})
	}
}

// A choice the human dismissed sets its task aside, so the topic is finished
// unless another task in it is still open.
func TestTopicTaskWaitingOnDismissedChoice(t *testing.T) {
	now := time.Now()
	sp, _, _ := newPendingTestEnv(t)
	sp.nowFn = func() time.Time { return now }
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, true)
	if err := sp.Dismiss(card.ID); err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDone, now)

	w := &Worker{Name: "other", Topic: "Build", Status: "gone", CreatedAt: task.CreatedAt}
	w.markEnded(now)
	sp.st.Workers[w.Name] = w
	sp.st.TaskFollowups["tasks/other.md"] = &TaskFollowup{Path: "tasks/other.md", CreatedAt: w.CreatedAt, Worker: w.Name, WorkerCreated: w.CreatedAt, Version: 1}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
}

// Muting a choice sets its task aside as well. The card itself keeps its own
// topic open, so look at a task whose worker is in another topic.
func TestTopicTaskWaitingOnMutedChoice(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, false)
	if _, _, err := sp.reply(mainThread, "Working on it", "", nil, false, nil, nil, "", "", "Release"); err != nil {
		t.Fatal(err)
	}
	sp.st.Workers["builder"].Topic = "Release"
	task.Waiting, task.Decision = true, card.ID
	wantTopic(t, sp, "Release", topicDoing, time.Time{})
	if status, _, err := sp.setDeferredPending(card.ID, true); err != nil || status != http.StatusOK {
		t.Fatalf("mute = %d, %v", status, err)
	}
	wantTopic(t, sp, "Release", topicDone, sp.st.Workers["builder"].EndedAt)
}

func TestManualCloseWinsOverOpenTask(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	openTaskCard(t, sp, nil, false)
	sp.mu.Lock()
	_, err := sp.closeTopicLocked("Build")
	closedAt := sp.topicManualClosed["Build"].ClosedAt
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	wantTopic(t, sp, "Build", topicDone, closedAt)
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "One more thing", "topic": "Build"}); rec.Code != http.StatusOK {
		t.Fatalf("say = %d: %s", rec.Code, rec.Body)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})
}

// A task belongs to one topic, its worker's before its card's, and follows
// that topic when it is renamed or merged into another.
func TestTaskTopicFollowsRenameAndMerge(t *testing.T) {
	for name, waiting := range map[string]bool{"worker": false, "card": true} {
		t.Run(name, func(t *testing.T) {
			sp := manualCloseTestSuper(t)
			_, task := openTaskCard(t, sp, nil, waiting)
			other, _, err := sp.reply(mainThread, "Another subject", "", nil, false, nil, nil, "", "", "Release")
			if err != nil {
				t.Fatal(err)
			}
			if !waiting {
				task.Decision = other.ID // settled earlier, in another topic
			}
			sp.flush()
			topic := func() string {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				return sp.taskTopicLocked(task)
			}
			if got := topic(); got != "Build" {
				t.Fatalf("task topic = %q, want Build", got)
			}
			for _, move := range [][2]string{{"Build", "Renamed"}, {"Renamed", "Release"}} {
				if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: move[0], To: move[1]}); err != nil {
					t.Fatal(err)
				}
				if got := topic(); got != move[1] {
					t.Fatalf("after moving %s to %s the task topic = %q", move[0], move[1], got)
				}
				if v := topicViewByName(sp, move[0]); v.Name != "" {
					t.Fatalf("task kept the old topic: %+v", v)
				}
			}
		})
	}
}

// Resuming a worker gives its name a new record, which the task is not bound to.
func TestTopicWithOpenTaskFollowsResumedWorker(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	card, task := openTaskCard(t, sp, []string{"Go", "Wait"}, false)
	again := func(topic, resume string) *Worker {
		w := &Worker{Name: task.Worker, Topic: topic, Status: "gone", CreatedAt: task.WorkerCreated.Add(10 * time.Minute), Session: resume}
		w.setSession("session")
		w.markEnded(w.CreatedAt.Add(time.Minute))
		sp.st.Workers[w.Name] = w
		return w
	}
	again("Build", "session")
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "Go", "re": card.ID, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("say = %d: %s", rec.Code, rec.Body)
	}
	wantTopic(t, sp, "Build", topicDoing, time.Time{})

	closedAt := time.Now().Add(time.Minute)
	changeTask(t, sp, closedAt, TaskUpdate{Action: "close", Path: task.Path, Outcome: taskOutcomeDone, Detail: "accepted"})
	wantTopic(t, sp, "Build", topicDone, closedAt)

	// A fresh worker under the same name does other work.
	again("Release", "")
	if got := sp.taskTopicLocked(task); got != "" {
		t.Fatalf("task moved to %q with a fresh worker", got)
	}
}

// A task never brings back a topic that has left the list.
func TestOpenTaskDoesNotRestoreOldTopic(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	openTaskCard(t, sp, nil, false)
	sp.st.Entries = nil
	if v := topicViewByName(sp, "Build"); v.Name != "" {
		t.Fatalf("topic is back: %+v", v)
	}
}
