// Package session keeps the per-visitor workspaces in memory: the uploaded
// configuration, the emulated file system and the trace history. Nothing is
// written to disk; a session ends when it is reset, when it stays idle for
// the TTL, when it is evicted to make room, or when the process stops. The
// browser keeps its own copy of the workspace and restores a lost session,
// so the server side is only a cache.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/ngx"
)

// Session is one visitor's workspace. Lock mu while using the fields.
type Session struct {
	ID string

	Mu       sync.Mutex
	Files    *ngx.FileSet
	Entry    string // chosen main file, "" = automatic
	Config   *ngx.Config
	LoadErr  error
	FS       ngx.FSOptions
	History  []HistoryItem
	Created  time.Time
	lastSeen time.Time // guarded by the store
	size     int64     // config bytes charged to the store, guarded by it
	nextID   int
}

// HistoryItem is one traced request.
type HistoryItem struct {
	ID       int         `json:"id"`
	Time     time.Time   `json:"time"`
	Request  ngx.Request `json:"request"`
	Kind     string      `json:"kind"`
	Status   int         `json:"status"`
	Location string      `json:"location,omitempty"`
	Target   string      `json:"target,omitempty"`
}

// MaxHistory is how many traced requests a session keeps.
const MaxHistory = 100

// AddHistory records a trace (newest first) and returns its id.
func (s *Session) AddHistory(h HistoryItem) int {
	s.nextID++
	h.ID = s.nextID
	s.History = append([]HistoryItem{h}, s.History...)
	if len(s.History) > MaxHistory {
		s.History = s.History[:MaxHistory]
	}
	return h.ID
}

// SetHistory replaces the history, e.g. when the browser restores a session.
func (s *Session) SetHistory(items []HistoryItem) {
	if len(items) > MaxHistory {
		items = items[:MaxHistory]
	}
	s.History = items
	s.nextID = 0
	for _, h := range items {
		s.nextID = max(s.nextID, h.ID)
	}
}

// Reload parses the files again.
func (s *Session) Reload() {
	if s.Files.Len() == 0 {
		s.Config, s.LoadErr = nil, nil
		return
	}
	s.Config, s.LoadErr = ngx.Load(s.Files, s.Entry)
}

// Store holds the sessions. When it is full, the least recently used
// session makes room: its browser restores it on the next request.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*Session
	ttl      time.Duration
	max      int   // sessions, 0 = no limit
	maxBytes int64 // config bytes over all sessions, 0 = no limit
	bytes    int64
	evicted  int
	now      func() time.Time
}

// NewStore creates a store; idle sessions expire after ttl and at most max
// sessions are kept.
func NewStore(ttl time.Duration, max int) *Store {
	return &Store{sessions: map[string]*Session{}, ttl: ttl, max: max, now: time.Now}
}

// SetMaxBytes limits the config bytes kept over all sessions.
func (st *Store) SetMaxBytes(n int64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.maxBytes = n
}

// TTL is the idle lifetime.
func (st *Store) TTL() time.Duration { return st.ttl }

// New creates an empty session, evicting the least recently used one when
// the store is full.
func (st *Store) New() (*Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	for st.max > 0 && len(st.sessions) >= st.max {
		st.evictLocked(nil)
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	now := st.now()
	s := &Session{ID: hex.EncodeToString(b), Files: ngx.NewFileSet(), Created: now, lastSeen: now}
	st.sessions[s.ID] = s
	return s, nil
}

// Get returns a live session and marks it as used.
func (st *Store) Get(id string) (*Session, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	if !ok {
		return nil, false
	}
	now := st.now()
	if now.Sub(s.lastSeen) > st.ttl {
		st.removeLocked(id)
		return nil, false
	}
	s.lastSeen = now
	return s, true
}

// Delete ends a session.
func (st *Store) Delete(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.removeLocked(id)
}

// Fit charges size config bytes to s, evicting the least recently used
// other sessions until the total fits the byte limit. The caller keeps the
// limit per session below the total one, so s itself always fits.
func (st *Store) Fit(s *Session, size int64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.sessions[s.ID]; !ok {
		s.size = size
		return
	}
	st.bytes += size - s.size
	s.size = size
	for st.maxBytes > 0 && st.bytes > st.maxBytes && len(st.sessions) > 1 {
		st.evictLocked(s)
	}
}

// Stats reports the live sessions, their config bytes and how many
// sessions were evicted to make room since the start.
func (st *Store) Stats() (sessions int, bytes int64, evicted int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions), st.bytes, st.evicted
}

func (st *Store) removeLocked(id string) {
	if s, ok := st.sessions[id]; ok {
		st.bytes -= s.size
		delete(st.sessions, id)
	}
}

// evictLocked drops the least recently used session other than keep.
func (st *Store) evictLocked(keep *Session) {
	var old *Session
	for _, s := range st.sessions {
		if s != keep && (old == nil || s.lastSeen.Before(old.lastSeen)) {
			old = s
		}
	}
	if old != nil {
		st.removeLocked(old.ID)
		st.evicted++
	}
}

// Len is the number of sessions.
func (st *Store) Len() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

// Sweep removes expired sessions and returns how many were removed.
func (st *Store) Sweep() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sweepLocked()
}

func (st *Store) sweepLocked() int {
	now := st.now()
	n := 0
	for id, s := range st.sessions {
		if now.Sub(s.lastSeen) > st.ttl {
			st.removeLocked(id)
			n++
		}
	}
	return n
}
