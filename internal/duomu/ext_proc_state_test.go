package duomu

import (
	"encoding/json"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

type gatedExtWriter struct {
	started chan struct{}
	release chan struct{}
}

func (w gatedExtWriter) Write(b []byte) (int, error) {
	close(w.started)
	<-w.release
	return len(b), nil
}

func TestExtAttachDoesNotReplayInstallingAfterRunning(t *testing.T) {
	gate := gatedExtWriter{make(chan struct{}), make(chan struct{})}
	var output syncBuffer
	hub := &lineWriter{w: &output}
	header := extStartHeader{ID: "connector"}
	p := &extProc{
		key: extKey(header), hub: &lineWriter{}, prog: &lineWriter{w: gate},
		state: extProcState{State: extInstalling}, inflight: map[string]struct{}{"p1": {}},
	}
	manager := &extProcs{byID: map[string]*extProc{header.ID: p}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		manager.attach("", header, hub)
	}()
	<-gate.started
	p.setState(extRunning, "", 123)
	close(gate.release)
	<-done

	decoder := json.NewDecoder(&output.b)
	for i := 0; i < 2; i++ {
		var frame extproto.Frame
		var state extProcState
		if err := decoder.Decode(&frame); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(frame.Params, &state); err != nil {
			t.Fatal(err)
		}
		if frame.Event != "$proc.state" || state.State != extRunning || state.PID != 123 {
			t.Fatalf("state frame %d: event=%q state=%+v", i, frame.Event, state)
		}
	}
}
