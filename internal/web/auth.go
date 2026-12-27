package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// PBKDF2-HMAC-SHA256 is used with no external dependencies so the binary
	// stays pure Go and builds with the minimum supported Go version. The
	// iteration count is deliberately below desktop/server guidance because
	// the panel runs on small MIPS/ARM routers; older hashes with fewer
	// iterations are transparently upgraded after the next successful login.
	pbkdf2Iterations = 210000
	pbkdf2KeyLen     = 32
	saltLen          = 16

	sessionTTL    = 12 * time.Hour
	maxSessions   = 64
	loginWindow   = 5 * time.Minute
	maxLoginTries = 12
)

func mustRandom(b []byte) {
	if _, err := rand.Read(b); err != nil {
		// Without a working CSPRNG we cannot mint safe salts or session
		// tokens; fail closed instead of silently using predictable bytes.
		panic("crypto/rand failed: " + err.Error())
	}
}

// HashPassword returns "pbkdf2-sha256$iter$salt$hash" with a random 16-byte
// salt and the current iteration count.
func HashPassword(password string) string {
	salt := make([]byte, saltLen)
	mustRandom(salt)
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, pbkdf2KeyLen)
	return "pbkdf2-sha256$" + strconv.Itoa(pbkdf2Iterations) + "$" +
		hex.EncodeToString(salt) + "$" + hex.EncodeToString(dk)
}

// VerifyPassword reports whether password matches a stored hash.
func VerifyPassword(password, stored string) bool {
	ok, _ := verifyPassword(password, stored)
	return ok
}

// verifyPassword also tells the caller whether the stored hash uses fewer
// iterations than the current policy and should be replaced with a fresh hash
// after a successful login.
func verifyPassword(password, stored string) (ok bool, rehash bool) {
	iter, ok := verifyPBKDF2(password, stored)
	if !ok {
		return false, false
	}
	return true, iter < pbkdf2Iterations
}

func verifyPBKDF2(password, stored string) (iter int, ok bool) {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return 0, false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1000 || iter > 2000000 {
		return 0, false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) == 0 || len(salt) > 64 {
		return 0, false
	}
	expected, err := hex.DecodeString(parts[3])
	if err != nil || len(expected) == 0 || len(expected) > 128 {
		return 0, false
	}
	dk := pbkdf2SHA256([]byte(password), salt, iter, len(expected))
	if subtle.ConstantTimeCompare(dk, expected) != 1 {
		return 0, false
	}
	return iter, true
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	blocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, blocks*hashLen)
	var counter [4]byte
	for block := 1; block <= blocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(counter[:], uint32(block))
		prf.Write(counter[:])
		u := prf.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

// constantTimeEqual compares two secrets without leaking their contents
// through timing. Length differences still return false immediately inside
// crypto/subtle.
func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type session struct {
	User    string
	Expires time.Time
	seq     uint64
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]session
	nextSeq  uint64
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: map[string]session{}}
}

func (s *sessionStore) Create(user string) string {
	buf := make([]byte, 32)
	mustRandom(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for tok, sess := range s.sessions {
		if now.After(sess.Expires) {
			delete(s.sessions, tok)
		}
	}
	if len(s.sessions) >= maxSessions {
		oldestToken := ""
		var oldest session
		for tok, sess := range s.sessions {
			if oldestToken == "" || sess.Expires.Before(oldest.Expires) ||
				(sess.Expires.Equal(oldest.Expires) && sess.seq < oldest.seq) {
				oldestToken, oldest = tok, sess
			}
		}
		if oldestToken != "" {
			delete(s.sessions, oldestToken)
		}
	}
	s.nextSeq++
	s.sessions[token] = session{User: user, Expires: now.Add(sessionTTL), seq: s.nextSeq}
	return token
}

func (s *sessionStore) Get(token string) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return session{}, false
	}
	if time.Now().After(sess.Expires) {
		delete(s.sessions, token)
		return session{}, false
	}
	return sess, true
}

func (s *sessionStore) Delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

// DeleteAll invalidates every active session, e.g. after a password change.
func (s *sessionStore) DeleteAll() {
	s.mu.Lock()
	s.sessions = map[string]session{}
	s.mu.Unlock()
}

type attempt struct {
	Count int
	Since time.Time
}

type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string]*attempt
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{attempts: map[string]*attempt{}}
}

func (l *loginLimiter) Allowed(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.attempts[ip]
	if a == nil {
		return true
	}
	if time.Since(a.Since) > loginWindow {
		delete(l.attempts, ip)
		return true
	}
	return a.Count < maxLoginTries
}

func (l *loginLimiter) Fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	// Drop stale entries so the map stays bounded to active addresses in the
	// current window instead of growing forever.
	if len(l.attempts) >= 256 {
		for k, a := range l.attempts {
			if now.Sub(a.Since) > loginWindow {
				delete(l.attempts, k)
			}
		}
	}
	a := l.attempts[ip]
	if a == nil || now.Sub(a.Since) > loginWindow {
		l.attempts[ip] = &attempt{Count: 1, Since: now}
		return
	}
	a.Count++
}

func (l *loginLimiter) Reset(ip string) {
	l.mu.Lock()
	delete(l.attempts, ip)
	l.mu.Unlock()
}
