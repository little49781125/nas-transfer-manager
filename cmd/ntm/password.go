package main

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

// Called before the listener and recovery workers start. The original hash
// file is bootstrap material only; version 2 never falls back to it.
func (a *adminAuth) loadCredentials(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 1 {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec("CREATE TABLE administrator(id INTEGER PRIMARY KEY CHECK(id=1), hash TEXT NOT NULL) STRICT"); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO administrator(id,hash) VALUES(1,?)", a.encoded); err != nil {
			return err
		}
		if _, err := tx.Exec("PRAGMA user_version=2"); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	} else if version != databaseVersion {
		return errors.New("unsupported administrator credential database")
	}
	var encoded string
	var count int
	if err := db.QueryRow("SELECT count(*) FROM administrator").Scan(&count); err != nil || count != 1 {
		return errors.New("administrator credential is missing; restore verified state without resetting credentials")
	}
	if err := db.QueryRow("SELECT hash FROM administrator WHERE id=1").Scan(&encoded); err != nil {
		return err
	}
	next, err := newAuth(encoded, "bootstrap")
	if err != nil {
		return errors.New("invalid stored administrator credential; preserve state for recovery")
	}
	a.encoded, a.salt, a.key = next.encoded, next.salt, next.key
	return nil
}

// login's busy flag excludes concurrent KDFs. Holding mu here also serializes
// logout/session checks and publication of the new credential with revocation.
func (a *adminAuth) changePassword(r *http.Request, current, replacement string, persist func(string, string) error) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disabled {
		return http.StatusServiceUnavailable
	}
	cookie, err := r.Cookie(a.cookieName)
	if err != nil || !a.sessions[cookie.Value].After(time.Now()) {
		return http.StatusUnauthorized
	}
	if len(current) < 12 || len(current) > 1024 || len(replacement) < 12 || len(replacement) > 1024 {
		return http.StatusBadRequest
	}
	if a.busy || time.Since(a.last) < time.Second {
		return http.StatusTooManyRequests
	}
	a.last = time.Now()
	if subtle.ConstantTimeCompare(passwordKey([]byte(current), a.salt), a.key) != 1 {
		return http.StatusForbidden
	}
	if current == replacement {
		return http.StatusBadRequest
	}
	encoded, err := passwordHash([]byte(replacement))
	if err != nil {
		return http.StatusInternalServerError
	}
	next, err := newAuth(encoded, "replacement")
	if err != nil {
		return http.StatusInternalServerError
	}
	if err := persist(a.encoded, encoded); err != nil {
		// A failed commit can have an uncertain result. No old or new login is
		// accepted until restart loads the authoritative durable credential.
		a.disabled = true
		clear(a.sessions)
		return http.StatusServiceUnavailable
	}
	a.encoded, a.salt, a.key = next.encoded, next.salt, next.key
	clear(a.sessions)
	return http.StatusOK
}

func (n *node) passwordChange(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Current     string `json:"current_password"`
		Replacement string `json:"new_password"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	status := n.auth.changePassword(r, input.Current, input.Replacement, func(old, next string) error {
		result, err := n.jobs.db.Exec("UPDATE administrator SET hash=? WHERE id=1 AND hash=?", next, old)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return errors.New("administrator credential changed unexpectedly")
		}
		return nil
	})
	input.Current, input.Replacement = "", ""
	if status != http.StatusOK {
		message := "비밀번호를 변경하지 못했습니다. 현재 비밀번호와 입력 조건을 확인하세요."
		if status == http.StatusTooManyRequests {
			message = "인증 요청 처리 중입니다. 잠시 후 다시 시도하세요."
		}
		if status == http.StatusServiceUnavailable {
			message = "인증 저장 상태를 확인할 때까지 로그인이 중지됐습니다. 상태를 보존하고 서비스를 재시작해 확인하세요."
		}
		fail(w, status, message)
		return
	}
	http.SetCookie(w, n.auth.sessionCookie("", -1))
	sendJSON(w, http.StatusOK, map[string]bool{"changed": true, "sessions_revoked": true})
}
