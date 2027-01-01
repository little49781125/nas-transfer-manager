package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

var errMutationUnconfirmed = errors.New("file change outcome is unconfirmed")

type fileMutationRequest struct {
	Node    string `json:"node"`
	Share   string `json:"share"`
	Path    string `json:"path"`
	NewName string `json:"new_name,omitempty"`
}

type fileMutationResult struct {
	Path    string `json:"path"`
	TrashID string `json:"trash_id,omitempty"`
}

const trashDir = ".ntm-trash"
const trashRetention = 30 * 24 * time.Hour

type trashRecord struct {
	ObjectID     string    `json:"object_id,omitempty"`
	ID           string    `json:"id"`
	OriginalPath string    `json:"original_path"`
	DeletedAt    time.Time `json:"deleted_at"`
}

type trashView struct {
	ID           string    `json:"id"`
	OriginalPath string    `json:"original_path"`
	DeletedAt    time.Time `json:"deleted_at"`
}

func newTrashID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (e *export) openTrashDirectory() (*os.File, error) {
	if err := e.root.Mkdir(trashDir, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	dir, err := e.open(trashDir, true)
	if err != nil || !e.privateWriterDirectory(dir) {
		if dir != nil {
			dir.Close()
		}
		return nil, errPath
	}
	return dir, nil
}

func (e *export) mutationParent(filePath string) (*os.File, string, error) {
	if !e.cfg.Writable || !validPath(filePath) || filePath == "." {
		return nil, "", errPath
	}
	parentPath := path.Dir(filePath)
	parent, identity, err := e.targetDirectory(parentPath, "")
	if err != nil {
		return nil, "", err
	}
	if !e.privateWriterDirectory(parent) {
		parent.Close()
		return nil, "", errPath
	}
	return parent, identity, nil
}

func validTrashID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (e *export) readTrashRecord(id string) (trashRecord, error) {
	var record trashRecord
	if !validTrashID(id) {
		return record, errPath
	}
	file, err := e.open(trashDir+"/"+id+".json", false)
	if err != nil {
		return record, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil || len(raw) > 8192 || json.Unmarshal(raw, &record) != nil ||
		record.ID != id || !validPath(record.OriginalPath) || record.OriginalPath == "." || record.DeletedAt.IsZero() {
		return trashRecord{}, errPath
	}
	return record, nil
}

func (e *export) removePath(filePath string) (fileMutationResult, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	parent, _, err := e.mutationParent(filePath)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer parent.Close()
	info, err := e.root.Lstat(filePath)
	if err != nil {
		return fileMutationResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
		return fileMutationResult{}, errPath
	}
	// The service's staging and trash areas are implementation state, never
	// user-selected mutation targets.
	if path.Base(filePath) == stageDir || path.Dir(filePath) == stageDir ||
		path.Base(filePath) == trashDir || path.Dir(filePath) == trashDir {
		return fileMutationResult{}, errPath
	}
	source, err := e.open(filePath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, err
	}
	defer source.Close()
	objectID, err := directoryIdentity(source)
	if err != nil {
		return fileMutationResult{}, err
	}
	trash, err := e.openTrashDirectory()
	if err != nil {
		return fileMutationResult{}, err
	}
	defer trash.Close()
	if err := syncDirectory(e.dir); err != nil {
		return fileMutationResult{}, err
	}
	id, err := newTrashID()
	if err != nil {
		return fileMutationResult{}, err
	}
	record, err := json.Marshal(trashRecord{ID: id, OriginalPath: filePath, DeletedAt: time.Now().UTC(), ObjectID: objectID})
	if err != nil {
		return fileMutationResult{}, err
	}
	// Persist the recovery record before moving the source. A failed move may
	// leave an unlisted record, which is preserved for inspection.
	meta, err := e.root.OpenFile(trashDir+"/"+id+".json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fileMutationResult{}, err
	}
	_, writeErr := meta.Write(record)
	syncErr := meta.Sync()
	closeErr := meta.Close()
	if errors.Join(writeErr, syncErr, closeErr, syncDirectory(trash)) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	itemPath := trashDir + "/" + id + ".item"
	if err := e.moveNoReplace(parent, trash, path.Base(filePath), id+".item", filePath, itemPath); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	moved, err := e.open(itemPath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	movedID, idErr := directoryIdentity(moved)
	moved.Close()
	if idErr != nil || movedID != objectID || errors.Join(syncDirectory(trash), syncDirectory(parent)) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: filePath, TrashID: id}, nil
}

func (e *export) restorePath(id string) (fileMutationResult, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	if !e.cfg.Writable || !e.privateWriterDirectory(e.dir) || !validTrashID(id) {
		return fileMutationResult{}, errPath
	}
	trash, err := e.open(trashDir, true)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer trash.Close()
	if !e.privateWriterDirectory(trash) {
		return fileMutationResult{}, errPath
	}
	record, err := e.readTrashRecord(id)
	if err != nil || record.ObjectID == "" {
		return fileMutationResult{}, errPath
	}
	itemPath := trashDir + "/" + id + ".item"
	info, err := e.root.Lstat(itemPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
		return fileMutationResult{}, errPath
	}
	item, err := e.open(itemPath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, errPath
	}
	defer item.Close()
	objectID, err := directoryIdentity(item)
	if err != nil || objectID != record.ObjectID {
		return fileMutationResult{}, errPath
	}
	parent, _, err := e.mutationParent(record.OriginalPath)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer parent.Close()
	if err := e.moveNoReplace(trash, parent, id+".item", path.Base(record.OriginalPath), itemPath, record.OriginalPath); err != nil {
		if os.IsExist(err) {
			return fileMutationResult{}, os.ErrExist
		}
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if errors.Join(syncDirectory(parent), syncDirectory(trash)) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	// Remove only this service's metadata after the restored item is durable.
	if err := e.root.Remove(trashDir + "/" + id + ".json"); err != nil || syncDirectory(trash) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: record.OriginalPath, TrashID: id}, nil
}

// purgeTrash permanently removes one service-owned trash item.  It is kept
// separate from restore and never runs automatically: the caller must make an
// explicit, authenticated request.  Every descendant is checked before it is
// removed so a tampered link or special file cannot turn this into an escape.
func (e *export) purgeTrash(id string) (fileMutationResult, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	return e.purgeTrashLocked(id, time.Time{})
}

// A nonzero cutoff requires the record to remain expired under the same lock
// as removal. Explicit user-requested deletion passes a zero cutoff.
func (e *export) purgeTrashLocked(id string, cutoff time.Time) (fileMutationResult, error) {
	if !e.cfg.Writable || !e.privateWriterDirectory(e.dir) || !validTrashID(id) {
		return fileMutationResult{}, errPath
	}
	trash, err := e.open(trashDir, true)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer trash.Close()
	if !e.privateWriterDirectory(trash) {
		return fileMutationResult{}, errPath
	}
	record, err := e.readTrashRecord(id)
	if err != nil || record.ObjectID == "" || !cutoff.IsZero() && record.DeletedAt.After(cutoff) {
		return fileMutationResult{}, errPath
	}
	itemPath := trashDir + "/" + id + ".item"
	info, err := e.root.Lstat(itemPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
		return fileMutationResult{}, errPath
	}
	item, err := e.open(itemPath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, err
	}
	objectID, idErr := directoryIdentity(item)
	item.Close()
	if idErr != nil || objectID != record.ObjectID {
		return fileMutationResult{}, errPath
	}
	remaining := 100000
	if err := e.removeTrashTree(itemPath, info.IsDir(), &remaining); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if err := e.root.Remove(trashDir + "/" + id + ".json"); err != nil || syncDirectory(trash) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: record.OriginalPath, TrashID: id}, nil
}

func (e *export) removeTrashTree(rel string, directory bool, remaining *int) error {
	if *remaining <= 0 {
		return errors.New("trash item is too large to remove in one request")
	}
	*remaining = *remaining - 1
	info, err := e.root.Lstat(rel)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() != directory || !info.Mode().IsRegular() && !info.IsDir() {
		return errPath
	}
	if directory {
		dir, err := e.open(rel, true)
		if err != nil {
			return err
		}
		rows, readErr := dir.ReadDir(100001)
		dir.Close()
		if readErr != nil && readErr != io.EOF || len(rows) > 100000 {
			return errors.New("trash directory is too large")
		}
		for _, row := range rows {
			name := row.Name()
			if !validName(name) {
				return errPath
			}
			child := rel + "/" + name
			if err := e.removeTrashTree(child, row.IsDir(), remaining); err != nil {
				return err
			}
		}
	}
	return e.root.Remove(rel)
}

func (e *export) listTrash() ([]trashView, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	dir, err := e.open(trashDir, true)
	if os.IsNotExist(err) {
		return []trashView{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if !e.privateWriterDirectory(dir) {
		return nil, errPath
	}
	rows, err := dir.ReadDir(2001)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(rows) > 2000 {
		return nil, errors.New("trash listing exceeds the supported limit")
	}
	result := make([]trashView, 0, len(rows))
	for _, row := range rows {
		if row.IsDir() || !strings.HasSuffix(row.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(row.Name(), ".json")
		record, err := e.readTrashRecord(id)
		if err != nil {
			continue
		}
		itemPath := trashDir + "/" + id + ".item"
		info, err := e.root.Lstat(itemPath)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
			continue
		}
		item, err := e.open(itemPath, info.IsDir())
		if err != nil {
			continue
		}
		objectID, err := directoryIdentity(item)
		item.Close()
		if err != nil || record.ObjectID != "" && record.ObjectID != objectID {
			continue
		}
		// Listing never permanently deletes user data, including expired items.
		result = append(result, trashView{ID: id, OriginalPath: record.OriginalPath, DeletedAt: record.DeletedAt})
	}
	return result, nil
}

// cleanupExpiredTrash removes only service-owned items whose recovery record is
// valid, whose object identity still matches, and whose age is at least the
// configured retention period. Malformed or changed items are deliberately
// left in place for inspection instead of being guessed at or deleted.
func (e *export) cleanupExpiredTrash(now time.Time) error {
	if !e.cfg.Writable || !e.privateWriterDirectory(e.dir) {
		return errPath
	}
	e.mutationMu.Lock()
	dir, err := e.open(trashDir, true)
	if os.IsNotExist(err) {
		e.mutationMu.Unlock()
		return nil
	}
	if err != nil {
		e.mutationMu.Unlock()
		return err
	}
	if !e.privateWriterDirectory(dir) {
		dir.Close()
		e.mutationMu.Unlock()
		return errPath
	}
	rows, readErr := dir.ReadDir(2001)
	dir.Close()
	e.mutationMu.Unlock()
	if readErr != nil && readErr != io.EOF || len(rows) > 2000 {
		return errors.New("trash listing exceeds the supported limit")
	}
	cutoff := now.Add(-trashRetention)
	for _, row := range rows {
		if row.IsDir() || !strings.HasSuffix(row.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(row.Name(), ".json")
		record, err := e.readTrashRecord(id)
		if err != nil || record.DeletedAt.After(cutoff) {
			// Unknown or malformed records are never candidates for automatic
			// deletion. They remain available for manual recovery/inspection.
			continue
		}
		// purgeTrash repeats the identity, type and path checks while holding
		// the mutation lock, so a concurrent restore or tamper cannot turn this
		// maintenance pass into an unsafe recursive delete.
		e.mutationMu.Lock()
		_, err = e.purgeTrashLocked(id, cutoff)
		e.mutationMu.Unlock()
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (e *export) renamePath(filePath, newName string) (fileMutationResult, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	if !validName(newName) || filePath == "." {
		return fileMutationResult{}, errPath
	}
	parent, _, err := e.mutationParent(filePath)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer parent.Close()
	info, err := e.root.Lstat(filePath)
	if err != nil {
		return fileMutationResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() && !info.IsDir() {
		return fileMutationResult{}, errPath
	}
	if path.Base(filePath) == stageDir || path.Dir(filePath) == stageDir ||
		path.Base(filePath) == trashDir || path.Dir(filePath) == trashDir || newName == stageDir || newName == trashDir {
		return fileMutationResult{}, errPath
	}
	source, err := e.open(filePath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, err
	}
	defer source.Close()
	objectID, err := directoryIdentity(source)
	if err != nil {
		return fileMutationResult{}, err
	}
	newPath := path.Join(path.Dir(filePath), newName)
	if !validPath(newPath) || newPath == filePath {
		return fileMutationResult{}, errPath
	}
	if err := e.renameNoReplace(parent, path.Base(filePath), newName, filePath, newPath); err != nil {
		if os.IsExist(err) {
			return fileMutationResult{}, os.ErrExist
		}
		return fileMutationResult{}, errMutationUnconfirmed
	}
	moved, err := e.open(newPath, info.IsDir())
	if err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	movedID, idErr := directoryIdentity(moved)
	moved.Close()
	if idErr != nil || movedID != objectID || syncDirectory(parent) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: newPath}, nil
}
func (n *node) mutateFileHandler(w http.ResponseWriter, r *http.Request, local bool, rename bool) {
	var input fileMutationRequest
	if !readJSON(w, r, &input) {
		return
	}
	if !ident.MatchString(input.Node) || !ident.MatchString(input.Share) || !validPath(input.Path) || input.Path == "." ||
		rename && !validName(input.NewName) {
		fail(w, http.StatusBadRequest, "파일 이름과 경로를 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	pin := ""
	if !local {
		pin = r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
	}
	if !local && input.Node != n.cfg.NodeID {
		endpoint := "/peer/files/remove"
		if rename {
			endpoint = "/peer/files/rename"
		}
		response, err := n.requestPinned(r.Context(), input.Node, http.MethodPost, endpoint, input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 변경 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		var result fileMutationResult
		if response.StatusCode != http.StatusOK || parseJSON(io.LimitReader(response.Body, 2048), &result) != nil {
			if response.StatusCode == http.StatusConflict {
				fail(w, response.StatusCode, "같은 이름의 파일이나 폴더가 있습니다.")
			} else {
				fail(w, http.StatusBadGateway, "원격 변경 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			}
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil || !e.cfg.Writable {
		fail(w, http.StatusForbidden, "쓰기 가능한 공유를 선택하세요.")
		return
	}
	var result fileMutationResult
	var err error
	if rename {
		result, err = e.renamePath(input.Path, input.NewName)
	} else {
		result, err = e.removePath(input.Path)
	}
	switch {
	case err == nil:
		sendJSON(w, http.StatusOK, result)
	case os.IsExist(err):
		fail(w, http.StatusConflict, "같은 이름의 파일이나 폴더가 있습니다.")
	case errors.Is(err, errPath):
		fail(w, http.StatusForbidden, "허용되지 않은 경로입니다.")
	case errors.Is(err, errMutationUnconfirmed):
		fail(w, http.StatusInternalServerError, "변경 결과를 확인할 수 없습니다. 목록을 새로고침하세요.")
	default:
		fail(w, http.StatusInternalServerError, "파일 변경에 실패했습니다. 목록을 새로고침하세요.")
	}
}

func (n *node) restoreFileHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input struct {
		Node  string `json:"node"`
		Share string `json:"share"`
		ID    string `json:"trash_id"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !ident.MatchString(input.Node) || !ident.MatchString(input.Share) || len(input.ID) != 32 {
		fail(w, http.StatusBadRequest, "휴지통 항목을 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	pin := ""
	if !local {
		pin = r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
	}
	if !local && input.Node != n.cfg.NodeID {
		response, err := n.requestPinned(r.Context(), input.Node, http.MethodPost, "/peer/files/restore", input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 복구 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		var result fileMutationResult
		if response.StatusCode != http.StatusOK || parseJSON(io.LimitReader(response.Body, 2048), &result) != nil {
			if response.StatusCode == http.StatusConflict {
				fail(w, response.StatusCode, "원래 위치에 같은 이름의 파일이나 폴더가 있습니다.")
			} else {
				fail(w, http.StatusBadGateway, "원격 복구 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			}
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil || !e.cfg.Writable {
		fail(w, http.StatusForbidden, "쓰기 가능한 공유를 선택하세요.")
		return
	}
	result, err := e.restorePath(input.ID)
	switch {
	case err == nil:
		sendJSON(w, http.StatusOK, result)
	case os.IsExist(err):
		fail(w, http.StatusConflict, "원래 위치에 같은 이름의 파일이나 폴더가 있습니다.")
	case errors.Is(err, errPath):
		fail(w, http.StatusForbidden, "휴지통 항목을 확인할 수 없습니다.")
	case errors.Is(err, errMutationUnconfirmed):
		fail(w, http.StatusInternalServerError, "복구 결과를 확인할 수 없습니다. 목록을 새로고침하세요.")
	default:
		fail(w, http.StatusInternalServerError, "파일 복구에 실패했습니다. 목록을 새로고침하세요.")
	}
}

func (n *node) purgeTrashHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input struct {
		Node  string `json:"node"`
		Share string `json:"share"`
		ID    string `json:"trash_id"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !ident.MatchString(input.Node) || !ident.MatchString(input.Share) || !validTrashID(input.ID) {
		fail(w, http.StatusBadRequest, "휴지통 항목을 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	pin := ""
	if !local {
		pin = r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
	}
	if !local && input.Node != n.cfg.NodeID {
		response, err := n.requestPinned(r.Context(), input.Node, http.MethodPost, "/peer/files/purge", input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 영구 삭제 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		var result fileMutationResult
		if response.StatusCode != http.StatusOK || parseJSON(io.LimitReader(response.Body, 2048), &result) != nil {
			fail(w, http.StatusBadGateway, "원격 영구 삭제 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil || !e.cfg.Writable {
		fail(w, http.StatusForbidden, "쓰기 가능한 공유를 선택하세요.")
		return
	}
	result, err := e.purgeTrash(input.ID)
	switch {
	case err == nil:
		sendJSON(w, http.StatusOK, result)
	case errors.Is(err, errPath):
		fail(w, http.StatusForbidden, "휴지통 항목을 확인할 수 없습니다.")
	case errors.Is(err, errMutationUnconfirmed):
		fail(w, http.StatusInternalServerError, "영구 삭제 결과를 확인할 수 없습니다. 휴지통을 새로고침하세요.")
	default:
		fail(w, http.StatusInternalServerError, "영구 삭제에 실패했습니다. 휴지통을 새로고침하세요.")
	}
}

func (n *node) trashListHandler(w http.ResponseWriter, r *http.Request, local bool) {
	share, id := r.URL.Query().Get("share"), r.URL.Query().Get("node")
	if !ident.MatchString(id) || !ident.MatchString(share) {
		fail(w, http.StatusBadRequest, "휴지통 위치를 확인하세요.")
		return
	}
	if local && id != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	if !local && id != n.cfg.NodeID {
		pin := r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(id, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
		var result []trashView
		if err := n.peerJSONPinned(r.Context(), id, http.MethodGet, "/peer/trash?node="+url.QueryEscape(id)+"&share="+url.QueryEscape(share), nil, &result, pin); err != nil {
			fail(w, http.StatusBadGateway, "원격 휴지통을 열 수 없습니다.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(share)
	if e == nil || !e.cfg.Writable {
		fail(w, http.StatusForbidden, "쓰기 가능한 공유를 선택하세요.")
		return
	}
	result, err := e.listTrash()
	if err != nil {
		fail(w, http.StatusInternalServerError, "휴지통을 열 수 없습니다.")
		return
	}
	sendJSON(w, http.StatusOK, result)
}
