package hardwarestall

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestAbandonedCommandsWithoutLocalPIDStayOutOfProcessStatus(t *testing.T) {
	original := KillGrace
	KillGrace = time.Millisecond
	t.Cleanup(func() { KillGrace = original })

	first := NewCommand(0, "remote:one")
	second := NewCommand(0, "remote:two")
	t.Cleanup(func() { first.Finish(nil); second.Finish(nil) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, command := range []*Command{first, second} {
		if err, _ := command.Wait(ctx); !errors.Is(err, ErrAbandoned) {
			t.Errorf("wait returned %v, want ErrAbandoned", err)
		}
	}
	if got := AbandonedStatus(); strings.Contains(got, "pid 0") {
		t.Errorf("a remote command appeared in the local process status: %s", got)
	}
}
