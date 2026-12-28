package panel

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

type flash struct{ Kind, Text string } // Kind: "ok" | "err"

// Session is held in process memory; restarting the panel signs out all users.
type Session struct {
	User, Role, CSRF  string
	created, lastSeen time.Time

	mu    sync.Mutex
	flash *flash
}

func (s *Session) setFlash(kind, text string) {
	s.mu.Lock()
	s.flash = &flash{Kind: kind, Text: text}
	s.mu.Unlock()
}

func (s *Session) takeFlash() *flash {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.flash
	s.flash = nil
	return f
}

type sessions struct {
	mu        sync.Mutex
	m         map[string]*Session
	idle, max time.Duration
	now       func() time.Time
}

func newSessions(idle, max time.Duration) *sessions {
	return &sessions{m: map[string]*Session{}, idle: idle, max: max, now: time.Now}
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // Without system entropy, secure operation is impossible.
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *sessions) create(user, role string) (string, *Session) {
	now := s.now()
	sess := &Session{User: user, Role: role, CSRF: randomToken(24), created: now, lastSeen: now}
	token := randomToken(32)
	s.mu.Lock()
	s.m[token] = sess
	s.mu.Unlock()
	return token, sess
}

// get returns a valid session and updates its last-active time, or returns nil.
func (s *sessions) get(token string) *Session {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.m[token]
	if sess == nil {
		return nil
	}
	now := s.now()
	if now.Sub(sess.lastSeen) > s.idle || now.Sub(sess.created) > s.max {
		delete(s.m, token)
		return nil
	}
	sess.lastSeen = now
	return sess
}

// valid checks whether a session is valid without updating activity (for open terminal checks).
func (s *sessions) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.m[token]
	if sess == nil {
		return false
	}
	now := s.now()
	return now.Sub(sess.lastSeen) <= s.idle && now.Sub(sess.created) <= s.max
}

// touch updates the last-active time (typing in a terminal counts as activity).
func (s *sessions) touch(token string) {
	s.mu.Lock()
	if sess := s.m[token]; sess != nil {
		sess.lastSeen = s.now()
	}
	s.mu.Unlock()
}

func (s *sessions) delete(token string) {
	s.mu.Lock()
	delete(s.m, token)
	s.mu.Unlock()
}

func (s *sessions) gc() {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, sess := range s.m {
		if now.Sub(sess.lastSeen) > s.idle || now.Sub(sess.created) > s.max {
			delete(s.m, t)
		}
	}
}
