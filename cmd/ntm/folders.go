package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path"
)

var errFolderUnconfirmed = errors.New("folder creation outcome is unconfirmed")

type folderRequest struct {
	Node  string `json:"node"`
	Share string `json:"share"`
	Path  string `json:"path"`
	Name  string `json:"name"`
}

type folderResult struct {
	Path string `json:"path"`
}

func (e *export) createFolder(parentPath, name string) (folderResult, error) {
	if !validName(name) || !validPath(parentPath) || !validPath(path.Join(parentPath, name)) {
		return folderResult{}, errPath
	}
	parent, identity, err := e.targetDirectory(parentPath, "")
	if err != nil {
		return folderResult{}, err
	}
	defer parent.Close()
	childPath := path.Join(parentPath, name)
	if err := e.mkdirChild(parent, childPath); err != nil {
		return folderResult{}, err
	}
	// A directory may exist after any later failure. Preserve it for inspection.
	child, _, err := e.targetDirectory(childPath, "")
	if err != nil {
		return folderResult{}, errFolderUnconfirmed
	}
	if err := syncDirectory(child); err != nil {
		child.Close()
		return folderResult{}, errFolderUnconfirmed
	}
	child.Close()
	if err := syncDirectory(parent); err != nil {
		return folderResult{}, errFolderUnconfirmed
	}
	current, _, err := e.targetDirectory(parentPath, identity)
	if err != nil {
		return folderResult{}, errFolderUnconfirmed
	}
	current.Close()
	return folderResult{Path: childPath}, nil
}

func (n *node) createFolderHandler(w http.ResponseWriter, r *http.Request, local bool) {
	var input folderRequest
	if !readJSON(w, r, &input) {
		return
	}
	if input.Path == "" {
		input.Path = "."
	}
	if !ident.MatchString(input.Node) || !ident.MatchString(input.Share) ||
		!validPath(input.Path) || !validName(input.Name) || !validPath(path.Join(input.Path, input.Name)) {
		fail(w, 400, "폴더 이름과 경로를 확인하세요.")
		return
	}
	if local && input.Node != n.cfg.NodeID {
		fail(w, 400, "요청한 대상 서버가 다릅니다.")
		return
	}
	pin := ""
	if !local {
		pin = r.Header.Get("X-NTM-Target-Identity")
		if !n.matchesExpectedNode(input.Node, pin) {
			fail(w, 409, publicJobError(errPeerIdentity))
			return
		}
	}
	if !local && input.Node != n.cfg.NodeID {
		response, err := n.requestPinned(r.Context(), input.Node, "POST", "/peer/folders", input, nil, pin)
		if err != nil {
			fail(w, 502, "원격 폴더 생성 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		defer response.Body.Close()
		if response.StatusCode == 400 || response.StatusCode == 403 || response.StatusCode == 409 {
			var rejected apiError
			if parseJSON(io.LimitReader(response.Body, 2048), &rejected) == nil && rejected.Error != "" && len(rejected.Error) < 300 {
				fail(w, response.StatusCode, rejected.Error)
				return
			}
		}
		var result folderResult
		if response.StatusCode != 200 || parseJSON(io.LimitReader(response.Body, 2048), &result) != nil || result.Path != path.Join(input.Path, input.Name) {
			fail(w, 502, "원격 폴더 생성 결과를 확인하세요. 자동 재시도하지 않았습니다.")
			return
		}
		sendJSON(w, 200, result)
		return
	}
	e := n.getExport(input.Share)
	if e == nil || !e.cfg.Writable {
		fail(w, 403, "쓰기 가능한 공유를 선택하세요.")
		return
	}
	result, err := e.createFolder(input.Path, input.Name)
	switch {
	case err == nil:
		sendJSON(w, 200, result)
	case os.IsExist(err):
		fail(w, 409, "같은 이름의 파일이나 폴더가 있습니다.")
	case errors.Is(err, errPath):
		fail(w, 403, "허용되지 않은 경로입니다.")
	default:
		fail(w, 500, "폴더 생성 결과를 확인할 수 없습니다. 목록을 새로고침해 확인하세요.")
	}
}
