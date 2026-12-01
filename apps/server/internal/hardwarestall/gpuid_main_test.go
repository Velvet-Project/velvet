package hardwarestall

import (
	"os"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
)

// TestMain keeps device keys independent of the host's GPUs; tests that
// need a GPU install a fake tree with gpuid.Use.
func TestMain(m *testing.M) {
	restore := gpuid.Use(gpuid.Empty())
	code := m.Run()
	restore()
	os.Exit(code)
}
