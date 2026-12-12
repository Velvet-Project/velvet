package postgresconn

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestRetryConnect(t *testing.T) {
	for _, tc := range []struct {
		err    error
		calls  int
		cancel bool
	}{
		{nil, 1, false}, {errors.New("authentication failed"), 1, false}, {syscall.ECONNRESET, 3, false}, {syscall.ECONNRESET, 1, true},
	} {
		n := 0
		ctx, cancel := context.WithCancel(context.Background())
		if tc.cancel {
			cancel()
		}
		err := RetryConnect(ctx, func() error {
			n++
			if tc.err == nil {
				return nil
			}
			return fmt.Errorf("connect: %w", tc.err)
		})
		cancel()
		want := tc.err
		if tc.cancel {
			want = context.Canceled
		}
		if n != tc.calls || !errors.Is(err, want) {
			t.Errorf("got %d attempts, %v", n, err)
		}
	}
}
