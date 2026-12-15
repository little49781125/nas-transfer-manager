package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	sessionTTL = 8 * time.Hour
	hashPrefix = "$argon2id$v=19$m=32768,t=3,p=1$"
)

var b64 = base64.RawStdEncoding

func passwordHash(password []byte) (string, error) {
	if len(password) < 12 || len(password) > 1024 {
		return "", errors.New("password must be 12–1024 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return hashPrefix + b64.EncodeToString(salt) + "$" + b64.EncodeToString(passwordKey(password, salt)), nil
}

func passwordKey(password, salt []byte) []byte { return argon2.IDKey(password, salt, 3, 32768, 1, 32) }

type adminAuth struct {
	cookieName string
	encoded    string
	salt, key  []byte
	mu         sync.Mutex
	sessions   map[string]time.Time
	last       time.Time
	busy       bool
	disabled   bool
}

func newAuth(encoded, nodeID string) (*adminAuth, error) {
	raw, ok := strings.CutPrefix(encoded, hashPrefix)
	a, b, parts := strings.Cut(raw, "$")
	salt, err1 := b64.DecodeString(a)
	key, err2 := b64.DecodeString(b)
	if !ok || !parts || err1 != nil || err2 != nil || len(salt) != 16 || len(key) != 32 {
		return nil, errors.New("invalid Argon2id administrator hash")
	}
	return &adminAuth{cookieName: "__Host-ntm_" + nodeID, encoded: encoded, salt: salt, key: key, sessions: make(map[string]time.Time)}, nil
}

func newID() (string, error) {
	buffer := make([]byte, 32)
	_, err := rand.Read(buffer)
	return hex.EncodeToString(buffer), err
}

func (a *adminAuth) login(password string) (string, int) {
	if len(password) < 12 || len(password) > 1024 {
		return "", http.StatusUnauthorized
	}
	now := time.Now()
	a.mu.Lock()
	if a.disabled {
		a.mu.Unlock()
		return "", http.StatusServiceUnavailable
	}
	if a.busy || now.Sub(a.last) < time.Second {
		a.mu.Unlock()
		return "", http.StatusTooManyRequests
	}
	a.busy, a.last = true, now
	a.mu.Unlock()
	ok := subtle.ConstantTimeCompare(passwordKey([]byte(password), a.salt), a.key) == 1
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy = false
	if !ok {
		return "", http.StatusUnauthorized
	}
	for id, expires := range a.sessions {
		if !expires.After(now) {
			delete(a.sessions, id)
		}
	}
	if len(a.sessions) >= 32 {
		return "", http.StatusTooManyRequests
	}
	id, err := newID()
	if err != nil {
		return "", http.StatusInternalServerError
	}
	a.sessions[id] = now.Add(sessionTTL)
	return id, http.StatusOK
}

func (a *adminAuth) valid(r *http.Request) bool {
	cookie, err := r.Cookie(a.cookieName)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.disabled && a.sessions[cookie.Value].After(time.Now())
}

func (a *adminAuth) logout(r *http.Request) {
	if cookie, err := r.Cookie(a.cookieName); err == nil {
		a.mu.Lock()
		delete(a.sessions, cookie.Value)
		a.mu.Unlock()
	}
}

func (a *adminAuth) sessionCookie(id string, age int) *http.Cookie {
	return &http.Cookie{Name: a.cookieName, Value: id, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode, MaxAge: age}
}
