package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenameDeleteTrashAndRestorePreserveIdentity(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	originalFile, err := e.open("old.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	originalID, err := directoryIdentity(originalFile)
	originalFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	rename, err := e.renameItem("old.txt", "new.txt")
	if err != nil || rename.Path != "new.txt" {
		t.Fatal("rename failed", rename, err)
	}
	if _, err := os.Stat(filepath.Join(root, "old.txt")); !os.IsNotExist(err) {
		t.Fatal("old name remains", err)
	}
	renamed, err := e.open("new.txt", false)
	if err != nil {
		t.Fatal("renamed file is missing", err)
	}
	renamedID, idErr := directoryIdentity(renamed)
	renamed.Close()
	if idErr != nil || renamedID != originalID {
		t.Fatal("rename did not preserve identity", idErr)
	}
	if _, err := e.renameItem("new.txt", "new.txt"); !errors.Is(err, errPath) {
		t.Fatal("same-name rename was accepted", err)
	}
	item, err := e.deleteItem("new.txt")
	if err != nil || !validTrashID(item.ID) || item.Path != "new.txt" || item.Directory {
		t.Fatal("trash move failed", item, err)
	}
	if _, err := os.Stat(filepath.Join(root, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("deleted item remains", err)
	}
	items, err := e.listTrash()
	if err != nil || len(items) != 1 || items[0].ID != item.ID {
		t.Fatal("trash listing failed", items, err)
	}
	if _, err := e.restoreItem(item.ID); err != nil {
		t.Fatal("restore failed", err)
	}
	restored, err := e.open("new.txt", false)
	if err != nil {
		t.Fatal("restored file is missing", err)
	}
	restoredID, idErr := directoryIdentity(restored)
	restored.Close()
	if idErr != nil || restoredID != originalID {
		t.Fatal("restore did not preserve identity", idErr)
	}
	items, err = e.listTrash()
	if err != nil || len(items) != 0 {
		t.Fatal("restored item remains in trash", items, err)
	}
	content, err := os.ReadFile(filepath.Join(root, "new.txt"))
	if err != nil || string(content) != "keep me" {
		t.Fatal("restored content changed", err)
	}
}

func TestDeleteAndRestoreProtectExistingName(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e, err := newExport(exportConfig{ID: "received", Path: root, Writable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err := e.deleteItem("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.restoreItem(item.ID); !errors.Is(err, os.ErrExist) {
		t.Fatal("restore overwrote an existing file", err)
	}
	content, err := os.ReadFile(filepath.Join(root, "a.txt"))
	if err != nil || string(content) != "new" {
		t.Fatal("existing file changed", err)
	}
	items, err := e.listTrash()
	if err != nil || len(items) != 1 || items[0].ID != item.ID {
		t.Fatal("blocked restore lost trash item", items, err)
	}
}

func TestFileActionsHTTPRoutesUseTrashAndRestore(t *testing.T) {
	n, _ := connectionNode(t, "file-actions")
	e := n.getExport("files")
	e.cfg.Writable = true
	if err := e.initStage(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path, "route.txt"), []byte("route"), 0600); err != nil {
		t.Fatal(err)
	}
	session := passwordSession(n.auth, "file-actions-session")
	request := func(method, uri, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, uri, strings.NewReader(body))
		r.Header.Set("Origin", n.cfg.Origin)
		r.Header.Set("Content-Type", "application/json")
		for _, cookie := range session.Cookies() {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		n.handler().ServeHTTP(w, r)
		return w
	}
	rename := request("POST", "/api/rename", `{"node":"file-actions","share":"files","path":"route.txt","name":"renamed.txt"}`)
	if rename.Code != 200 {
		t.Fatal(rename.Code, rename.Body.String())
	}
	var renamed fileActionResult
	if json.Unmarshal(rename.Body.Bytes(), &renamed) != nil || renamed.Path != "renamed.txt" {
		t.Fatal("bad rename response", rename.Body.String())
	}
	removed := request("POST", "/api/delete", `{"node":"file-actions","share":"files","path":"renamed.txt"}`)
	if removed.Code != 200 {
		t.Fatal(removed.Code, removed.Body.String())
	}
	var item trashItem
	if json.Unmarshal(removed.Body.Bytes(), &item) != nil || !validTrashID(item.ID) {
		t.Fatal("bad delete response", removed.Body.String())
	}
	listed := request("GET", "/api/trash?node=file-actions&share=files", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), item.ID) {
		t.Fatal(listed.Code, listed.Body.String())
	}
	restored := request("POST", "/api/trash/restore", `{"node":"file-actions","share":"files","id":"`+item.ID+`"}`)
	if restored.Code != 200 {
		t.Fatal(restored.Code, restored.Body.String())
	}
	if content, err := os.ReadFile(filepath.Join(e.cfg.Path, "renamed.txt")); err != nil || string(content) != "route" {
		t.Fatal("route restore failed", err)
	}
}

func TestFileActionsForwardToThePinnedRemote(t *testing.T) {
	front, _ := connectionNode(t, "action-front")
	remote, _ := connectionNode(t, "action-remote")
	for _, pair := range [][2]*node{{front, remote}, {remote, front}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	e := remote.getExport("files")
	e.cfg.Writable = true
	if err := e.initStage(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path, "remote.txt"), []byte("remote"), 0600); err != nil {
		t.Fatal(err)
	}
	identity := front.uploadTargetIdentity("action-remote")
	rename := browseRequest(front, "POST", "/api/rename", `{"node":"action-remote","share":"files","path":"remote.txt","name":"remote-new.txt"}`, "X-NTM-Target-Identity", identity)
	if rename.Code != 200 {
		t.Fatal(rename.Code, rename.Body.String())
	}
	removed := browseRequest(front, "POST", "/api/delete", `{"node":"action-remote","share":"files","path":"remote-new.txt"}`, "X-NTM-Target-Identity", identity)
	if removed.Code != 200 {
		t.Fatal(removed.Code, removed.Body.String())
	}
	var item trashItem
	if json.Unmarshal(removed.Body.Bytes(), &item) != nil || !validTrashID(item.ID) {
		t.Fatal("bad remote delete response", removed.Body.String())
	}
	restored := browseRequest(front, "POST", "/api/trash/restore", `{"node":"action-remote","share":"files","id":"`+item.ID+`"}`, "X-NTM-Target-Identity", identity)
	if restored.Code != 200 {
		t.Fatal(restored.Code, restored.Body.String())
	}
	if content, err := os.ReadFile(filepath.Join(e.cfg.Path, "remote-new.txt")); err != nil || string(content) != "remote" {
		t.Fatal("remote restore failed", err)
	}
}
