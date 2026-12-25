package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

const (
	// targetTokenTTL bounds how long a transcribed window stays authorized for
	// a follow-up input operation. A transcription plus the user's confirmation
	// easily fits in this window.
	targetTokenTTL  = 10 * time.Minute
	maxTargetTokens = 64
)

// targetTokens issues short-lived opaque tokens bound to a foreground window.
// The phone sends a token with an input message; the receiver then refuses to
// type unless the token still names the current foreground window. This keeps
// focus changes during a potentially long transcription from redirecting the
// text into another application.
type targetTokens struct {
	mu      sync.Mutex
	entries map[string]targetTokenEntry
}

type targetTokenEntry struct {
	targetID string
	expires  time.Time
}

func newTargetTokens() *targetTokens {
	return &targetTokens{entries: map[string]targetTokenEntry{}}
}

func (t *targetTokens) issue(targetID string) string {
	if targetID == "" {
		return ""
	}
	var buf [16]byte
	var id string
	if _, err := rand.Read(buf[:]); err == nil {
		id = hex.EncodeToString(buf[:])
	} else {
		id = fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, e := range t.entries {
		if now.After(e.expires) {
			delete(t.entries, k)
		}
	}
	if len(t.entries) >= maxTargetTokens {
		// Evict the entry closest to expiry so the map stays bounded.
		var oldestKey string
		var oldest time.Time
		for k, e := range t.entries {
			if oldestKey == "" || e.expires.Before(oldest) {
				oldestKey, oldest = k, e.expires
			}
		}
		delete(t.entries, oldestKey)
	}
	t.entries[id] = targetTokenEntry{targetID: targetID, expires: now.Add(targetTokenTTL)}
	return id
}

func (t *targetTokens) lookup(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[token]
	if !ok {
		return "", false
	}
	if time.Now().After(e.expires) {
		delete(t.entries, token)
		return "", false
	}
	return e.targetID, true
}

func (t *targetTokens) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = map[string]targetTokenEntry{}
}
