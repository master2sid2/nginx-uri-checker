// Package session keeps the per-visitor workspaces in memory: the uploaded
// configuration, the emulated file system and the trace history. Nothing is
// written to disk; a session ends when it is reset, when it stays idle for
// the TTL, or when the process stops.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/master2sid2/nginx-uri-checker/internal/ngx"
)

// ErrTooMany is returned when the session limit is reached.
var ErrTooMany = errors.New("too many sessions")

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
	lastSeen time.Time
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

// Reload parses the files again.
func (s *Session) Reload() {
	if s.Files.Len() == 0 {
		s.Config, s.LoadErr = nil, nil
		return
	}
	s.Config, s.LoadErr = ngx.Load(s.Files, s.Entry)
}

// Store holds the sessions.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*Session
	ttl      time.Duration
	max      int
	now      func() time.Time
}

// NewStore creates a store; idle sessions expire after ttl.
func NewStore(ttl time.Duration, max int) *Store {
	return &Store{sessions: map[string]*Session{}, ttl: ttl, max: max, now: time.Now}
}

// TTL is the idle lifetime.
func (st *Store) TTL() time.Duration { return st.ttl }

// New creates an empty session.
func (st *Store) New() (*Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.sweepLocked()
	if st.max > 0 && len(st.sessions) >= st.max {
		return nil, ErrTooMany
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
		delete(st.sessions, id)
		return nil, false
	}
	s.lastSeen = now
	return s, true
}

// Delete ends a session.
func (st *Store) Delete(id string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.sessions, id)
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
			delete(st.sessions, id)
			n++
		}
	}
	return n
}
