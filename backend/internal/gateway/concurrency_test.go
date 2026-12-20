package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/sessionkey"
)

func TestQueuedObservationCannotCrossClearCutoff(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "queue.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	old := time.Now().Add(-time.Minute)
	// Enqueue before cutoff, then hold the consumer until after commit.
	runtime.observations <- observation.Request{ID: "late-old", StartedAt: old, Stage: "delivery"}
	if _, err := store.ClearObservations(ctx, "main", old); err != nil {
		t.Fatal(err)
	}
	runtime.observations <- observation.Request{ID: "new", StartedAt: time.Now(), Stage: "delivery"}
	loop, stop := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() { runtime.Observe(loop); close(finished) }()
	defer func() { stop(); <-finished }()
	probe := time.NewTicker(5 * time.Millisecond)
	defer probe.Stop()
	limit := time.NewTimer(time.Second)
	defer limit.Stop()
	for {
		items, err := store.Observations(ctx, database.ObservationQuery{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) > 0 {
			if len(items) != 1 || !strings.Contains(string(items[0]), `"id":"new"`) {
				t.Fatalf("cleared observation became visible: %s", items)
			}
			return
		}
		select {
		case <-probe.C:
		case <-limit.C:
			t.Fatal("new marker did not make it through the queue")
		}
	}
}

func TestObserveGracefulShutdownDrainsQueue(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "drain.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Initialize(ctx, "fixture", []byte("fixture password")); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 5 {
		runtime.observations <- observation.Request{
			ID:        "drain-" + string(rune('a'+i)),
			StartedAt: now.Add(time.Duration(i) * time.Millisecond),
			Stage:     "delivery",
		}
	}
	loop, stop := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		runtime.Observe(loop)
	}()
	// Cancel immediately before the 150ms micro-batch timer expires;
	// shutdown drain must flush all queued records before returning.
	stop()
	<-finished
	items, err := store.Observations(ctx, database.ObservationQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("expected 5 drained observations on shutdown, got %d", len(items))
	}
}

func TestAffinityWaiterObservesFirstStartedTarget(t *testing.T) {
	runtime := NewRuntime(nil)
	session := sessionkey.Fact{State: sessionkey.Available, Namespace: "source", Value: "fixture"}
	first := runtime.lockAffinity(session, 1, operation{}, "model", true)
	defer first.unlock()
	selected := candidateModel{target: target{upstream: database.Upstream{ID: 1}, credential: database.ExecutionCredential{UpstreamCredential: database.UpstreamCredential{ID: 2}}}, wire: "model"}
	waiting := make(chan struct{})
	got := make(chan bool, 1)
	go func() {
		close(waiting)
		second := runtime.lockAffinity(session, 1, operation{}, "model", true)
		defer second.unlock()
		preferred, found := runtime.preferred(second, []candidateModel{selected})
		got <- found && preferred.credential.ID == selected.credential.ID
	}()
	<-waiting
	runtime.rememberAffinity(first, selected)
	if !<-got {
		t.Fatal("waiter could not use the first actual target")
	}
}
