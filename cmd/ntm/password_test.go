package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const oldTestPassword = "synthetic original administrator"
const newTestPassword = "synthetic replacement 관리자 password"

func passwordSession(a *adminAuth, id string) *http.Request {
	a.mu.Lock()
	a.sessions[id] = time.Now().Add(time.Hour)
	a.last = time.Time{}
	a.mu.Unlock()
	r := httptest.NewRequest("POST", "/api/password", nil)
	r.AddCookie(a.sessionCookie(id, 0))
	return r
}

func passwordPost(n *node, session, body, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/password", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	if session != "" {
		r.AddCookie(n.auth.sessionCookie(session, 0))
	}
	w := httptest.NewRecorder()
	n.handler().ServeHTTP(w, r)
	return w
}

func TestPasswordChangePersistsRevokesAllSessionsAndRejectsCredentialLoss(t *testing.T) {
	input := initializationFixture(t)
	result, err := initializeNode(input, []byte(oldTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	initialHash, err := os.ReadFile(cfg.AdminHashFile)
	if err != nil {
		t.Fatal(err)
	}
	n, err := openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if n != nil {
			n.close()
		}
	}()
	first, second := passwordSession(n.auth, "first"), passwordSession(n.auth, "second")
	w := passwordPost(n, "first", `{"current_password":"`+oldTestPassword+`","new_password":"`+newTestPassword+`"}`, cfg.Origin)
	if w.Code != 200 || n.auth.valid(first) || n.auth.valid(second) {
		t.Fatal("password change or all-session revocation failed", w.Code)
	}
	if cookies := w.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge != -1 {
		t.Fatal("browser cookie was not expired")
	}
	var stored string
	if err := n.jobs.db.QueryRow("SELECT hash FROM administrator WHERE id=1").Scan(&stored); err != nil || stored == string(initialHash) || strings.Contains(stored, newTestPassword) {
		t.Fatal("credential was not independently hashed", err)
	}
	if current, err := os.ReadFile(cfg.AdminHashFile); err != nil || !bytes.Equal(current, initialHash) {
		t.Fatal("bootstrap file was changed")
	}
	n.close()
	n = nil
	n, err = openNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, status := n.auth.login(oldTestPassword); status != 401 {
		t.Fatal("old password accepted after restart", status)
	}
	n.auth.mu.Lock()
	n.auth.last = time.Time{}
	n.auth.mu.Unlock()
	if _, status := n.auth.login(newTestPassword); status != 200 {
		t.Fatal("new password lost after restart", status)
	}
	if _, err := n.jobs.db.Exec("DELETE FROM administrator"); err != nil {
		t.Fatal(err)
	}
	n.close()
	n = nil
	if reopened, err := openNode(cfg); err == nil {
		reopened.close()
		t.Fatal("missing credential fell back to old bootstrap password")
	}
}

func TestPasswordChangeRequiresSessionOriginCurrentPasswordAndStrictJSON(t *testing.T) {
	n, _ := connectionNode(t, "password-gates")
	passwordSession(n.auth, "fixture")
	body := `{"current_password":"disposable test administrator","new_password":"` + newTestPassword + `"}`
	for _, tc := range []struct {
		session, origin, body string
		status                int
	}{
		{"", n.cfg.Origin, body, 401},
		{"fixture", "https://other.invalid", body, 403},
		{"fixture", n.cfg.Origin, `{"current_password":"wrong synthetic password","new_password":"` + newTestPassword + `"}`, 403},
		{"fixture", n.cfg.Origin, `{"current_password":"disposable test administrator","new_password":"short"}`, 400},
		{"fixture", n.cfg.Origin, strings.TrimSuffix(body, "}") + `,"unknown":true}`, 400},
	} {
		n.auth.mu.Lock()
		n.auth.last = time.Time{}
		n.auth.mu.Unlock()
		w := passwordPost(n, tc.session, tc.body, tc.origin)
		if w.Code != tc.status || strings.Contains(w.Body.String(), newTestPassword) {
			t.Fatal("password API gate failed", w.Code, tc.status)
		}
	}
	if !n.auth.valid(passwordSession(n.auth, "fixture")) {
		t.Fatal("ordinary input failures invalidated sessions")
	}
}

func TestPasswordChangeThrottlesAndFailsClosedOnUncertainPersistence(t *testing.T) {
	hash, err := passwordHash([]byte(oldTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	a, err := newAuth(hash, "password-throttle")
	if err != nil {
		t.Fatal(err)
	}
	r := passwordSession(a, "fixture")
	calls := 0
	persist := func(string, string) error { calls++; return errors.New("synthetic uncertain commit") }
	if status := a.changePassword(r, "wrong synthetic password", newTestPassword, persist); status != 403 {
		t.Fatal(status)
	}
	if status := a.changePassword(r, oldTestPassword, newTestPassword, persist); status != 429 || calls != 0 {
		t.Fatal("KDF attempts were not throttled", status)
	}
	a.mu.Lock()
	a.last = time.Time{}
	a.busy = true
	a.mu.Unlock()
	if status := a.changePassword(r, oldTestPassword, newTestPassword, persist); status != 429 {
		t.Fatal("concurrent login KDF allowed password change", status)
	}
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
	if status := a.changePassword(r, oldTestPassword, newTestPassword, persist); status != 503 || calls != 1 {
		t.Fatal(status, calls)
	}
	if a.valid(r) {
		t.Fatal("uncertain persistence retained session")
	}
	if _, status := a.login(oldTestPassword); status != 503 {
		t.Fatal("old login accepted after uncertain commit", status)
	}
	if _, status := a.login(newTestPassword); status != 503 {
		t.Fatal("new login accepted after uncertain commit", status)
	}
}

func TestAdministratorCredentialMigrationIsAtomicAndVersioned(t *testing.T) {
	n := databaseNode(t)
	db, err := openJobDatabase(n.cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := passwordHash([]byte(oldTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	a, err := newAuth(hash, "migration")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.loadCredentials(db); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatal("old binaries could reopen credential database", version, err)
	}
	if _, err := db.Exec("UPDATE administrator SET hash='invalid'"); err != nil {
		t.Fatal(err)
	}
	if err := a.loadCredentials(db); err == nil {
		t.Fatal("invalid credential fell back to bootstrap")
	}
}
