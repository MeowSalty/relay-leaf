package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/sessionkey"
)

const defaultGlobalCapacityWaitQueue = 4096

type attemptPermit struct {
	runtime *Runtime
	ctx     context.Context
	cancel  context.CancelFunc
	entry   *invocation
	ids     [3]database.Restriction
	once    sync.Once
}

func (p *attemptPermit) release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.cancel()
		r := p.runtime
		r.mu.Lock()
		delete(r.invocations, p.entry)
		for _, id := range p.ids[1:] {
			r.occupied[id]--
			if r.occupied[id] <= 0 {
				delete(r.occupied, id)
			}
		}
		r.notifyCapacityWaitersLocked()
		r.mu.Unlock()
	})
}

func (r *Runtime) confirmPermit(ctx context.Context, permit *attemptPermit, key database.ExecutionKey, selected target, op operation, model string) (context.Context, func(), error) {
	if permit == nil {
		return r.begin(ctx, key, selected, op, model)
	}
	r.mu.Lock()
	if ctx.Err() != nil {
		r.mu.Unlock()
		permit.release()
		return nil, nil, ctx.Err()
	}
	blocked, _ := r.targetBlockedLocked(selected, op, model, time.Now())
	if permit.ctx.Err() != nil ||
		!r.eligible(permit.ids[0], key.Generation) ||
		!r.eligible(permit.ids[1], selected.upstream.Generation) ||
		!r.eligible(permit.ids[2], selected.credential.Generation) ||
		blocked {
		r.mu.Unlock()
		permit.release()
		return nil, nil, ErrRestricted
	}
	r.mu.Unlock()
	return permit.ctx, permit.release, nil
}

type capacityWaiter struct {
	profileID int64
	key       database.ExecutionKey
	op        operation
	watch     []candidateModel
	wake      chan struct{}
	removed   bool
}

func signalWaiter(w *capacityWaiter) {
	if w == nil || w.removed {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

type capacityReservations struct {
	reserved map[database.Restriction]int
}

func (c *capacityReservations) reserve(id database.Restriction) {
	if c.reserved == nil {
		c.reserved = make(map[database.Restriction]int)
	}
	c.reserved[id]++
}

func (r *Runtime) globalCapacityWaitCapLocked() int {
	if r.maxCapacityWaitQueue > 0 {
		return r.maxCapacityWaitQueue
	}
	return defaultGlobalCapacityWaitQueue
}

func (r *Runtime) resourceAvailableLocked(id database.Restriction, res *capacityReservations) bool {
	limit := r.limits[id]
	if limit == 0 {
		return true
	}
	used := r.occupied[id]
	if res != nil && res.reserved != nil {
		used += res.reserved[id]
	}
	return used < limit
}

func (r *Runtime) candidateNonFaultLocked(c candidateModel, op operation, now time.Time) bool {
	upRes := database.Restriction{Kind: database.RestrictUpstream, ID: c.upstream.ID}
	credRes := database.Restriction{Kind: database.RestrictCredential, ID: c.credential.ID}
	if !r.eligible(upRes, c.upstream.Generation) || !r.eligible(credRes, c.credential.Generation) {
		return false
	}
	blocked, _ := r.targetBlockedLocked(c.target, op, c.wire, now)
	return !blocked
}

func (r *Runtime) candidateHasCapacityLocked(c candidateModel, res *capacityReservations) bool {
	upRes := database.Restriction{Kind: database.RestrictUpstream, ID: c.upstream.ID}
	credRes := database.Restriction{Kind: database.RestrictCredential, ID: c.credential.ID}
	return r.resourceAvailableLocked(upRes, res) && r.resourceAvailableLocked(credRes, res)
}

// accountEarlierWaitersLocked walks r.capacityWaiters in FIFO order up to self (or all waiters
// when self == nil), reserves 1 slot per constrained resource for each earlier runnable waiter,
// and optionally signals runnable or fault-blocked waiters.
// Caller must hold r.mu.
func (r *Runtime) accountEarlierWaitersLocked(self *capacityWaiter, now time.Time, signal bool) *capacityReservations {
	if len(r.capacityWaiters) == 0 {
		return nil
	}
	if self != nil && r.capacityWaiters[0] == self {
		return nil
	}
	var res capacityReservations
	var seen map[database.Restriction]struct{}
	for _, w := range r.capacityWaiters {
		if w == self {
			break
		}
		if w.removed {
			continue
		}
		if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: w.key.ID}, w.key.Generation) {
			if signal {
				signalWaiter(w)
			}
			continue
		}
		hasNonFault := false
		runnable := false
		if seen != nil {
			clear(seen)
		}
		for _, c := range w.watch {
			if !r.candidateNonFaultLocked(c, w.op, now) {
				continue
			}
			hasNonFault = true
			if r.candidateHasCapacityLocked(c, &res) {
				runnable = true
				upRes := database.Restriction{Kind: database.RestrictUpstream, ID: c.upstream.ID}
				credRes := database.Restriction{Kind: database.RestrictCredential, ID: c.credential.ID}
				if r.limits[upRes] > 0 {
					if seen == nil {
						seen = make(map[database.Restriction]struct{})
					}
					seen[upRes] = struct{}{}
				}
				if r.limits[credRes] > 0 {
					if seen == nil {
						seen = make(map[database.Restriction]struct{})
					}
					seen[credRes] = struct{}{}
				}
			}
		}
		if !hasNonFault {
			if signal {
				signalWaiter(w)
			}
			continue
		}
		if runnable {
			if signal {
				signalWaiter(w)
			}
			for id := range seen {
				res.reserve(id)
			}
		}
	}
	return &res
}

func (r *Runtime) notifyCapacityWaitersLocked() {
	if len(r.capacityWaiters) == 0 {
		return
	}
	r.accountEarlierWaitersLocked(nil, time.Now(), true)
}

func (r *Runtime) enqueueCapacityWaiterLocked(profileID int64, perProfileCap int, key database.ExecutionKey, op operation, watch []candidateModel) (*capacityWaiter, string, int, int) {
	if r.capacityQueuedByProf == nil {
		r.capacityQueuedByProf = make(map[int64]int)
	}
	profileQueued := r.capacityQueuedByProf[profileID]
	totalQueued := len(r.capacityWaiters)
	if profileQueued >= perProfileCap {
		return nil, "profile_queue_full", profileQueued, totalQueued
	}
	if totalQueued >= r.globalCapacityWaitCapLocked() {
		return nil, "global_queue_full", profileQueued, totalQueued
	}
	w := &capacityWaiter{
		profileID: profileID,
		key:       key,
		op:        op,
		watch:     watch,
		wake:      make(chan struct{}, 1),
	}
	r.capacityWaiters = append(r.capacityWaiters, w)
	r.capacityQueuedByProf[profileID] = profileQueued + 1
	return w, "", profileQueued + 1, totalQueued + 1
}

func (r *Runtime) removeCapacityWaiterLocked(w *capacityWaiter) {
	if w == nil || w.removed {
		return
	}
	w.removed = true
	if idx := slices.Index(r.capacityWaiters, w); idx >= 0 {
		r.capacityWaiters = slices.Delete(r.capacityWaiters, idx, idx+1)
	}
	if r.capacityQueuedByProf != nil {
		if count := r.capacityQueuedByProf[w.profileID] - 1; count > 0 {
			r.capacityQueuedByProf[w.profileID] = count
		} else {
			delete(r.capacityQueuedByProf, w.profileID)
		}
	}
	r.notifyCapacityWaitersLocked()
}

func (r *Runtime) removeCapacityWaiter(w *capacityWaiter) {
	if w == nil {
		return
	}
	r.mu.Lock()
	r.removeCapacityWaiterLocked(w)
	r.mu.Unlock()
}

func (r *Runtime) classifyCandidatesLocked(self *capacityWaiter, pool []candidateModel, op operation, now time.Time) (nonFault []candidateModel, available []candidateModel) {
	res := r.accountEarlierWaitersLocked(self, now, true)
	nonFault = make([]candidateModel, 0, len(pool))
	available = make([]candidateModel, 0, len(pool))
	for _, c := range pool {
		if !r.candidateNonFaultLocked(c, op, now) {
			continue
		}
		nonFault = append(nonFault, c)
		if r.candidateHasCapacityLocked(c, res) {
			available = append(available, c)
		}
	}
	return nonFault, available
}

func (r *Runtime) tryAcquireSingleLocked(ctx context.Context, key database.ExecutionKey, selected candidateModel, op operation, self *capacityWaiter, now time.Time) (*attemptPermit, bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	ids := [3]database.Restriction{
		{Kind: database.RestrictKey, ID: key.ID},
		{Kind: database.RestrictUpstream, ID: selected.upstream.ID},
		{Kind: database.RestrictCredential, ID: selected.credential.ID},
	}
	if !r.eligible(ids[0], key.Generation) ||
		!r.eligible(ids[1], selected.upstream.Generation) ||
		!r.eligible(ids[2], selected.credential.Generation) {
		return nil, false
	}
	blocked, _ := r.targetBlockedLocked(selected.target, op, selected.wire, now)
	if blocked {
		return nil, false
	}
	res := r.accountEarlierWaitersLocked(self, now, true)
	if !r.candidateHasCapacityLocked(selected, res) {
		return nil, false
	}
	permitCtx, cancel := context.WithCancel(ctx)
	entry := &invocation{targets: ids, cancel: cancel}
	r.invocations[entry] = struct{}{}
	r.occupied[ids[1]]++
	r.occupied[ids[2]]++
	return &attemptPermit{
		runtime: r,
		ctx:     permitCtx,
		cancel:  cancel,
		entry:   entry,
		ids:     ids,
	}, true
}

type admissionError struct {
	status  int
	code    string
	message string
}

type acquireOutcome int

const (
	acquireSucceeded acquireOutcome = iota
	acquireCanceled
	acquireAllCapacityFull
	acquireKeyIneligible
	acquireWatchFaultBlocked
	acquireError
	acquireStillBusy
)

func unlockAffinity(guard affinityGuard) {
	if guard.unlock != nil {
		guard.unlock()
	}
}

func noTargetError() *admissionError {
	return &admissionError{
		status:  http.StatusServiceUnavailable,
		code:    "no_target",
		message: "no currently available upstream target",
	}
}

func selectionUnavailableError() *admissionError {
	return &admissionError{
		status:  http.StatusServiceUnavailable,
		code:    "selection_unavailable",
		message: "multiple targets require an explicit selection policy",
	}
}

func (r *Runtime) tryAcquireImmediate(ctx context.Context, key database.ExecutionKey, profile *plan, op operation, originalModel modelFact, session sessionkey.Fact, reqLogger *slog.Logger, pool []candidateModel) (candidateModel, *attemptPermit, affinityGuard, acquireOutcome, *admissionError) {
	for {
		if ctx.Err() != nil {
			return candidateModel{}, nil, affinityGuard{}, acquireCanceled, nil
		}
		var affinity affinityGuard
		if profile.routing.SoftAffinity {
			affinity = r.lockAffinity(session, key.ID, op, originalModel.value, originalModel.usable())
			affinity.logger = reqLogger
		}
		r.mu.Lock()
		now := time.Now()
		if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
			r.mu.Unlock()
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireError, noTargetError()
		}
		nonFault, available := r.classifyCandidatesLocked(nil, pool, op, now)
		r.mu.Unlock()
		if len(nonFault) == 0 {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireError, noTargetError()
		}
		if len(available) == 0 {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireAllCapacityFull, nil
		}
		selected, ok := r.selectWithAffinity(affinity, available, profile.routing, op.native)
		if !ok {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireError, selectionUnavailableError()
		}
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireCanceled, nil
		}
		permit, acquired := r.tryAcquireSingleLocked(ctx, key, selected, op, nil, time.Now())
		r.mu.Unlock()
		if acquired {
			return selected, permit, affinity, acquireSucceeded, nil
		}
		unlockAffinity(affinity)
	}
}

func (r *Runtime) tryAcquireQueued(ctx context.Context, key database.ExecutionKey, profile *plan, op operation, originalModel modelFact, session sessionkey.Fact, reqLogger *slog.Logger, w *capacityWaiter, watchPool []candidateModel) (candidateModel, *attemptPermit, affinityGuard, acquireOutcome, *admissionError) {
	for {
		if ctx.Err() != nil {
			return candidateModel{}, nil, affinityGuard{}, acquireCanceled, nil
		}
		var affinity affinityGuard
		if profile.routing.SoftAffinity {
			affinity = r.lockAffinity(session, key.ID, op, originalModel.value, originalModel.usable())
			affinity.logger = reqLogger
		}
		r.mu.Lock()
		now := time.Now()
		if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
			r.mu.Unlock()
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireKeyIneligible, noTargetError()
		}
		nonFault, available := r.classifyCandidatesLocked(w, watchPool, op, now)
		r.mu.Unlock()
		if len(nonFault) == 0 {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireWatchFaultBlocked, noTargetError()
		}
		if len(available) == 0 {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireStillBusy, nil
		}
		selected, ok := r.selectWithAffinity(affinity, available, profile.routing, op.native)
		if !ok {
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireError, selectionUnavailableError()
		}
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			unlockAffinity(affinity)
			return candidateModel{}, nil, affinityGuard{}, acquireCanceled, nil
		}
		permit, acquired := r.tryAcquireSingleLocked(ctx, key, selected, op, w, time.Now())
		if acquired {
			r.removeCapacityWaiterLocked(w)
			r.mu.Unlock()
			return selected, permit, affinity, acquireSucceeded, nil
		}
		r.mu.Unlock()
		unlockAffinity(affinity)
	}
}

// acquireImmediateNoAffinity atomically selects and acquires a permit for subsequent attempts
// (ordinal > 1) with last-slot race re-evaluation and strictly NO capacity queuing.
func (r *Runtime) acquireImmediateNoAffinity(ctx context.Context, key database.ExecutionKey, profile *plan, op operation, pool []candidateModel) (candidateModel, *attemptPermit, acquireOutcome) {
	for {
		if ctx.Err() != nil {
			return candidateModel{}, nil, acquireCanceled
		}
		r.mu.Lock()
		now := time.Now()
		if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
			r.mu.Unlock()
			return candidateModel{}, nil, acquireError
		}
		_, available := r.classifyCandidatesLocked(nil, pool, op, now)
		r.mu.Unlock()
		if len(available) == 0 {
			return candidateModel{}, nil, acquireError
		}
		selected, ok := selectCandidateDynamic(available, profile.routing, op.native, r.dynamicHealth, time.Now().UTC())
		if !ok {
			return candidateModel{}, nil, acquireError
		}
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			return candidateModel{}, nil, acquireCanceled
		}
		permit, acquired := r.tryAcquireSingleLocked(ctx, key, selected, op, nil, time.Now())
		r.mu.Unlock()
		if acquired {
			return selected, permit, acquireSucceeded
		}
	}
}

func (r *Runtime) acquireFirstAdmission(
	ctx context.Context,
	key database.ExecutionKey,
	profile *plan,
	op operation,
	originalModel modelFact,
	session sessionkey.Fact,
	candidates []candidateModel,
	activeReq *activeRequest,
	reqLogger *slog.Logger,
) (candidateModel, *attemptPermit, affinityGuard, *admissionError) {
	mode := profile.routing.EffectiveCapacityWaitMode()
	if mode == database.CapacityWaitModeReject {
		selected, permit, affinity, state, admErr := r.tryAcquireImmediate(ctx, key, profile, op, originalModel, session, reqLogger, candidates)
		switch state {
		case acquireSucceeded:
			return selected, permit, affinity, nil
		case acquireCanceled:
			return candidateModel{}, nil, affinityGuard{}, nil
		case acquireError:
			return candidateModel{}, nil, affinityGuard{}, admErr
		default:
			return candidateModel{}, nil, affinityGuard{}, noTargetError()
		}
	}

	waitHighest := mode == database.CapacityWaitModeWaitHighestPriority && profile.routing.Selection == "priority"
	var w *capacityWaiter
	var watchPool []candidateModel

	for {
		if ctx.Err() != nil {
			return candidateModel{}, nil, affinityGuard{}, nil
		}
		if !waitHighest {
			selected, permit, affinity, state, admErr := r.tryAcquireImmediate(ctx, key, profile, op, originalModel, session, reqLogger, candidates)
			switch state {
			case acquireSucceeded:
				return selected, permit, affinity, nil
			case acquireCanceled:
				return candidateModel{}, nil, affinityGuard{}, nil
			case acquireError:
				return candidateModel{}, nil, affinityGuard{}, admErr
			}

			r.mu.Lock()
			if ctx.Err() != nil {
				r.mu.Unlock()
				return candidateModel{}, nil, affinityGuard{}, nil
			}
			now := time.Now()
			if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
				r.mu.Unlock()
				return candidateModel{}, nil, affinityGuard{}, noTargetError()
			}
			nonFault, available := r.classifyCandidatesLocked(nil, candidates, op, now)
			if len(nonFault) == 0 {
				r.mu.Unlock()
				return candidateModel{}, nil, affinityGuard{}, noTargetError()
			}
			if len(available) > 0 {
				r.mu.Unlock()
				continue
			}
			watchPool = candidates
			var fullReason string
			var profQ, totalQ int
			w, fullReason, profQ, totalQ = r.enqueueCapacityWaiterLocked(profile.id, profile.routing.CapacityWaitMaxQueue, key, op, watchPool)
			globalCap := r.globalCapacityWaitCapLocked()
			r.mu.Unlock()
			if fullReason != "" {
				reqLogger.Warn("gateway.capacity.queue_full",
					"profile_id", profile.id,
					"mode", mode,
					"reason", fullReason,
					"profile_queued", profQ,
					"profile_max_queue", profile.routing.CapacityWaitMaxQueue,
					"global_queued", totalQ,
					"global_max_queue", globalCap,
				)
				return candidateModel{}, nil, affinityGuard{}, &admissionError{
					status:  http.StatusTooManyRequests,
					code:    "capacity_queue_full",
					message: "capacity wait queue is full",
				}
			}
			break
		}

		// wait_highest_priority with priority selection
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			return candidateModel{}, nil, affinityGuard{}, nil
		}
		now := time.Now()
		if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
			r.mu.Unlock()
			return candidateModel{}, nil, affinityGuard{}, noTargetError()
		}
		nonFault, _ := r.classifyCandidatesLocked(nil, candidates, op, now)
		if len(nonFault) == 0 {
			r.mu.Unlock()
			return candidateModel{}, nil, affinityGuard{}, noTargetError()
		}
		topTier := participatingCandidates(nonFault, profile.routing)
		_, availableTop := r.classifyCandidatesLocked(nil, topTier, op, now)
		if len(availableTop) > 0 {
			r.mu.Unlock()
			selected, permit, affinity, state, admErr := r.tryAcquireImmediate(ctx, key, profile, op, originalModel, session, reqLogger, topTier)
			switch state {
			case acquireSucceeded:
				return selected, permit, affinity, nil
			case acquireCanceled:
				return candidateModel{}, nil, affinityGuard{}, nil
			case acquireError:
				if admErr != nil && admErr.code == "selection_unavailable" {
					return candidateModel{}, nil, affinityGuard{}, admErr
				}
				// topTier may have become fault-blocked between checks; re-evaluate nonFault tiers.
				continue
			case acquireAllCapacityFull:
				// Last slot on topTier was taken in between; re-evaluate atomically.
				continue
			}
		}
		watchPool = topTier
		var fullReason string
		var profQ, totalQ int
		w, fullReason, profQ, totalQ = r.enqueueCapacityWaiterLocked(profile.id, profile.routing.CapacityWaitMaxQueue, key, op, watchPool)
		globalCap := r.globalCapacityWaitCapLocked()
		r.mu.Unlock()
		if fullReason != "" {
			reqLogger.Warn("gateway.capacity.queue_full",
				"profile_id", profile.id,
				"mode", mode,
				"reason", fullReason,
				"profile_queued", profQ,
				"profile_max_queue", profile.routing.CapacityWaitMaxQueue,
				"global_queued", totalQ,
				"global_max_queue", globalCap,
			)
			return candidateModel{}, nil, affinityGuard{}, &admissionError{
				status:  http.StatusTooManyRequests,
				code:    "capacity_queue_full",
				message: "capacity wait queue is full",
			}
		}
		break
	}

	defer r.removeCapacityWaiter(w)
	activeReq.setStage("waiting_capacity")

	timeout := profile.routing.CapacityWaitTimeout()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		if ctx.Err() != nil {
			r.removeCapacityWaiter(w)
			return candidateModel{}, nil, affinityGuard{}, nil
		}
		select {
		case <-ctx.Done():
			r.removeCapacityWaiter(w)
			return candidateModel{}, nil, affinityGuard{}, nil
		case <-w.wake:
			if ctx.Err() != nil {
				r.removeCapacityWaiter(w)
				return candidateModel{}, nil, affinityGuard{}, nil
			}
			selected, permit, affinity, state, admErr := r.tryAcquireQueued(ctx, key, profile, op, originalModel, session, reqLogger, w, watchPool)
			switch state {
			case acquireSucceeded:
				activeReq.setStage("routing")
				return selected, permit, affinity, nil
			case acquireCanceled:
				r.removeCapacityWaiter(w)
				return candidateModel{}, nil, affinityGuard{}, nil
			case acquireKeyIneligible, acquireError:
				r.removeCapacityWaiter(w)
				activeReq.setStage("routing")
				return candidateModel{}, nil, affinityGuard{}, admErr
			case acquireWatchFaultBlocked:
				r.removeCapacityWaiter(w)
				activeReq.setStage("routing")
				if !waitHighest {
					return candidateModel{}, nil, affinityGuard{}, noTargetError()
				}
				// All of originally watched topTier became fault-blocked:
				// immediately try ONE non-waiting acquisition across all candidates (no second wait).
				sel, p, aff, ovState, ovErr := r.tryAcquireImmediate(ctx, key, profile, op, originalModel, session, reqLogger, candidates)
				switch ovState {
				case acquireSucceeded:
					return sel, p, aff, nil
				case acquireCanceled:
					return candidateModel{}, nil, affinityGuard{}, nil
				case acquireError:
					return candidateModel{}, nil, affinityGuard{}, ovErr
				default:
					return candidateModel{}, nil, affinityGuard{}, noTargetError()
				}
			case acquireStillBusy:
				continue
			}
		case <-timer.C:
			if ctx.Err() != nil {
				r.removeCapacityWaiter(w)
				return candidateModel{}, nil, affinityGuard{}, nil
			}
			r.removeCapacityWaiter(w)
			if ctx.Err() != nil {
				return candidateModel{}, nil, affinityGuard{}, nil
			}
			activeReq.setStage("routing")
			// Single immediate non-waiting final check across ALL candidates (allows overflow for wait_highest_priority).
			selected, permit, affinity, state, admErr := r.tryAcquireImmediate(ctx, key, profile, op, originalModel, session, reqLogger, candidates)
			switch state {
			case acquireSucceeded:
				return selected, permit, affinity, nil
			case acquireCanceled:
				return candidateModel{}, nil, affinityGuard{}, nil
			case acquireError:
				return candidateModel{}, nil, affinityGuard{}, admErr
			default:
				reqLogger.Warn("gateway.capacity.wait_timeout",
					"profile_id", profile.id,
					"mode", mode,
					"timeout_ms", profile.routing.CapacityWaitTimeoutMs,
				)
				return candidateModel{}, nil, affinityGuard{}, &admissionError{
					status:  http.StatusTooManyRequests,
					code:    "capacity_wait_timeout",
					message: "timed out waiting for upstream capacity",
				}
			}
		}
	}
}
