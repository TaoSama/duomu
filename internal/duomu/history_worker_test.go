package duomu

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEndedAgentRecordsWorkerCreation(t *testing.T) {
	created := time.Now().UTC()
	a := AgentView{Name: "build-site", PaneID: "pane", Machine: "node", Session: "session"}
	workers := map[string]*Worker{
		a.Name: {PaneID: a.PaneID, Machine: a.Machine, CreatedAt: created},
	}
	s := withTestSuper(&Server{}, &Super{st: &State{Workers: workers}})

	first := s.endedAgent(a, "codex", nil)
	if !first.WorkerOwned || !first.WorkerCreatedAt.Equal(created) {
		t.Fatalf("session before worker registration catches up: %+v", first)
	}
	workers[a.Name] = &Worker{PaneID: "replacement", Machine: a.Machine, CreatedAt: created.Add(time.Minute)}
	past := s.endedAgent(a, "codex", &first)
	if past.WorkerOwned || !past.WorkerCreatedAt.Equal(created) {
		t.Fatalf("original pane after name reuse: %+v", past)
	}
	data, err := json.Marshal(past)
	if err != nil {
		t.Fatal(err)
	}
	var restored Ended
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.WorkerCreatedAt.Equal(created) {
		t.Fatalf("persisted worker creation = %v, want %v", restored.WorkerCreatedAt, created)
	}
	a.Name = "another-name"
	if got := s.endedAgent(a, "codex", &past); !got.WorkerCreatedAt.IsZero() {
		t.Fatalf("renamed pane inherited worker creation: %+v", got)
	}
}
