package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"
)

func searchFixture(t *testing.T) *export {
	t.Helper()
	e, err := newExport(exportConfig{ID: "files", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.close)
	return e
}

func TestSearchUsesGuardedPathsAndUnicodeNames(t *testing.T) {
	e := searchFixture(t)
	for _, dir := range []string{"a/deep", "b", "private", ".ntm-hidden"} {
		if err := os.MkdirAll(filepath.Join(e.cfg.Path, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	nfd := norm.NFD.String("자료-Needle.txt")
	for _, name := range []string{"a/deep/Needle.txt", "b/needle.TXT", "a/" + nfd, "private/Needle-secret.txt", ".ntm-hidden/Needle-secret.txt", "opaque.bin"} {
		if err := os.WriteFile(filepath.Join(e.cfg.Path, name), []byte("content must not be searched: needle"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	private, err := e.open("private", true)
	if err != nil {
		t.Fatal(err)
	}
	id, err := directoryIdentity(private)
	private.Close()
	if err != nil {
		t.Fatal(err)
	}
	e.blocked = map[string]bool{id: true}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(e.cfg.Path, "Needle-hardlink.txt")); err != nil {
		t.Fatal(err)
	}
	result, err := e.search(context.Background(), ".", "NEEDLE")
	if err != nil || len(result.Entries) != 3 || result.Skipped < 3 {
		t.Fatal("guarded search", result, err)
	}
	got := []string{}
	for _, entry := range result.Entries {
		got = append(got, entry.Path)
	}
	slices.Sort(got)
	want := []string{"a/deep/Needle.txt", "b/needle.TXT", "a/" + nfd}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatal("wrong relative paths", got)
	}
	korean, err := e.search(context.Background(), "a", "자료")
	if err != nil || len(korean.Entries) != 1 || korean.Entries[0].Path != "a/"+nfd {
		t.Fatal("canonical Korean name search", korean, err)
	}
	for _, bad := range []string{"../outside", ".ntm-hidden"} {
		if _, err := e.search(context.Background(), bad, "needle"); err == nil {
			t.Fatal("accepted private or escaped base", bad)
		}
	}
}

func TestSearchRejectsSymbolicLinkDirectory(t *testing.T) {
	e := searchFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "Needle-secret.txt"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.cfg.Path, "linked")); err != nil {
		t.Skip("local symlink fixture not available:", err)
	}
	result, err := e.search(context.Background(), ".", "needle")
	if err != nil || len(result.Entries) != 0 || result.Skipped != 1 {
		t.Fatal("followed a symbolic link", result, err)
	}
}

func TestSearchLimitsCancellationAndRevocation(t *testing.T) {
	e := searchFixture(t)
	for i := 0; i < 201; i++ {
		if err := os.WriteFile(filepath.Join(e.cfg.Path, fmt.Sprintf("match-%03d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := e.search(context.Background(), ".", "match")
	if err != nil || len(result.Entries) != searchMatches || !slices.Contains(result.Limits, "match_limit") {
		t.Fatal("unbounded matches", result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.search(ctx, ".", "match"); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result, err = e.search(ctx, ".", "match")
	if err != nil || !slices.Contains(result.Limits, "time_limit") {
		t.Fatal("deadline not marked incomplete", result, err)
	}
	e.revoked.Store(true)
	if _, err := e.search(context.Background(), ".", "match"); err == nil {
		t.Fatal("accepted revoked export")
	}
}

func TestSearchRoutesRequireAuthenticationAndPreserveBusyLimit(t *testing.T) {
	n, _ := connectionNode(t, "search-node")
	for _, route := range []string{"/api/search", "/peer/search"} {
		r := httptest.NewRequest("GET", route+"?share=files&query=needle", nil)
		w := httptest.NewRecorder()
		n.handler().ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Fatal("unauthenticated search", route, w.Code)
		}
	}
	request := func(query, base, share string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/search?"+url.Values{"node": {n.cfg.NodeID}, "share": {share}, "path": {base}, "query": {query}}.Encode(), nil)
		w := httptest.NewRecorder()
		n.searchFiles(w, r, true)
		return w
	}
	for _, bad := range []string{"", " ", "bad\x00query"} {
		if w := request(bad, ".", "files"); w.Code != 400 {
			t.Fatal("invalid query accepted", w.Code)
		}
	}
	if w := request("needle", "../state", "files"); w.Code != 400 {
		t.Fatal("escape accepted")
	}
	if w := request("needle", ".", "missing"); w.Code != 404 {
		t.Fatal("missing export accepted")
	}
	n.searchMu.Lock()
	if w := request("needle", ".", "files"); w.Code != 409 {
		t.Fatal("concurrent search accepted")
	}
	n.searchMu.Unlock()
	w := request("needle", ".", "files")
	var result searchResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Entries == nil {
		t.Fatal("invalid empty search response", w.Code, w.Body.String())
	}
}

func TestSearchDirectoryBudgetIsReported(t *testing.T) {
	e := searchFixture(t)
	for i := 0; i < searchDirectories+1; i++ {
		if err := os.Mkdir(filepath.Join(e.cfg.Path, fmt.Sprintf("folder-%03d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	result, err := e.search(context.Background(), ".", "not-found")
	if err != nil || result.Directories != searchDirectories || !slices.Contains(result.Limits, "directory_limit") {
		t.Fatal("directory budget was not enforced", result, err)
	}
}
