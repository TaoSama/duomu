package wechat

import (
	"io"
	"os"
	"testing"

	"github.com/TaoSama/duomu/internal/testenv"
)

// TestMain isolates runtime env and turns the trace on, as the tests check it,
// keeping its lines out of test output unless WECHAT_TRACE is set.
func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	traceOn = true
	if os.Getenv("WECHAT_TRACE") == "" {
		traceSink = io.Discard
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestTestEnvIsolated(t *testing.T) {
	testenv.AssertIsolated(t)
}
