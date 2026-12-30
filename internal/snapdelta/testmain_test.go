package snapdelta

import (
	"os"
	"testing"

	"github.com/TaoSama/duomu/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestTestEnvIsolated(t *testing.T) {
	testenv.AssertIsolated(t)
}
