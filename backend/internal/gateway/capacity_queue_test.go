package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/sessionkey"
)

type capacityUpstreamFixture struct {
	server     *httptest.Server
	upstreamID int64
	credID     int64
}

type capacityTestEnv struct {
	store   *database.Store
	runtime *Runtime
}

func newCapacityTestEnv(t *testing.T) *capacityTestEnv {
	t.Helper()
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "capacity.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "admin", []byte("password")); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(store)
	return &capacityTestEnv{store: store, runtime: rt}
}

func (e *capacityTestEnv) addUpstream(t *testing.T, handler http.HandlerFunc, settings database.UpstreamRuntime, credLimit int, credPriority int) capacityUpstreamFixture {
	t.Helper()
	ctx := t.Context()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	upID, err := e.store.CreateUpstream(ctx, database.UpstreamConfig{
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				BaseURL: srv.URL + "/v1",
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1", Operation: database.OperationChatCompletions}: "/chat/completions",
				},
			},
		},
		RuntimeSettings: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	credID, err := e.store.CreateUpstreamCredential(ctx, database.NewUpstreamCredential{
		UpstreamID:       upID,
		Material:         "secret-material",
		ConcurrencyLimit: credLimit,
		Priority:         credPriority,
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI: {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: []string{"m1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return capacityUpstreamFixture{server: srv, upstreamID: upID, credID: credID}
}

func (e *capacityTestEnv) addProfileAndKey(t *testing.T, routing database.Routing, upstreamIDs ...int64) (int64, string) {
	t.Helper()
	ctx := t.Context()
	var upRange database.NewTargetRange
	if len(upstreamIDs) == 0 {
		upRange = database.NewTargetRange{AllowMode: database.TargetAllowAll}
	} else {
		upRange = database.NewTargetRange{
			AllowMode: database.TargetAllowMatching,
			Allow:     []database.TargetConditionInput{{ObjectMode: database.TargetObjectIDs, ObjectIDs: upstreamIDs}},
		}
	}
	profileID, err := e.store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   upRange,
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		Routing: routing,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, material, err := e.store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return profileID, material
}

func (e *capacityTestEnv) sendChat(ctx context.Context, key string, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.runtime.ServeHTTP(rec, req)
	return rec
}

func decodeGatewayErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("failed to decode gateway error JSON %q: %v", string(body), err)
	}
	return payload.Error.Code
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func (e *capacityTestEnv) queuedCount() int {
	e.runtime.mu.Lock()
	defer e.runtime.mu.Unlock()
	return len(e.runtime.capacityWaiters)
}

func TestCapacityWaitRejectModeAndOverflow(t *testing.T) {
	env := newCapacityTestEnv(t)

	highEntered := make(chan struct{}, 2)
	highRelease := make(chan struct{})
	lowEntered := make(chan struct{}, 2)
	lowRelease := make(chan struct{})

	high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		highEntered <- struct{}{}
		<-highRelease
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"target":"high"}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)

	low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		lowEntered <- struct{}{}
		<-lowRelease
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"target":"low"}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		Selection: "priority",
		// default CapacityWaitMode == "" ("reject")
	}, high.upstreamID, low.upstreamID)

	res1Ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { res1Ch <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	<-highEntered

	// Second request overflows immediately to lower priority without waiting.
	res2Ch := make(chan *httptest.ResponseRecorder, 1)
	go func() { res2Ch <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	<-lowEntered

	// Third request fails immediately with 503 no_target (no waiting).
	start := time.Now()
	res3 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
	if res3.Code != http.StatusServiceUnavailable || decodeGatewayErrorCode(t, res3.Body.Bytes()) != "no_target" {
		t.Fatalf("expected 503 no_target, got %d %s", res3.Code, res3.Body.String())
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("reject mode waited unexpectedly: %v", time.Since(start))
	}

	close(highRelease)
	close(lowRelease)
	r1, r2 := <-res1Ch, <-res2Ch
	if r1.Code != http.StatusOK || !strings.Contains(r1.Body.String(), `"high"`) {
		t.Fatalf("req1 unexpected: %d %s", r1.Code, r1.Body.String())
	}
	if r2.Code != http.StatusOK || !strings.Contains(r2.Body.String(), `"low"`) {
		t.Fatalf("req2 unexpected: %d %s", r2.Code, r2.Body.String())
	}
}

func TestLastSlotRaceReevaluation(t *testing.T) {
	env := newCapacityTestEnv(t)

	handler := func(label string) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			time.Sleep(15 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"target":"`+label+`"}`)
		}
	}
	u1 := env.addUpstream(t, handler("u1"), database.UpstreamRuntime{ConcurrencyLimit: 1, Weight: 1}, 0, 0)
	u2 := env.addUpstream(t, handler("u2"), database.UpstreamRuntime{ConcurrencyLimit: 1, Weight: 1}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{Selection: "weighted"}, u1.upstreamID, u2.upstreamID)

	// Run multiple rounds of 2 simultaneous goroutines contending for 2 upstreams (cap=1 each).
	// With atomic permit + last-slot race re-evaluation, BOTH must always succeed with 200.
	for round := range 25 {
		startGate := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]*httptest.ResponseRecorder, 2)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startGate
				results[idx] = env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
			}(i)
		}
		close(startGate)
		wg.Wait()
		for i, rec := range results {
			if rec.Code != http.StatusOK {
				t.Fatalf("round %d req %d failed with %d %s (spurious race failure)", round, i, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestCapacityWaitWhenExhaustedFIFOQueueCapsAndTimeout(t *testing.T) {
	t.Run("overflows immediately when lower priority free", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		highEntered := make(chan struct{}, 1)
		highRelease := make(chan struct{})

		high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			highEntered <- struct{}{}
			<-highRelease
			_, _ = io.WriteString(w, `{"target":"high"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)
		low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.WriteString(w, `{"target":"low"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "priority",
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, high.upstreamID, low.upstreamID)

		res1Ch := make(chan *httptest.ResponseRecorder, 1)
		go func() { res1Ch <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-highEntered

		start := time.Now()
		res2 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		if res2.Code != http.StatusOK || !strings.Contains(res2.Body.String(), `"low"`) {
			t.Fatalf("expected immediate overflow to low, got %d %s", res2.Code, res2.Body.String())
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("wait_when_exhausted waited when lower priority was free: %v", time.Since(start))
		}
		close(highRelease)
		<-res1Ch
	})

	t.Run("strict FIFO order, event-driven wakeup, and per-profile queue cap", func(t *testing.T) {
		env := newCapacityTestEnv(t)

		var orderMu sync.Mutex
		var order []string
		releaseChs := make(chan chan struct{}, 10)

		u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			tag := req.Header.Get("X-Test-Order")
			orderMu.Lock()
			order = append(order, tag)
			orderMu.Unlock()
			rel := make(chan struct{})
			releaseChs <- rel
			<-rel
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"tag":"`+tag+`"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  2,
		}, u.upstreamID)

		// req0 occupies the single slot.
		res0 := make(chan *httptest.ResponseRecorder, 1)
		go func() { res0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, map[string]string{"X-Test-Order": "r0"}) }()
		rel0 := <-releaseChs

		// Enqueue r1, wait until queued=1.
		res1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { res1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, map[string]string{"X-Test-Order": "r1"}) }()
		waitUntil(t, 2*time.Second, "r1 queued", func() bool { return env.queuedCount() == 1 })

		// Enqueue r2, wait until queued=2.
		res2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { res2 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, map[string]string{"X-Test-Order": "r2"}) }()
		waitUntil(t, 2*time.Second, "r2 queued", func() bool { return env.queuedCount() == 2 })

		// r3 exceeds per-profile max_queue=2 -> immediate 429 capacity_queue_full.
		res3 := env.sendChat(t.Context(), key, `{"model":"m1"}`, map[string]string{"X-Test-Order": "r3"})
		if res3.Code != http.StatusTooManyRequests || decodeGatewayErrorCode(t, res3.Body.Bytes()) != "capacity_queue_full" {
			t.Fatalf("expected 429 capacity_queue_full, got %d %s", res3.Code, res3.Body.String())
		}

		// Release r0 -> r1 must enter quickly (event-driven, << 5000ms).
		t0 := time.Now()
		close(rel0)
		rel1 := <-releaseChs
		if time.Since(t0) > 1*time.Second {
			t.Fatalf("r1 wakeup too slow: %v", time.Since(t0))
		}
		if r := <-res0; r.Code != http.StatusOK {
			t.Fatalf("r0 failed: %d", r.Code)
		}

		// Release r1 -> r2 must enter next.
		close(rel1)
		rel2 := <-releaseChs
		if r := <-res1; r.Code != http.StatusOK {
			t.Fatalf("r1 failed: %d", r.Code)
		}
		close(rel2)
		if r := <-res2; r.Code != http.StatusOK {
			t.Fatalf("r2 failed: %d", r.Code)
		}

		orderMu.Lock()
		got := strings.Join(order, ",")
		orderMu.Unlock()
		if got != "r0,r1,r2" {
			t.Fatalf("expected strict FIFO order r0,r1,r2, got %s", got)
		}
	})

	t.Run("global queue cap enforced across profiles", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		env.runtime.maxCapacityWaitQueue = 2

		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			entered <- struct{}{}
			<-release
			_, _ = io.WriteString(w, `{"ok":true}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

		_, keyA := env.addProfileAndKey(t, database.Routing{
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u.upstreamID)
		_, keyB := env.addProfileAndKey(t, database.Routing{
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u.upstreamID)

		// Occupy single slot.
		r0 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r0 <- env.sendChat(t.Context(), keyA, `{"model":"m1"}`, nil) }()
		<-entered

		// Queue 1 on profile A, 1 on profile B -> hits global cap=2.
		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), keyA, `{"model":"m1"}`, nil) }()
		waitUntil(t, 2*time.Second, "1 queued", func() bool { return env.queuedCount() == 1 })

		r2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r2 <- env.sendChat(t.Context(), keyB, `{"model":"m1"}`, nil) }()
		waitUntil(t, 2*time.Second, "2 queued", func() bool { return env.queuedCount() == 2 })

		// Next request on profile B (under per-profile cap=5) must hit global cap -> 429 capacity_queue_full.
		r3 := env.sendChat(t.Context(), keyB, `{"model":"m1"}`, nil)
		if r3.Code != http.StatusTooManyRequests || decodeGatewayErrorCode(t, r3.Body.Bytes()) != "capacity_queue_full" {
			t.Fatalf("expected 429 capacity_queue_full on global cap, got %d %s", r3.Code, r3.Body.String())
		}

		close(release)
		<-r0
		<-r1
		<-r2
	})

	t.Run("wait timeout returns 429 capacity_wait_timeout", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			entered <- struct{}{}
			<-release
			_, _ = io.WriteString(w, `{"ok":true}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 60,
			CapacityWaitMaxQueue:  5,
		}, u.upstreamID)

		r0 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-entered

		start := time.Now()
		r1 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		elapsed := time.Since(start)
		if r1.Code != http.StatusTooManyRequests || decodeGatewayErrorCode(t, r1.Body.Bytes()) != "capacity_wait_timeout" {
			t.Fatalf("expected 429 capacity_wait_timeout, got %d %s", r1.Code, r1.Body.String())
		}
		if elapsed < 45*time.Millisecond {
			t.Fatalf("timed out too early: %v", elapsed)
		}

		close(release)
		<-r0
	})
}

func TestCapacityWaitHighestPriority(t *testing.T) {
	t.Run("waits for high priority even when low priority is free, succeeds on high release", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		highEntered := make(chan struct{}, 2)
		highRelease := make(chan struct{})
		var lowHits atomic.Int32

		high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			highEntered <- struct{}{}
			<-highRelease
			_, _ = io.WriteString(w, `{"target":"high"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)
		low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			lowHits.Add(1)
			_, _ = io.WriteString(w, `{"target":"low"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "priority",
			CapacityWaitMode:      database.CapacityWaitModeWaitHighestPriority,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, high.upstreamID, low.upstreamID)

		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-highEntered

		r2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r2 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		waitUntil(t, 2*time.Second, "r2 queued for high priority", func() bool { return env.queuedCount() == 1 })

		if lowHits.Load() != 0 {
			t.Fatalf("expected low priority not to be used while waiting for high priority, hits=%d", lowHits.Load())
		}
		close(highRelease)
		res1, res2 := <-r1, <-r2
		if res1.Code != http.StatusOK || res2.Code != http.StatusOK || !strings.Contains(res2.Body.String(), `"high"`) {
			t.Fatalf("expected both on high priority, got r1=(%d %s) r2=(%d %s)", res1.Code, res1.Body.String(), res2.Code, res2.Body.String())
		}
		if lowHits.Load() != 0 {
			t.Fatalf("expected 0 hits on low priority, got %d", lowHits.Load())
		}
	})

	t.Run("overflows to low priority after timeout", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		highEntered := make(chan struct{}, 1)
		highRelease := make(chan struct{})

		high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			highEntered <- struct{}{}
			<-highRelease
			_, _ = io.WriteString(w, `{"target":"high"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)
		low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.WriteString(w, `{"target":"low"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "priority",
			CapacityWaitMode:      database.CapacityWaitModeWaitHighestPriority,
			CapacityWaitTimeoutMs: 70,
			CapacityWaitMaxQueue:  5,
		}, high.upstreamID, low.upstreamID)

		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-highEntered

		start := time.Now()
		res2 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		elapsed := time.Since(start)
		if res2.Code != http.StatusOK || !strings.Contains(res2.Body.String(), `"low"`) {
			t.Fatalf("expected overflow to low after timeout, got %d %s", res2.Code, res2.Body.String())
		}
		if elapsed < 50*time.Millisecond {
			t.Fatalf("overflowed before timeout elapsed: %v", elapsed)
		}

		close(highRelease)
		<-r1
	})

	t.Run("returns 429 without second wait when low priority is also full", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		highEntered := make(chan struct{}, 1)
		highRelease := make(chan struct{})
		lowEntered := make(chan struct{}, 1)
		lowRelease := make(chan struct{})

		high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			highEntered <- struct{}{}
			<-highRelease
			_, _ = io.WriteString(w, `{"target":"high"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)
		low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			lowEntered <- struct{}{}
			<-lowRelease
			_, _ = io.WriteString(w, `{"target":"low"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "priority",
			CapacityWaitMode:      database.CapacityWaitModeWaitHighestPriority,
			CapacityWaitTimeoutMs: 80,
			CapacityWaitMaxQueue:  5,
		}, high.upstreamID, low.upstreamID)
		_, lowOnlyKey := env.addProfileAndKey(t, database.Routing{}, low.upstreamID)

		// Occupy both high and low.
		rHigh := make(chan *httptest.ResponseRecorder, 1)
		go func() { rHigh <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-highEntered
		rLow := make(chan *httptest.ResponseRecorder, 1)
		go func() { rLow <- env.sendChat(t.Context(), lowOnlyKey, `{"model":"m1"}`, nil) }()
		<-lowEntered

		start := time.Now()
		res := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		elapsed := time.Since(start)
		if res.Code != http.StatusTooManyRequests || decodeGatewayErrorCode(t, res.Body.Bytes()) != "capacity_wait_timeout" {
			t.Fatalf("expected 429 capacity_wait_timeout, got %d %s", res.Code, res.Body.String())
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("suspected stacked second wait: elapsed=%v", elapsed)
		}

		close(highRelease)
		close(lowRelease)
		<-rHigh
		<-rLow
	})

	t.Run("high priority fault-blocked while waiting immediately overflows to free low priority", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		highEntered := make(chan struct{}, 1)
		highRelease := make(chan struct{})

		high := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			highEntered <- struct{}{}
			<-highRelease
			w.WriteHeader(http.StatusInternalServerError)
		}, database.UpstreamRuntime{
			ConcurrencyLimit:     1,
			Priority:             10,
			CooldownMilliseconds: 60000,
			CooldownStatuses:     []int{500},
		}, 0, 0)
		low := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.WriteString(w, `{"target":"low"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "priority",
			CapacityWaitMode:      database.CapacityWaitModeWaitHighestPriority,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, high.upstreamID, low.upstreamID)

		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-highEntered

		r2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r2 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		waitUntil(t, 2*time.Second, "r2 queued", func() bool { return env.queuedCount() == 1 })

		// High returns 500 -> triggers cooldown on high -> r2 wakes immediately and overflows to low.
		t0 := time.Now()
		close(highRelease)
		<-r1
		res2 := <-r2
		if res2.Code != http.StatusOK || !strings.Contains(res2.Body.String(), `"low"`) {
			t.Fatalf("expected immediate overflow to low when high cooled down, got %d %s", res2.Code, res2.Body.String())
		}
		if time.Since(t0) > 1*time.Second {
			t.Fatalf("overflow after high cooldown took too long: %v", time.Since(t0))
		}
	})

	t.Run("non-priority selection behaves as single full-exhaustion wait", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		u1Entered := make(chan struct{}, 1)
		u1Release := make(chan struct{})
		u1 := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			u1Entered <- struct{}{}
			<-u1Release
			_, _ = io.WriteString(w, `{"target":"u1"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)
		u2 := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.WriteString(w, `{"target":"u2"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "weighted",
			CapacityWaitMode:      database.CapacityWaitModeWaitHighestPriority,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u1.upstreamID, u2.upstreamID)

		// Occupy u1 directly via a u1-only profile so u1 is full and u2 is free.
		_, u1Key := env.addProfileAndKey(t, database.Routing{}, u1.upstreamID)
		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), u1Key, `{"model":"m1"}`, nil) }()
		<-u1Entered

		// With weighted selection, wait_highest_priority does not wait for u1 while u2 is free.
		start := time.Now()
		res2 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		if res2.Code != http.StatusOK || !strings.Contains(res2.Body.String(), `"u2"`) {
			t.Fatalf("expected immediate u2 under weighted selection, got %d %s", res2.Code, res2.Body.String())
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("unexpected wait under weighted selection: %v", time.Since(start))
		}
		close(u1Release)
		<-r1
	})
}

func TestCapacityWaitFaultBlockWakeupAndNoQueueOnFault(t *testing.T) {
	t.Run("wakes immediately with 503 when target disabled while waiting", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			entered <- struct{}{}
			<-release
			_, _ = io.WriteString(w, `{"ok":true}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u.upstreamID)

		r0 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		<-entered

		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
		waitUntil(t, 2*time.Second, "r1 queued", func() bool { return env.queuedCount() == 1 })

		// Disable upstream (without aborting r0) -> r1 must wake immediately with 503 no_target!
		_, marks, err := env.store.GetUpstreamForEdit(t.Context(), u.upstreamID)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		if _, _, err := env.runtime.SetRestriction(t.Context(), database.Restriction{
			Kind:     database.RestrictUpstream,
			ID:       u.upstreamID,
			Baseline: marks.Enabled,
		}, false, false); err != nil {
			t.Fatal(err)
		}

		res1 := <-r1
		if res1.Code != http.StatusServiceUnavailable || decodeGatewayErrorCode(t, res1.Body.Bytes()) != "no_target" {
			t.Fatalf("expected 503 no_target on disable while waiting, got %d %s", res1.Code, res1.Body.String())
		}
		if time.Since(t0) > 1*time.Second {
			t.Fatalf("disable wakeup too slow: %v", time.Since(t0))
		}

		// Subsequent request when disabled must immediately get 503 no_target (never queue, never 429).
		t1 := time.Now()
		res2 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
		if res2.Code != http.StatusServiceUnavailable || decodeGatewayErrorCode(t, res2.Body.Bytes()) != "no_target" {
			t.Fatalf("expected immediate 503 no_target on disabled target, got %d %s", res2.Code, res2.Body.String())
		}
		if time.Since(t1) > 500*time.Millisecond {
			t.Fatalf("disabled target waited unexpectedly: %v", time.Since(t1))
		}

		close(release)
		<-r0
	})

	t.Run("wakes immediately with 503 when target enters cooldown or suspend while waiting", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
		}{
			{name: "cooldown_500", status: http.StatusInternalServerError},
			{name: "auto_suspend_401", status: http.StatusUnauthorized},
		} {
			t.Run(tc.name, func(t *testing.T) {
				env := newCapacityTestEnv(t)
				entered := make(chan struct{}, 1)
				release := make(chan struct{})
				u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
					entered <- struct{}{}
					<-release
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, `{"error":"fail"}`)
				}, database.UpstreamRuntime{
					ConcurrencyLimit:     1,
					CooldownMilliseconds: 60000,
					CooldownStatuses:     []int{500},
				}, 0, 0)

				_, key := env.addProfileAndKey(t, database.Routing{
					CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
					CapacityWaitTimeoutMs: 5000,
					CapacityWaitMaxQueue:  5,
				}, u.upstreamID)

				r0 := make(chan *httptest.ResponseRecorder, 1)
				go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
				<-entered

				r1 := make(chan *httptest.ResponseRecorder, 1)
				go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
				waitUntil(t, 2*time.Second, "r1 queued", func() bool { return env.queuedCount() == 1 })

				t0 := time.Now()
				close(release)
				<-r0
				res1 := <-r1
				if res1.Code != http.StatusServiceUnavailable || decodeGatewayErrorCode(t, res1.Body.Bytes()) != "no_target" {
					t.Fatalf("expected 503 no_target after %s, got %d %s", tc.name, res1.Code, res1.Body.String())
				}
				if time.Since(t0) > 1*time.Second {
					t.Fatalf("wakeup after %s took too long: %v", tc.name, time.Since(t0))
				}

				// New request against already cooled/suspended target fails immediately with 503 (never 429).
				res2 := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
				if res2.Code != http.StatusServiceUnavailable || decodeGatewayErrorCode(t, res2.Body.Bytes()) != "no_target" {
					t.Fatalf("expected immediate 503 no_target on %s target, got %d %s", tc.name, res2.Code, res2.Body.String())
				}
			})
		}
	})
}

func TestCapacityWaitClientCancelPriorityAndFreesQueueSpot(t *testing.T) {
	env := newCapacityTestEnv(t)

	// Drain observations so we can assert recorded canceled request has 0 attempts and no cooldown.
	obsCh := make(chan observation.Request, 16)
	go func() {
		for {
			select {
			case <-t.Context().Done():
				return
			case rec := <-env.runtime.observations:
				obsCh <- rec
			}
		}
	}()

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{"ok":true}`)
	}, database.UpstreamRuntime{
		ConcurrencyLimit:         1,
		CooldownMilliseconds:     60000,
		CooldownTransportFailure: true,
	}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
		CapacityWaitTimeoutMs: 5000,
		CapacityWaitMaxQueue:  1,
	}, u.upstreamID)

	r0 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	<-entered

	// r1 fills the single queue slot (max_queue=1), then cancels.
	cancelCtx, cancel := context.WithCancel(t.Context())
	r1 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r1 <- env.sendChat(cancelCtx, key, `{"model":"m1"}`, nil) }()
	waitUntil(t, 2*time.Second, "r1 queued", func() bool { return env.queuedCount() == 1 })

	cancel()
	res1 := <-r1
	waitUntil(t, 2*time.Second, "r1 removed from queue", func() bool { return env.queuedCount() == 0 })

	// No error body should be written for canceled request.
	if res1.Body.Len() != 0 {
		t.Fatalf("expected empty response body on canceled wait, got %d %s", res1.Code, res1.Body.String())
	}

	// Verify observation recorded stage="canceled" with 0 attempts.
	select {
	case rec := <-obsCh:
		if rec.Stage != "canceled" || len(rec.Attempts) != 0 {
			t.Fatalf("unexpected canceled observation: stage=%q attempts=%d", rec.Stage, len(rec.Attempts))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing observation record for canceled request")
	}

	// No cooldown should have been triggered.
	if h := env.runtime.Health(time.Now(), u.upstreamID); len(h.Cooldowns) != 0 {
		t.Fatalf("expected no cooldown on cancel, got %+v", h.Cooldowns)
	}

	// Because r1 freed its queue spot, r2 can now enqueue and succeed when r0 finishes!
	r2 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r2 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	waitUntil(t, 2*time.Second, "r2 queued in freed spot", func() bool { return env.queuedCount() == 1 })

	close(release)
	<-r0
	res2 := <-r2
	if res2.Code != http.StatusOK {
		t.Fatalf("expected r2 to succeed after r1 canceled, got %d %s", res2.Code, res2.Body.String())
	}
}

func TestCapacityWaitClientDeadlineWinsOverWaitTimeout(t *testing.T) {
	env := newCapacityTestEnv(t)
	obsCh := make(chan observation.Request, 16)
	go func() {
		for {
			select {
			case <-t.Context().Done():
				return
			case rec := <-env.runtime.observations:
				obsCh <- rec
			}
		}
	}()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{"ok":true}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
		CapacityWaitTimeoutMs: 500,
		CapacityWaitMaxQueue:  2,
	}, u.upstreamID)

	r0 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	<-entered

	reqCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	res := env.sendChat(reqCtx, key, `{"model":"m1"}`, nil)
	if res.Body.Len() != 0 {
		t.Fatalf("expected no 429 error response when client deadline fires first, got %d %s", res.Code, res.Body.String())
	}
	select {
	case rec := <-obsCh:
		if rec.Stage != "canceled" || len(rec.Attempts) != 0 || rec.ErrorCode != "" {
			t.Fatalf("expected canceled observation without error code, got stage=%q attempts=%d err=%q", rec.Stage, len(rec.Attempts), rec.ErrorCode)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing observation record for deadline-canceled request")
	}

	close(release)
	<-r0
}

func TestCapacityWaitInFlightStageVisibility(t *testing.T) {
	env := newCapacityTestEnv(t)
	entered := make(chan chan struct{}, 2)
	u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		rel := make(chan struct{})
		entered <- rel
		<-rel
		_, _ = io.WriteString(w, `{"ok":true}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
		CapacityWaitTimeoutMs: 5000,
		CapacityWaitMaxQueue:  5,
	}, u.upstreamID)

	r0 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()
	rel0 := <-entered

	r1 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, nil) }()

	// Observe waiting_capacity stage in Runtime.InFlight snapshot.
	var waitingID string
	waitUntil(t, 2*time.Second, "waiting_capacity in-flight stage", func() bool {
		snap := env.runtime.InFlight(time.Now(), InFlightQuery{})
		for _, item := range snap.Items {
			if item.Stage == "waiting_capacity" && item.CurrentAttempt == nil {
				waitingID = item.ID
				return true
			}
		}
		return false
	})

	// Release r0 -> r1 acquires slot and transitions to attempt stage with CurrentAttempt != nil.
	close(rel0)
	rel1 := <-entered
	<-r0

	waitUntil(t, 2*time.Second, "r1 transitions to attempt stage", func() bool {
		snap := env.runtime.InFlight(time.Now(), InFlightQuery{})
		for _, item := range snap.Items {
			if item.ID == waitingID && item.Stage == "attempt" && item.CurrentAttempt != nil {
				return true
			}
		}
		return false
	})

	close(rel1)
	if res1 := <-r1; res1.Code != http.StatusOK {
		t.Fatalf("expected r1 200, got %d %s", res1.Code, res1.Body.String())
	}
}

func TestCapacityWaitSSEKeepAlivePrecommitClean429(t *testing.T) {
	prevInterval := sseKeepAliveInterval
	prevDelay := sseKeepAlivePrecommitDelay
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 10 * time.Millisecond
	}
	sseKeepAlivePrecommitDelay = func(routing database.Routing) time.Duration {
		if !routing.SSEKeepAlivePrecommitEnabled() {
			return 0
		}
		return 10 * time.Millisecond
	}
	t.Cleanup(func() {
		sseKeepAliveInterval = prevInterval
		sseKeepAlivePrecommitDelay = prevDelay
	})

	env := newCapacityTestEnv(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		SSEKeepAliveIntervalSec:       1,
		SSEKeepAlivePrecommit:         true,
		SSEKeepAlivePrecommitDelaySec: 1,
		CapacityWaitMode:              database.CapacityWaitModeWaitWhenExhausted,
		CapacityWaitTimeoutMs:         60,
		CapacityWaitMaxQueue:          1,
	}, u.upstreamID)

	r0 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r0 <- env.sendChat(t.Context(), key, `{"model":"m1","stream":true}`, nil) }()
	<-entered

	// r1 queues and waits 60ms (> 10ms precommit delay!), must STILL get clean HTTP 429 JSON, not 200 SSE!
	r1 := make(chan *httptest.ResponseRecorder, 1)
	go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1","stream":true}`, nil) }()
	waitUntil(t, 2*time.Second, "r1 queued", func() bool { return env.queuedCount() == 1 })

	// r2 hits queue full while r1 is waiting -> must get clean HTTP 429 JSON capacity_queue_full.
	res2 := env.sendChat(t.Context(), key, `{"model":"m1","stream":true}`, nil)
	if res2.Code != http.StatusTooManyRequests || !strings.Contains(res2.Header().Get("Content-Type"), "application/json") ||
		decodeGatewayErrorCode(t, res2.Body.Bytes()) != "capacity_queue_full" {
		t.Fatalf("expected clean 429 JSON capacity_queue_full, got %d ct=%q body=%s", res2.Code, res2.Header().Get("Content-Type"), res2.Body.String())
	}

	res1 := <-r1
	if res1.Code != http.StatusTooManyRequests || !strings.Contains(res1.Header().Get("Content-Type"), "application/json") ||
		decodeGatewayErrorCode(t, res1.Body.Bytes()) != "capacity_wait_timeout" {
		t.Fatalf("expected clean 429 JSON capacity_wait_timeout, got %d ct=%q body=%s", res1.Code, res1.Header().Get("Content-Type"), res1.Body.String())
	}

	close(release)
	<-r0
}

func TestCapacityWaitDoesNotQueueOnFailoverSubsequentAttempt(t *testing.T) {
	env := newCapacityTestEnv(t)
	backupEntered := make(chan struct{}, 1)
	backupRelease := make(chan struct{})

	primary := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"primary_503"}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 10}, 0, 0)

	backup := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
		backupEntered <- struct{}{}
		<-backupRelease
		_, _ = io.WriteString(w, `{"target":"backup"}`)
	}, database.UpstreamRuntime{ConcurrencyLimit: 1, Priority: 0}, 0, 0)

	_, key := env.addProfileAndKey(t, database.Routing{
		Selection:             "priority",
		AllowRetries:          true,
		MaxAttempts:           3,
		FailoverStatuses:      []int{503},
		CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
		CapacityWaitTimeoutMs: 5000,
		CapacityWaitMaxQueue:  5,
	}, primary.upstreamID, backup.upstreamID)
	_, backupOnlyKey := env.addProfileAndKey(t, database.Routing{}, backup.upstreamID)

	// Occupy backup's single slot.
	rb := make(chan *httptest.ResponseRecorder, 1)
	go func() { rb <- env.sendChat(t.Context(), backupOnlyKey, `{"model":"m1"}`, nil) }()
	<-backupEntered

	// Primary returns 503; backup is full. Subsequent attempt MUST NOT queue — stops immediately with primary's 503!
	start := time.Now()
	res := env.sendChat(t.Context(), key, `{"model":"m1"}`, nil)
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "primary_503") {
		t.Fatalf("expected immediate primary 503 without queuing, got %d %s", res.Code, res.Body.String())
	}
	if time.Since(start) > 1*time.Second {
		t.Fatalf("subsequent attempt queued unexpectedly: %v", time.Since(start))
	}

	close(backupRelease)
	<-rb
}

func TestCapacityWaitSoftAffinityNoDeadlockAndRechecksAfterWakeup(t *testing.T) {
	t.Run("same session on capacity=1 does not deadlock", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		entered := make(chan chan struct{}, 2)
		u := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			rel := make(chan struct{})
			entered <- rel
			<-rel
			_, _ = io.WriteString(w, `{"ok":true}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			SoftAffinity:          true,
			SessionSources:        []sessionkey.Source{{ID: "hdr", Kind: sessionkey.Header, Name: "X-Session-ID"}},
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u.upstreamID)

		hdr := map[string]string{"X-Session-ID": "sess-1"}
		r1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r1 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, hdr) }()
		rel1 := <-entered

		r2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { r2 <- env.sendChat(t.Context(), key, `{"model":"m1"}`, hdr) }()
		waitUntil(t, 2*time.Second, "r2 queued with same session", func() bool { return env.queuedCount() == 1 })

		close(rel1)
		rel2 := <-entered
		close(rel2)

		res1, res2 := <-r1, <-r2
		if res1.Code != http.StatusOK || res2.Code != http.StatusOK {
			t.Fatalf("expected both 200, got r1=%d r2=%d", res1.Code, res2.Code)
		}
	})

	t.Run("re-checks soft affinity after wakeup when both targets free", func(t *testing.T) {
		env := newCapacityTestEnv(t)
		t1Entered := make(chan chan struct{}, 4)
		t2Entered := make(chan chan struct{}, 4)

		u1 := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			rel := make(chan struct{})
			t1Entered <- rel
			<-rel
			_, _ = io.WriteString(w, `{"target":"u1"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Weight: 1}, 0, 0)
		u2 := env.addUpstream(t, func(w http.ResponseWriter, req *http.Request) {
			rel := make(chan struct{})
			t2Entered <- rel
			<-rel
			_, _ = io.WriteString(w, `{"target":"u2"}`)
		}, database.UpstreamRuntime{ConcurrencyLimit: 1, Weight: 1000}, 0, 0)

		_, key := env.addProfileAndKey(t, database.Routing{
			Selection:             "weighted",
			SoftAffinity:          true,
			SessionSources:        []sessionkey.Source{{ID: "hdr", Kind: sessionkey.Header, Name: "X-Session-ID"}},
			CapacityWaitMode:      database.CapacityWaitModeWaitWhenExhausted,
			CapacityWaitTimeoutMs: 5000,
			CapacityWaitMaxQueue:  5,
		}, u1.upstreamID, u2.upstreamID)
		_, u1Only := env.addProfileAndKey(t, database.Routing{}, u1.upstreamID)
		_, u2Only := env.addProfileAndKey(t, database.Routing{}, u2.upstreamID)

		// Occupy u2 first so initial request with sess-sticky binds affinity to u1.
		occ2 := make(chan *httptest.ResponseRecorder, 1)
		go func() { occ2 <- env.sendChat(t.Context(), u2Only, `{"model":"m1"}`, nil) }()
		relOcc2 := <-t2Entered

		hdr := map[string]string{"X-Session-ID": "sess-sticky"}
		seed := make(chan *httptest.ResponseRecorder, 1)
		go func() { seed <- env.sendChat(t.Context(), key, `{"model":"m1"}`, hdr) }()
		relSeed := <-t1Entered
		close(relSeed)
		if res := <-seed; res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"u1"`) {
			t.Fatalf("expected seed to bind u1, got %d %s", res.Code, res.Body.String())
		}

		// Now occupy u1 too (u2 is still occupied).
		occ1 := make(chan *httptest.ResponseRecorder, 1)
		go func() { occ1 <- env.sendChat(t.Context(), u1Only, `{"model":"m1"}`, nil) }()
		relOcc1 := <-t1Entered

		// Send request with sess-sticky -> both full -> enters queue.
		rWait := make(chan *httptest.ResponseRecorder, 1)
		go func() { rWait <- env.sendChat(t.Context(), key, `{"model":"m1"}`, hdr) }()
		waitUntil(t, 2*time.Second, "sticky waiter queued", func() bool { return env.queuedCount() == 1 })

		// Release u1 first -> waiter wakes up and selects u1 (its sticky target).
		close(relOcc1)
		<-occ1
		relWait := <-t1Entered
		close(relWait)
		close(relOcc2)
		<-occ2

		resWait := <-rWait
		if resWait.Code != http.StatusOK || !strings.Contains(resWait.Body.String(), `"u1"`) {
			t.Fatalf("expected sticky waiter to get u1, got %d %s", resWait.Code, resWait.Body.String())
		}
	})
}
