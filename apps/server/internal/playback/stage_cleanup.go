package playback

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Older servers do not lock their directories. Only sweep the new namespace.
const stagePrefix = "velvet-hls-stage-"

func lockStage(path string) (*os.File, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

// A crash releases the directory lock but skips packageWork's deferred removal.
// Even a paused encoder owns its lock. Age alone cannot tell us it has stopped.
func sweepPlaybackStages(root string, before time.Time) {
	if root == "" || filepath.Clean(root) == filepath.Clean(os.TempDir()) {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), stagePrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(before) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		dir, err := lockStage(path)
		if err != nil {
			continue
		}
		if current, err := dir.Stat(); err == nil && os.SameFile(info, current) {
			if err := os.RemoveAll(path); err != nil {
				slog.Warn("remove abandoned playback stage", "error", err)
			}
		}
		_ = dir.Close()
	}
}
