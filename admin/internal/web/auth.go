package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// HashPassword returns a bcrypt hash.
func HashPassword(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(h), err
}

// dummyHash keeps the time of a login with a wrong user name close to one
// with a wrong password.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("mqvpn-admin-dummy"), bcrypt.DefaultCost)

func checkLogin(wantUser, hash, user, pw string) bool {
	userOK := subtle.ConstantTimeCompare([]byte(wantUser), []byte(user)) == 1
	h := []byte(hash)
	if hash == "" {
		h = dummyHash
	}
	pwOK := bcrypt.CompareHashAndPassword(h, []byte(pw)) == nil
	return userOK && pwOK && hash != ""
}

type session struct {
	user    string
	csrf    string
	expires time.Time
}

type sessions struct {
	mu   sync.Mutex
	m    map[string]*session
	idle time.Duration
}

func newSessions(idle time.Duration) *sessions {
	return &sessions{m: map[string]*session{}, idle: idle}
}

func (s *sessions) create(user string) (string, *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.m {
		if now.After(v.expires) {
			delete(s.m, k)
		}
	}
	id := randHex(32)
	ss := &session{user: user, csrf: randHex(16), expires: now.Add(s.idle)}
	s.m[id] = ss
	return id, ss
}

func (s *sessions) get(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.m[id]
	if !ok {
		return nil
	}
	if time.Now().After(ss.expires) {
		delete(s.m, id)
		return nil
	}
	ss.expires = time.Now().Add(s.idle)
	return ss
}

func (s *sessions) drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

func (s *sessions) dropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = map[string]*session{}
}

// limiter locks an IP out for lock after max failures within lock.
type limiter struct {
	mu   sync.Mutex
	max  int
	lock time.Duration
	m    map[string]*failures
}

type failures struct {
	n     int
	first time.Time
	until time.Time
}

func newLimiter(max int, lock time.Duration) *limiter {
	return &limiter{max: max, lock: lock, m: map[string]*failures{}}
}

// blocked reports whether ip is locked out and for how long.
func (l *limiter) blocked(ip string) (bool, time.Duration) {
	ip = limKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.m[ip]
	if !ok {
		return false, 0
	}
	if now := time.Now(); now.Before(f.until) {
		return true, f.until.Sub(now)
	}
	return false, 0
}

// fail records a failure; it returns true when the IP just got locked.
func (l *limiter) fail(ip string) bool {
	ip = limKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for k, v := range l.m {
		if now.Sub(v.first) > l.lock && now.After(v.until) {
			delete(l.m, k)
		}
	}
	f, ok := l.m[ip]
	if !ok || now.Sub(f.first) > l.lock {
		f = &failures{first: now}
		l.m[ip] = f
	}
	f.n++
	if f.n >= l.max {
		f.until = now.Add(l.lock)
		f.n = 0
		f.first = now
		return true
	}
	return false
}

func (l *limiter) ok(ip string) {
	ip = limKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, ip)
}

// limKey groups IPv6 addresses by /64: one machine usually has a whole /64
// and could otherwise try again from a new address after every lockout.
func limKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// clientIP returns the address of the browser or app. Behind a trusted proxy
// it takes the last address of X-Forwarded-For (the one the proxy added).
func clientIP(r *http.Request, trustProxy bool) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(ip) != nil {
				return ip
			}
		}
		if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(xr) != nil {
			return xr
		}
	}
	return host
}
