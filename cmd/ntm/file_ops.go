package main

// Safe file-management actions for a writable export.  Delete is a move into
// a private application trash directory; it is deliberately not a permanent
// removal.  Every action re-opens the object through the export's path and
// identity checks, and an uncertain result is reported instead of retried.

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
	"sort"
	"time"
)

const trashDir = ".ntm-trash"

var errMutationUnconfirmed = errors.New("file action result is unconfirmed; inspect the folder before trying again")

type renameRequest struct {
	Node  string `json:"node"`
	Share string `json:"share"`
	Path  string `json:"path"`
	Name  string `json:"name"`
}

type deleteRequest struct {
	Node  string `json:"node"`
	Share string `json:"share"`
	Path  string `json:"path"`
}

type trashRequest struct {
	Node  string `json:"node"`
	Share string `json:"share"`
	ID    string `json:"id"`
}

type fileActionResult struct {
	Path string `json:"path"`
}

type trashRecord struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	Identity  string    `json:"identity"`
	DeletedAt time.Time `json:"deleted_at"`
}

type trashItem struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	Directory bool      `json:"directory"`
	DeletedAt time.Time `json:"deleted_at"`
}

func validTrashID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func newTrashID() (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (e *export) openTrash(create bool) (*os.File, error) {
	if !e.cfg.Writable || !e.privateWriterDirectory(e.dir) {
		return nil, errPath
	}
	if create {
		if err := e.root.Mkdir(trashDir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	dir, err := e.root.Open(trashDir)
	if err != nil {
		if os.IsNotExist(err) && !create {
			return nil, nil
		}
		return nil, err
	}
	if !e.privateWriterDirectory(dir) {
		dir.Close()
		return nil, errPath
	}
	return dir, nil
}

func (e *export) renameItem(oldPath, newName string) (fileActionResult, error) {
	if !e.cfg.Writable || oldPath == "." || !validPath(oldPath) || !validName(newName) {
		return fileActionResult{}, errPath
	}
	parentPath := path.Dir(oldPath)
	parent, parentID, err := e.targetDirectory(parentPath, "")
	if err != nil {
		return fileActionResult{}, err
	}
	defer parent.Close()
	old, err := e.open(oldPath, false)
	directory := false
	if err != nil {
		old, err = e.open(oldPath, true)
		directory = err == nil
	}
	if err != nil {
		return fileActionResult{}, err
	}
	defer old.Close()
	identity, err := directoryIdentity(old)
	if err != nil {
		return fileActionResult{}, err
	}
	newPath := path.Join(parentPath, newName)
	if !validPath(newPath) || newPath == oldPath {
		return fileActionResult{}, errPath
	}
	if _, err := e.root.Lstat(newPath); err == nil {
		return fileActionResult{}, os.ErrExist
	} else if !os.IsNotExist(err) {
		return fileActionResult{}, err
	}
	if err := renameNoReplace(e.root, oldPath, newPath); err != nil {
		return fileActionResult{}, err
	}
	check, err := e.open(newPath, directory)
	if err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	checkID, idErr := directoryIdentity(check)
	check.Close()
	if idErr != nil || checkID != identity {
		return fileActionResult{}, errMutationUnconfirmed
	}
	if err := syncDirectory(parent); err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	current, _, err := e.targetDirectory(parentPath, parentID)
	if err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	current.Close()
	return fileActionResult{Path: newPath}, nil
}

func (e *export) deleteItem(oldPath string) (trashItem, error) {
	if !e.cfg.Writable || oldPath == "." || !validPath(oldPath) {
		return trashItem{}, errPath
	}
	parentPath := path.Dir(oldPath)
	parent, parentID, err := e.targetDirectory(parentPath, "")
	if err != nil {
		return trashItem{}, err
	}
	defer parent.Close()
	old, err := e.open(oldPath, false)
	directory := false
	if err != nil {
		old, err = e.open(oldPath, true)
		directory = err == nil
	}
	if err != nil {
		return trashItem{}, err
	}
	defer old.Close()
	identity, err := directoryIdentity(old)
	if err != nil {
		return trashItem{}, err
	}
	trash, err := e.openTrash(true)
	if err != nil {
		return trashItem{}, err
	}
	defer trash.Close()
	id, err := newTrashID()
	if err != nil {
		return trashItem{}, err
	}
	itemDir := trashDir + "/" + id
	if err := e.root.Mkdir(itemDir, 0700); err != nil {
		return trashItem{}, err
	}
	record := trashRecord{ID: id, Path: oldPath, Directory: directory, Identity: identity, DeletedAt: time.Now().UTC()}
	raw, err := json.Marshal(record)
	if err != nil {
		return trashItem{}, err
	}
	recordPath := itemDir + "/record.json"
	if err := e.root.WriteFile(recordPath, raw, 0600); err != nil {
		return trashItem{}, err
	}
	if err := renameNoReplace(e.root, oldPath, itemDir+"/payload"); err != nil {
		return trashItem{}, err
	}
	check, err := e.root.Open(itemDir + "/payload")
	if err != nil {
		return trashItem{}, errMutationUnconfirmed
	}
	checkID, idErr := directoryIdentity(check)
	check.Close()
	if idErr != nil || checkID != identity {
		return trashItem{}, errMutationUnconfirmed
	}
	item, err := e.root.Open(itemDir)
	if err != nil || !e.privateWriterDirectory(item) {
		if err == nil {
			item.Close()
		}
		return trashItem{}, errMutationUnconfirmed
	}
	if err := syncDirectory(item); err != nil {
		item.Close()
		return trashItem{}, errMutationUnconfirmed
	}
	item.Close()
	if err := syncDirectory(parent); err != nil {
		return trashItem{}, errMutationUnconfirmed
	}
	current, _, err := e.targetDirectory(parentPath, parentID)
	if err != nil {
		return trashItem{}, errMutationUnconfirmed
	}
	current.Close()
	return trashItem{ID: id, Path: oldPath, Directory: directory, DeletedAt: record.DeletedAt}, nil
}

func (e *export) readTrashRecord(id string) (trashRecord, error) {
	if !validTrashID(id) {
		return trashRecord{}, errPath
	}
	raw, err := e.root.ReadFile(trashDir + "/" + id + "/record.json")
	if err != nil {
		return trashRecord{}, err
	}
	var record trashRecord
	if json.Unmarshal(raw, &record) != nil || record.ID != id || !validPath(record.Path) || record.Path == "." || !validName(path.Base(record.Path)) || record.Identity == "" || record.DeletedAt.IsZero() {
		return trashRecord{}, errPath
	}
	return record, nil
}

func (e *export) listTrash() ([]trashItem, error) {
	dir, err := e.openTrash(false)
	if err != nil || dir == nil {
		return []trashItem{}, err
	}
	defer dir.Close()
	rows, err := dir.ReadDir(512)
	if err != nil && !os.IsNotExist(err) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	items := make([]trashItem, 0, len(rows))
	for _, row := range rows {
		if !row.IsDir() || !validTrashID(row.Name()) {
			continue
		}
		record, err := e.readTrashRecord(row.Name())
		if err != nil {
			continue
		}
		payload, err := e.root.Open(trashDir + "/" + record.ID + "/payload")
		if err != nil {
			continue
		}
		identity, idErr := directoryIdentity(payload)
		payload.Close()
		if idErr != nil || identity != record.Identity {
			continue
		}
		items = append(items, trashItem{ID: record.ID, Path: record.Path, Directory: record.Directory, DeletedAt: record.DeletedAt})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].DeletedAt.After(items[j].DeletedAt) })
	return items, nil
}

func (e *export) restoreItem(id string) (fileActionResult, error) {
	record, err := e.readTrashRecord(id)
	if err != nil || !e.cfg.Writable {
		return fileActionResult{}, errPath
	}
	parentPath := path.Dir(record.Path)
	parent, parentID, err := e.targetDirectory(parentPath, "")
	if err != nil {
		return fileActionResult{}, err
	}
	defer parent.Close()
	if _, err := e.root.Lstat(record.Path); err == nil {
		return fileActionResult{}, os.ErrExist
	} else if !os.IsNotExist(err) {
		return fileActionResult{}, err
	}
	payloadPath := trashDir + "/" + id + "/payload"
	payload, err := e.root.Open(payloadPath)
	if err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	identity, idErr := directoryIdentity(payload)
	payload.Close()
	if idErr != nil || identity != record.Identity {
		return fileActionResult{}, errMutationUnconfirmed
	}
	if err := renameNoReplace(e.root, payloadPath, record.Path); err != nil {
		return fileActionResult{}, err
	}
	check, err := e.open(record.Path, record.Directory)
	if err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	checkID, checkErr := directoryIdentity(check)
	check.Close()
	if checkErr != nil || checkID != record.Identity {
		return fileActionResult{}, errMutationUnconfirmed
	}
	if err := syncDirectory(parent); err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	current, _, err := e.targetDirectory(parentPath, parentID)
	if err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	current.Close()
	if err := e.root.Remove(trashDir + "/" + id + "/record.json"); err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	if err := e.root.Remove(trashDir + "/" + id); err != nil {
		return fileActionResult{}, errMutationUnconfirmed
	}
	return fileActionResult{Path: record.Path}, nil
}

func actionError(w http.ResponseWriter, err error, action string) {
	switch {
	case err == nil:
	case errors.Is(err, errPath):
		fail(w, http.StatusForbidden, "허용되지 않은 경로이거나 쓰기 권한이 없습니다.")
	case os.IsExist(err):
		fail(w, http.StatusConflict, "같은 이름의 파일이나 폴더가 있습니다.")
	case errors.Is(err, errMutationUnconfirmed):
		fail(w, http.StatusInternalServerError, action+" 결과를 확인할 수 없습니다. 목록을 새로고침한 뒤 확인하세요.")
	default:
		fail(w, http.StatusInternalServerError, action+" 결과를 확인할 수 없습니다. 자동 재시도하지 않았습니다.")
	}
}

func validateActionRequest(node, share, itemPath string) bool {
	return ident.MatchString(node) && ident.MatchString(share) && validPath(itemPath) && itemPath != "."
}

func (n *node) renameHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input renameRequest
	if !readJSON(w, r, &input) || !validateActionRequest(input.Node, input.Share, input.Path) || !validName(input.Name) {
		fail(w, http.StatusBadRequest, "파일 이름과 경로를 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	if !local && input.Node != n.cfg.NodeID {
		pin := r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
		response, err := n.requestPinned(r.Context(), input.Node, "POST", "/peer/rename", input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 이름 변경 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			var rejected apiError
			if parseJSON(io.LimitReader(response.Body, 2048), &rejected) == nil && rejected.Error != "" {
				fail(w, response.StatusCode, rejected.Error)
			} else {
				fail(w, http.StatusBadGateway, "원격 이름 변경 결과를 확인하세요.")
			}
			return
		}
		var result fileActionResult
		if parseJSON(io.LimitReader(response.Body, 2048), &result) != nil || result.Path == "" {
			fail(w, http.StatusBadGateway, "원격 이름 변경 결과를 확인하세요.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil {
		fail(w, http.StatusNotFound, "공유를 찾을 수 없습니다.")
		return
	}
	result, err := e.renameItem(input.Path, input.Name)
	if err != nil {
		actionError(w, err, "이름 변경")
		return
	}
	sendJSON(w, http.StatusOK, result)
}

func (n *node) deleteHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input deleteRequest
	if !readJSON(w, r, &input) || !validateActionRequest(input.Node, input.Share, input.Path) {
		fail(w, http.StatusBadRequest, "삭제할 파일과 경로를 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	if !local && input.Node != n.cfg.NodeID {
		pin := r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
		response, err := n.requestPinned(r.Context(), input.Node, "POST", "/peer/delete", input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 삭제 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			var rejected apiError
			if parseJSON(io.LimitReader(response.Body, 2048), &rejected) == nil && rejected.Error != "" {
				fail(w, response.StatusCode, rejected.Error)
			} else {
				fail(w, http.StatusBadGateway, "원격 삭제 결과를 확인하세요.")
			}
			return
		}
		var result trashItem
		if parseJSON(io.LimitReader(response.Body, 2048), &result) != nil || !validTrashID(result.ID) {
			fail(w, http.StatusBadGateway, "원격 삭제 결과를 확인하세요.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil {
		fail(w, http.StatusNotFound, "공유를 찾을 수 없습니다.")
		return
	}
	result, err := e.deleteItem(input.Path)
	if err != nil {
		actionError(w, err, "휴지통 이동")
		return
	}
	sendJSON(w, http.StatusOK, result)
}

func (n *node) trashListHandler(w http.ResponseWriter, r *http.Request, remote bool) {
	q := r.URL.Query()
	id, share := q.Get("node"), q.Get("share")
	if !ident.MatchString(id) || !ident.MatchString(share) {
		fail(w, http.StatusBadRequest, "공유를 확인하세요.")
		return
	}
	if remote && id != n.cfg.NodeID {
		pin := r.Header.Get("X-NTM-Source-Identity")
		if !n.matchesExpectedNode(id, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
		var result []trashItem
		if err := n.peerJSONPinned(r.Context(), id, "GET", "/peer/trash?share="+urlQueryEscape(share), nil, &result, pin); err != nil {
			fail(w, http.StatusBadGateway, "휴지통 목록을 확인할 수 없습니다.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(share)
	if e == nil {
		fail(w, http.StatusNotFound, "공유를 찾을 수 없습니다.")
		return
	}
	result, err := e.listTrash()
	if err != nil {
		fail(w, http.StatusForbidden, "이 공유의 휴지통을 열 수 없습니다.")
		return
	}
	sendJSON(w, http.StatusOK, result)
}

func (n *node) restoreHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input trashRequest
	if !readJSON(w, r, &input) || !ident.MatchString(input.Node) || !ident.MatchString(input.Share) || !validTrashID(input.ID) {
		fail(w, http.StatusBadRequest, "복구할 파일을 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, http.StatusBadRequest, "요청한 대상 서버가 다릅니다.")
		return
	}
	if !local && input.Node != n.cfg.NodeID {
		pin := r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, http.StatusConflict, publicJobError(errPeerIdentity))
			return
		}
		response, err := n.requestPinned(r.Context(), input.Node, "POST", "/peer/trash/restore", input, nil, pin)
		if err != nil {
			fail(w, http.StatusBadGateway, "원격 복구 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			var rejected apiError
			if parseJSON(io.LimitReader(response.Body, 2048), &rejected) == nil && rejected.Error != "" {
				fail(w, response.StatusCode, rejected.Error)
			} else {
				fail(w, http.StatusBadGateway, "원격 복구 결과를 확인하세요.")
			}
			return
		}
		var result fileActionResult
		if parseJSON(io.LimitReader(response.Body, 2048), &result) != nil || result.Path == "" {
			fail(w, http.StatusBadGateway, "원격 복구 결과를 확인하세요.")
			return
		}
		sendJSON(w, http.StatusOK, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil {
		fail(w, http.StatusNotFound, "공유를 찾을 수 없습니다.")
		return
	}
	result, err := e.restoreItem(input.ID)
	if err != nil {
		actionError(w, err, "복구")
		return
	}
	sendJSON(w, http.StatusOK, result)
}

func urlQueryEscape(value string) string {
	return url.QueryEscape(value)
}
