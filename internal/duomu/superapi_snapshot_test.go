package duomu

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkerSummaryIncludesThread(t *testing.T) {
	workers := summarizeWorkers([]*Worker{
		{Name: "main-task", Thread: mainThread},
		{Name: "external-task", Thread: "ext:larkx:conversation"},
	}, nil)
	if len(workers) != 2 || workers[0].Thread != mainThread || workers[1].Thread != "ext:larkx:conversation" {
		t.Fatalf("worker summary threads = %+v", workers)
	}
	raw, err := json.Marshal(workers)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"thread":"chat:main"`, `"thread":"ext:larkx:conversation"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("worker summary JSON %s missing %s", raw, want)
		}
	}
}
