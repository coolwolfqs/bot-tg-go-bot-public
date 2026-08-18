package lifecycle

import (
	"context"
	"testing"
	"time"
)

func TestSupervisorCancelsAndWaitsForTasks(t *testing.T) {
	supervisor := New(context.Background())
	done := make(chan struct{})
	supervisor.Go("test", func(ctx context.Context) {
		<-ctx.Done()
		close(done)
	})
	supervisor.Stop()
	supervisor.Wait()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("supervisor did not wait for cancelled task")
	}
}
