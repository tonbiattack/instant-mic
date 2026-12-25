package server

import (
	"sync"
	"time"

	"github.com/tonbiattack/instant-mic/internal/protocol"
)

// dedupe remembers recently executed operation IDs so a client retry after a
// lost ACK cannot type or press twice.
//
// It also tracks in-flight operations: a duplicate request that arrives while
// the first one is still running waits for it and gets the same outcome, so
// two connections sending the same ID can never both type or press keys.
type dedupe struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]*dedupeEntry
	order   []string
	max     int
}

type dedupeEntry struct {
	ack      AckResult
	expires  time.Time
	pending  bool
	finished chan struct{}
}

// AckResult is the cached outcome of an operation.
type AckResult struct {
	OK        bool
	Applied   string
	Error     string
	ElapsedMS int64
	Duplicate bool
	// Transcript is set only for a completed local transcription.
	Transcript string
	// TargetChanged reports that the foreground window moved.
	TargetChanged bool
	// Target describes the foreground window when the result was produced.
	Target *protocol.FocusTarget
	// TargetToken authorizes a follow-up against the same window.
	TargetToken string
	// Partial marks an input action that may have changed only part of the
	// requested text or keys; internal only, never sent on the wire.
	Partial bool
}

func newDedupe(ttl time.Duration, max int) *dedupe {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if max <= 0 {
		max = 512
	}
	return &dedupe{ttl: ttl, entries: map[string]*dedupeEntry{}, max: max}
}

// Lookup returns a cached result when the ID was already executed and finished.
func (d *dedupe) Lookup(id string) (AckResult, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.entries[id]
	if !ok {
		return AckResult{}, false
	}
	if e.pending {
		return AckResult{}, false
	}
	if time.Now().After(e.expires) {
		delete(d.entries, id)
		return AckResult{}, false
	}
	res := e.ack
	res.Duplicate = true
	return res, true
}

// Store records the result of an executed operation.
func (d *dedupe) Store(id string, res AckResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.finishLocked(id, res)
	d.pruneLocked(time.Now())
}

// acquire claims an operation ID for execution.
//
// It returns either a cached/waited result (done=true, caller must not run fn)
// or leader=true meaning the caller owns the execution and must call release
// exactly once with the outcome.
func (d *dedupe) acquire(id string) (res AckResult, done bool, release func(AckResult), leader bool) {
	d.mu.Lock()
	now := time.Now()
	e, ok := d.entries[id]
	if ok && !e.pending && now.After(e.expires) {
		delete(d.entries, id)
		ok = false
	}
	if ok {
		if e.pending {
			ch := e.finished
			d.mu.Unlock()
			<-ch
			cached, found := d.Lookup(id)
			if found {
				return cached, true, nil, false
			}
			return AckResult{OK: false, Error: "実行中の操作が完了しませんでした"}, true, nil, false
		}
		out := e.ack
		out.Duplicate = true
		d.mu.Unlock()
		return out, true, nil, false
	}
	if len(d.entries) >= d.max {
		d.pruneLocked(now)
	}
	entry := &dedupeEntry{pending: true, finished: make(chan struct{})}
	d.entries[id] = entry
	d.order = append(d.order, id)
	d.mu.Unlock()

	released := false
	return AckResult{}, false, func(result AckResult) {
		if released {
			return
		}
		released = true
		d.mu.Lock()
		defer d.mu.Unlock()
		if cur, ok := d.entries[id]; ok && cur == entry {
			cur.ack = result
			cur.pending = false
			cur.expires = time.Now().Add(d.ttl)
			close(cur.finished)
		}
		d.pruneLocked(time.Now())
	}, true
}

// Do runs fn at most once for id. A duplicate that arrives while fn is running
// waits for it and gets the same result marked as duplicate.
func (d *dedupe) Do(id string, fn func() AckResult) AckResult {
	cached, done, release, leader := d.acquire(id)
	if done {
		return cached
	}
	if !leader {
		return AckResult{OK: false, Error: "操作を実行できませんでした"}
	}
	var res AckResult
	func() {
		defer func() {
			if r := recover(); r != nil {
				res = AckResult{OK: false, Error: "処理中にエラーが起きました"}
				release(res)
				panic(r)
			}
		}()
		res = fn()
	}()
	release(res)
	return res
}

func (d *dedupe) finishLocked(id string, res AckResult) {
	now := time.Now()
	e, ok := d.entries[id]
	if !ok {
		e = &dedupeEntry{}
		d.entries[id] = e
		d.order = append(d.order, id)
	}
	if e.pending {
		e.pending = false
		e.expires = now.Add(d.ttl)
		e.ack = res
		close(e.finished)
		return
	}
	e.ack = res
	e.expires = now.Add(d.ttl)
}

func (d *dedupe) pruneLocked(now time.Time) {
	kept := d.order[:0]
	for _, id := range d.order {
		e, ok := d.entries[id]
		if !ok {
			continue
		}
		if !e.pending && now.After(e.expires) {
			delete(d.entries, id)
			continue
		}
		kept = append(kept, id)
	}
	d.order = kept

	for len(d.entries) > d.max && len(d.order) > 0 {
		evicted := false
		for i, id := range d.order {
			e := d.entries[id]
			if e == nil || e.pending {
				continue
			}
			delete(d.entries, id)
			d.order = append(d.order[:i], d.order[i+1:]...)
			evicted = true
			break
		}
		if !evicted {
			break
		}
	}
}
