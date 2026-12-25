package server

import "sync"

// undo remembers what the receiver last typed so a spoken "言い直し" can remove
// exactly that text.
//
// Only literal text insertions are tracked. Key actions (Enter, Backspace, …)
// change the target in ways the receiver cannot measure, so they clear the undo
// record: a later undo must not pretend to know the state of the document. The
// record is per connection because it describes that phone's last action.
//
// Each record also remembers the foreground window (TargetID) it was typed
// into. Focus changes while the phone is thinking must not let a later undo
// erase text in another application.
type undo struct {
	mu    sync.Mutex
	count int
	// targetID is the foreground window the text was typed into.
	targetID string
	// targetKnown is false when the window had no stable identifier; such a
	// record cannot be checked against the current focus and is never consumed
	// for erase.
	targetKnown bool
}

// undoStatus describes whether a pending undo can be applied to the current
// foreground window.
type undoStatus int

const (
	// undoNone: nothing was recorded.
	undoNone undoStatus = iota
	// undoReady: the record matches the current window and was returned.
	undoReady
	// undoTargetChanged: a record exists but the foreground window differs or
	// cannot be identified, so erasing would affect the wrong window.
	undoTargetChanged
)

// maxUndoCount matches the text length limit, so accumulated incremental
// phrases can never ask for an unbounded erase.
const maxUndoCount = 4000

func newUndo() *undo { return &undo{} }

// recordText remembers that count characters were just typed into the window
// identified by targetID.
func (u *undo) recordText(count int, targetID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if count < 0 {
		count = 0
	}
	u.count = count
	u.targetID = targetID
	u.targetKnown = targetID != ""
}

// addText extends the record by count characters in the same target window.
//
// A different window means the previous record no longer describes a
// contiguous insertion, so the record starts over for the new window rather
// than accumulating across applications.
func (u *undo) addText(count int, targetID string) {
	if count <= 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.targetKnown || u.targetID != targetID {
		u.count = count
		u.targetID = targetID
		u.targetKnown = targetID != ""
	} else {
		u.count += count
	}
	if u.count > maxUndoCount {
		u.count = maxUndoCount
	}
}

// invalidate forgets the record after an action the receiver cannot measure.
func (u *undo) invalidate() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.count = 0
	u.targetID = ""
	u.targetKnown = false
}

// take returns the pending count when currentTargetID matches the window the
// text was typed into, and clears the record. On a changed or unknown window
// the record is left untouched and the caller must refuse the erase.
func (u *undo) take(currentTargetID string) (int, undoStatus) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.count <= 0 {
		return 0, undoNone
	}
	if !u.targetKnown || currentTargetID == "" || u.targetID != currentTargetID {
		return 0, undoTargetChanged
	}
	count := u.count
	u.count = 0
	u.targetID = ""
	u.targetKnown = false
	return count, undoReady
}

// restore puts a count back after an erase that did not change the target.
func (u *undo) restore(count int, targetID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if count < 0 {
		count = 0
	}
	u.count = count
	u.targetID = targetID
	u.targetKnown = targetID != ""
}

// peek reports the pending count without consuming it, for diagnostics.
func (u *undo) peek() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.count
}
