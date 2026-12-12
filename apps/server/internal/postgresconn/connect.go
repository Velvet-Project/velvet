package postgresconn

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// RetryConnect retries a reset while acquiring a connection or pinging it.
// Never pass a transaction, migration or application query here.
func RetryConnect(ctx context.Context, connect func() error) error {
	for attempt := 0; ; attempt++ {
		err := connect()
		if attempt >= 2 || !errors.Is(err, syscall.ECONNRESET) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
}
