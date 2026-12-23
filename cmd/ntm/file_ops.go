package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path"
)

var errMutationUnconfirmed = errors.New("file change outcome is unconfirmed")

type fileMutationRequest struct {
	Node    string `json:"node"`
	Share   string `json:"share"`
	Path    string `json:"path"`
	NewName string `json:"new_name,omitempty"`
}

type fileMutationResult struct {
	Path string `json:"path"`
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
	// Do not allow a request to remove the service staging area or a path that
	// changed identity between validation and the root operation.
	if path.Base(filePath) == stageDir || path.Dir(filePath) == stageDir {
		return fileMutationResult{}, errPath
	}
	if err := e.root.RemoveAll(filePath); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if _, err := e.root.Lstat(filePath); !os.IsNotExist(err) {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	if err := syncDirectory(parent); err != nil {
		return fileMutationResult{}, errMutationUnconfirmed
	}
	return fileMutationResult{Path: filePath}, nil
}

func (e *export) renamePath(filePath, newName string) (fileMutationResult, error) {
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

