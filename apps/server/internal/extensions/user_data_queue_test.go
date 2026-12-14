package extensions

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestUserDataQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner := &Runner{active: map[string]int{UserDataPluginID: 1}}
		granted := make(chan string, 8)
		queue := func(name, method, operation string) {
			t.Helper()
			go func() {
				call := userdata.Call{Kind: "resource", Method: method, Operation: operation}
				if err := runner.admitUserData(t.Context(), 1, call); err != nil {
					t.Error(err)
					return
				}
				granted <- name
			}()
			synctest.Wait()
		}
		queue("favorites", http.MethodGet, userdata.OpListFavorites)
		queue("resume", http.MethodGet, userdata.OpListContinue)
		queue("resume2", http.MethodGet, userdata.OpListContinue)
		queue("write", http.MethodPut, userdata.OpPutResume)
		queue("resume3", http.MethodGet, userdata.OpListContinue)
		for _, want := range []string{"resume", "favorites", "resume2", "write", "resume3"} {
			if len(granted) != 0 || runner.admit(UserDataPluginID, 1) {
				t.Fatal("exceeded the provider's concurrency limit")
			}
			runner.release(UserDataPluginID)
			synctest.Wait()
			if got := <-granted; got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		}
		runner.release(UserDataPluginID)
		if len(runner.userDataQueue) != 0 || runner.active[UserDataPluginID] != 0 {
			t.Fatal("leaked admission")
		}
	})
}

func TestUserDataQueueCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runner := &Runner{active: map[string]int{UserDataPluginID: 1}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- runner.admitUserData(ctx, 1, userdata.Call{}) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		runner.release(UserDataPluginID)
		if len(runner.userDataQueue) != 0 || !runner.admit(UserDataPluginID, 1) {
			t.Fatal("cancelled call held a slot")
		}
	})
}
