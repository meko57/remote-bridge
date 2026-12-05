package execs

import (
	"os"
	"testing"
	"time"
)

// tempDir is t.TempDir() with a patient cleanup: on a slow machine a finished background job can
// still hold its log files for a moment, which makes the plain RemoveAll fail on Windows.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "vdsbridge-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}
