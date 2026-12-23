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
	// Do not allow a request to remove the service staging or trash area.
	if path.Base(filePath) == stageDir || path.Dir(filePath) == stageDir ||
		path.Base(filePath) == trashDir || path.Dir(filePath) == trashDir {
		return fileMutationResult{}, errPath
	}
	trash, err := e.openTrashDirectory()
	if err != nil {
		return fileMutationResult{}, err
	}
	defer trash.Close()
	id, err := newTrashID()
	if err != nil {
		return fileMutationResult{}, err
	}
	trashPath := trashDir + "/" + id + ".item"
	metaPath := trashDir + "/" + id + ".json"
	if err := e.root.Rename(filePath, trashPath); err != nil {
		if os.IsExist(err) {
			return fileMutationResult{}, errMutationUnconfirmed
		}
		return fileMutationResult{}, err
	}
	record, err := json.Marshal(trashRecord{ID: id, OriginalPath: filePath, DeletedAt: time.Now().UTC()})
	if err != nil || e.root.WriteFile(metaPath, record, 0600) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if err := syncDirectory(trash); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: filePath, TrashID: id}, nil
}

func (e *export) restorePath(id string) (fileMutationResult, error) {
	e.mutationMu.Lock()
	defer e.mutationMu.Unlock()
	if len(id) != 32 {
		return fileMutationResult{}, errPath
	}
	if _, err := hex.DecodeString(id); err != nil {
		return fileMutationResult{}, errPath
	}
	metaPath := trashDir + "/" + id + ".json"
	itemPath := trashDir + "/" + id + ".item"
	raw, err := e.root.ReadFile(metaPath)
	if err != nil {
		return fileMutationResult{}, err
	}
	var record trashRecord
	if json.Unmarshal(raw, &record) != nil || record.ID != id || !validPath(record.OriginalPath) || record.OriginalPath == "." {
		return fileMutationResult{}, errPath
	}
	item, err := e.root.Lstat(itemPath)
	if err != nil || item.Mode()&os.ModeSymlink != 0 {
		return fileMutationResult{}, errPath
	}
	parent, _, err := e.mutationParent(record.OriginalPath)
	if err != nil {
		return fileMutationResult{}, err
	}
	defer parent.Close()
	if _, err := e.root.Lstat(record.OriginalPath); err == nil {
		return fileMutationResult{}, os.ErrExist
	} else if !os.IsNotExist(err) {
		return fileMutationResult{}, err
	}
	trash, err := e.openTrashDirectory()
	if err != nil {
		return fileMutationResult{}, err
	}
	defer trash.Close()
	if err := e.moveNoReplace(trash, parent, path.Base(itemPath), path.Base(record.OriginalPath), itemPath, record.OriginalPath); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if err := e.root.Remove(metaPath); err != nil || syncDirectory(parent) != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: record.OriginalPath, TrashID: id}, nil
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
	rows, err := dir.ReadDir(2001)
	if err != nil && err != io.EOF {
		return nil, err
	}
	result := make([]trashView, 0, len(rows))
	now := time.Now().UTC()
	for _, row := range rows {
		if row.IsDir() || !strings.HasSuffix(row.Name(), ".json") {
			continue
		}
		raw, err := e.root.ReadFile(trashDir + "/" + row.Name())
		if err != nil {
			continue
		}
		var record trashRecord
		if json.Unmarshal(raw, &record) != nil || len(record.ID) != 32 || !validPath(record.OriginalPath) || record.DeletedAt.IsZero() {
			continue
		}
		if record.DeletedAt.Before(now.Add(-trashRetention)) {
			// Expiry is deliberately best-effort: only a fully valid record and
			// its matching non-symlink item may be removed. Ambiguous entries stay.
			itemPath := trashDir + "/" + record.ID + ".item"
			item, itemErr := e.root.Lstat(itemPath)
			if itemErr == nil && item.Mode()&os.ModeSymlink == 0 {
				if e.root.RemoveAll(itemPath) == nil {
					_ = e.root.Remove(trashDir + "/" + record.ID + ".json")
					continue
				}
			}
		}
		result = append(result, trashView{ID: record.ID, OriginalPath: record.OriginalPath, DeletedAt: record.DeletedAt})
	}
	_ = syncDirectory(dir)
	return result, nil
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
	if path.Base(filePath) == stageDir || newName == stageDir {
		return fileMutationResult{}, errPath
	}
	newPath := path.Join(path.Dir(filePath), newName)
	if !validPath(newPath) || newPath == filePath {
		return fileMutationResult{}, errPath
	}
	if _, err := e.root.Lstat(newPath); err == nil {
		return fileMutationResult{}, os.ErrExist
	} else if !os.IsNotExist(err) {
		return fileMutationResult{}, err
	}
	if err := e.renameNoReplace(parent, path.Base(filePath), newName, filePath, newPath); err != nil {
		if os.IsExist(err) {
			return fileMutationResult{}, os.ErrExist
		}
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if _, err := e.root.Lstat(newPath); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if err := syncDirectory(parent); err != nil {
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

