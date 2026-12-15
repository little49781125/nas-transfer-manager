package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const approvedSharePrefix = "approved-readonly-share/"
const maxApprovedShares = 64

type shareCandidate struct {
	Record  approvedShare
	Expires time.Time
}

type approvedShare struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Volume   string `json:"volume"`
	DSMPath  string `json:"dsm_path"`
	Path     string `json:"path"`
	Origin   string `json:"origin"`
	Identity string `json:"identity"`
	State    string `json:"state,omitempty"`
}

func (n *node) getExport(id string) *export {
	n.exportMu.RLock()
	defer n.exportMu.RUnlock()
	return n.exports[id]
}

// Physical object IDs block bind aliases of private directories/files too.
// The service's private paths must not be replaced by an external writer.
func (n *node) privateObjects() (map[string]bool, error) {
	result := make(map[string]bool)
	paths := []string{n.cfg.StateDir, n.cfg.AdminHashFile, n.cfg.TLSKey, n.cfg.TLSCert, n.cfg.PeerCA}
	if n.cfg.configFile != "" {
		paths = append(paths, n.cfg.configFile)
	}
	if n.discovery != nil && n.discovery.cfg.CAFile != "" {
		paths = append(paths, n.discovery.cfg.CAFile)
	}
	for _, name := range paths {
		file, err := os.Open(name)
		if err != nil {
			return nil, errors.New("cannot identify private application objects")
		}
		id, err := directoryIdentity(file)
		file.Close()
		if err != nil {
			return nil, err
		}
		result[id] = true
	}
	return result, nil
}

func (n *node) validateApprovedRecord(record approvedShare) error {
	if n.discovery == nil || record.Origin != n.discovery.cfg.Origin || !ident.MatchString(record.ID) || !validName(record.Name) || record.Identity == "" || record.State != "" || len(record.Identity) > 256 ||
		strings.HasPrefix(record.Name, "@") || strings.HasPrefix(record.Name, "#") || record.Name == "home" || record.Name == "homes" {
		return errors.New("invalid or changed share approval")
	}
	id, mappedPath, matched := n.discovery.cfg.mappedShare(record.DSMPath)
	matched = matched && id == record.Volume && mappedPath == record.Path && validDSMSharePath(record.DSMPath) && filepath.Base(record.DSMPath) == record.Name
	expected := "dsm-" + shaHex([]byte(record.Volume + "\n" + record.DSMPath))[:24]
	if !matched || record.ID != expected {
		return errors.New("share mapping changed; remove and approve again")
	}
	for _, private := range []string{n.cfg.StateDir, n.cfg.AdminHashFile, n.cfg.TLSKey, n.cfg.TLSCert, n.cfg.PeerCA, n.cfg.configFile, n.discovery.cfg.CAFile} {
		if private != "" && (contains(record.Path, private) || contains(n.cfg.StateDir, record.Path)) {
			return errPath
		}
	}
	for _, configured := range n.cfg.Exports {
		if contains(record.Path, configured.Path) || contains(configured.Path, record.Path) {
			return errConflict
		}
	}
	return nil
}

// Caller holds exportMu. No writes or directory enumeration in the candidate.
func (n *node) openApprovedLocked(record approvedShare) (*export, error) {
	if err := n.validateApprovedRecord(record); err != nil {
		return nil, err
	}
	if _, err := realDirectory(record.Path); err != nil {
		return nil, errPath
	}
	e, err := newExport(exportConfig{ID: record.ID, Path: record.Path})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*export, error) { e.close(); return nil, err }
	id, err := directoryIdentity(e.dir)
	if err != nil || id != record.Identity {
		return fail(errors.New("share directory identity changed"))
	}
	e.blocked, err = n.privateObjects()
	if err != nil {
		return fail(err)
	}
	if !e.allowedFile(e.dir) {
		return fail(errPath)
	}
	for _, existing := range n.exports {
		existingID, err := directoryIdentity(existing.dir)
		if err != nil || existingID == id || contains(existing.cfg.Path, record.Path) || contains(record.Path, existing.cfg.Path) {
			return fail(errConflict)
		}
	}
	return e, nil
}

func (n *node) issueShareCandidates(result *discoveryResult) error {
	n.exportMu.Lock()
	defer n.exportMu.Unlock()
	n.shareCandidates = make(map[string]shareCandidate) // One bounded, latest scan.
	for i := range result.Shares {
		row := &result.Shares[i]
		for id, record := range n.approvedShares {
			if record.Path == row.ContainerPath && n.exports[id] != nil && (row.State == "candidate" || row.State == "configured") {
				row.State, row.ExportID = "configured", id
			}
		}
		if row.State != "candidate" {
			continue
		}
		e, err := newExport(exportConfig{ID: "candidate", Path: row.ContainerPath})
		if err != nil {
			row.State = "unavailable"
			continue
		}
		identity, err := directoryIdentity(e.dir)
		e.close()
		if err != nil {
			row.State = "unavailable"
			continue
		}
		record := approvedShare{ID: "dsm-" + shaHex([]byte(row.Volume + "\n" + row.DSMPath))[:24], Name: row.Name,
			Volume: row.Volume, DSMPath: row.DSMPath, Path: row.ContainerPath, Origin: n.discovery.cfg.Origin, Identity: identity}
		e, err = n.openApprovedLocked(record)
		if err != nil {
			row.State = "excluded"
			continue
		}
		e.close()
		var nonce [24]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		row.ApprovalToken = hex.EncodeToString(nonce[:])
		n.shareCandidates[row.ApprovalToken] = shareCandidate{Record: record, Expires: time.Now().Add(10 * time.Minute)}
	}
	return nil
}

func (n *node) approveShare(token, dsmPath string, confirmed bool) (approvedShare, int, error) {
	n.exportMu.Lock()
	defer n.exportMu.Unlock()
	candidate, exists := n.shareCandidates[token]
	if !confirmed || !exists || time.Now().After(candidate.Expires) || candidate.Record.DSMPath != dsmPath {
		return approvedShare{}, 409, errors.New("공유를 다시 검색하고 읽기 전용 접근 승인을 확인하세요.")
	}
	record := candidate.Record
	if n.exports[record.ID] != nil || n.approvedShares[record.ID].ID != "" || len(n.approvedShares) >= maxApprovedShares || len(n.retiredExports) >= 128 {
		return approvedShare{}, 409, errors.New("이미 승인된 공유이거나 승인 한도입니다. 현재 목록을 확인하세요.")
	}
	e, err := n.openApprovedLocked(record)
	if err != nil {
		return approvedShare{}, 409, errors.New("공유의 경로·객체·보호 조건이 변경되었습니다. 다시 검색하세요.")
	}
	raw, err := json.Marshal(record)
	if err == nil {
		_, err = n.jobs.db.Exec("INSERT INTO settings(key,value) VALUES(?,?)", approvedSharePrefix+record.ID, string(raw))
	}
	if err != nil {
		e.close()
		return approvedShare{}, 500, errors.New("승인 저장 결과가 불확실합니다. 서버를 다시 시작해 목록을 확인하세요.")
	}
	if n.approvedShares == nil {
		n.approvedShares = make(map[string]approvedShare)
	}
	n.exports[record.ID], n.approvedShares[record.ID] = e, record
	delete(n.shareCandidates, token)
	record.State = "active"
	return record, 200, nil
}

func (n *node) removeApprovedShare(id, identity string) (int, error) {
	n.exportMu.Lock()
	defer n.exportMu.Unlock()
	record, exists := n.approvedShares[id]
	if !exists || record.Identity != identity {
		return 409, errors.New("현재 승인 목록을 다시 확인하세요.")
	}
	// Stop new opens first. Already opened reads can finish; held roots close at shutdown.
	if e := n.exports[id]; e != nil {
		e.revoked.Store(true)
		delete(n.exports, id)
		n.retiredExports = append(n.retiredExports, e)
	}
	result, err := n.jobs.db.Exec("DELETE FROM settings WHERE key=?", approvedSharePrefix+id)
	if err != nil {
		return 500, errors.New("새 접근은 차단했지만 해제 저장 결과가 불확실합니다. 재시작 전 확인하세요.")
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return 500, errors.New("해제 저장 결과가 불확실합니다. 재시작 전 확인하세요.")
	}
	delete(n.approvedShares, id)
	return 200, nil
}

func (n *node) loadApprovedShares(db *sql.DB) error {
	n.approvedShares = make(map[string]approvedShare)
	rows, err := db.Query("SELECT key,value FROM settings WHERE key LIKE ? ORDER BY key", approvedSharePrefix+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		var record approvedShare
		if len(raw) > 16<<10 || parseJSON(bytes.NewBufferString(raw), &record) != nil || key != approvedSharePrefix+record.ID || !ident.MatchString(record.ID) || record.State != "" || len(n.approvedShares) >= maxApprovedShares {
			return errors.New("invalid stored share approval; preserve the database")
		}
		if n.exports[record.ID] != nil {
			return errors.New("configured export conflicts with a stored approval")
		}
		e, err := n.openApprovedLocked(record)
		if err == nil {
			n.exports[record.ID] = e
		}
		// Unavailable/changed shares stay disabled and removable, never silently rebound.
		n.approvedShares[record.ID] = record
	}
	return rows.Err()
}

func (n *node) approvedShareList() []approvedShare {
	n.exportMu.RLock()
	defer n.exportMu.RUnlock()
	rows := make([]approvedShare, 0, len(n.approvedShares))
	for id, record := range n.approvedShares {
		record.State = "unavailable"
		if n.exports[id] != nil {
			record.State = "active"
		}
		rows = append(rows, record)
	}
	slices.SortFunc(rows, func(a, b approvedShare) int { return strings.Compare(a.ID, b.ID) })
	return rows
}

func (n *node) shareApprovalRoutes(admin func(string, http.HandlerFunc)) {
	admin("GET /api/discovery/approved", func(w http.ResponseWriter, r *http.Request) { sendJSON(w, 200, n.approvedShareList()) })
	admin("POST /api/discovery/approve", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Token     string `json:"token"`
			DSMPath   string `json:"dsm_path"`
			Confirmed bool   `json:"confirmed"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		result, status, err := n.approveShare(input.Token, input.DSMPath, input.Confirmed)
		if err != nil {
			fail(w, status, err.Error())
			return
		}
		sendJSON(w, status, result)
	})
	admin("POST /api/discovery/remove", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID       string `json:"id"`
			Identity string `json:"identity"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		status, err := n.removeApprovedShare(input.ID, input.Identity)
		if err != nil {
			fail(w, status, err.Error())
			return
		}
		sendJSON(w, status, true)
	})
}
