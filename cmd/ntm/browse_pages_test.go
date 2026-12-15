package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fillBrowseFolder(t *testing.T, e *export, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		if err := os.WriteFile(filepath.Join(e.cfg.Path, fmt.Sprintf("file-%05d.txt", i)), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPagedBrowseEnumeratesBeyondOldLimitWithoutDuplicates(t *testing.T) {
	n, _ := connectionNode(t, "paged")
	e := n.getExport("files")
	fillBrowseFolder(t, e, 2107)
	if err := os.Mkdir(filepath.Join(e.cfg.Path, "@eaDir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path, "@eaDir", "private.txt"), []byte("excluded"), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := e.list(".")
	if err != nil || !legacy.Truncated || legacy.NextCursor != "" {
		t.Fatal(legacy, err)
	}
	seen := map[string]bool{}
	token, version := "", ""
	pages, skipped := 0, 0
	for {
		page, err := n.browsePage(context.Background(), e, "files", ".", token)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if pages > 6 {
			t.Fatal("pagination did not finish")
		}
		if len(page.Entries) > browsePageSize || version != "" && page.ListingVersion != version {
			t.Fatal("page contract changed")
		}
		version = page.ListingVersion
		skipped += page.Skipped
		for _, entry := range page.Entries {
			if seen[entry.Name] || strings.HasPrefix(entry.Name, "@") {
				t.Fatal("duplicate or protected entry", entry.Name)
			}
			seen[entry.Name] = true
		}
		if page.NextCursor == "" {
			if page.Truncated {
				t.Fatal("truncated without continuation")
			}
			break
		}
		if !page.Truncated || token == page.NextCursor {
			t.Fatal("invalid continuation")
		}
		token = page.NextCursor
	}
	if len(seen) != 2107 || pages != 5 || skipped != 1 {
		t.Fatal(len(seen), pages, skipped)
	}
}

func TestPagedBrowseRejectsTamperingDifferentScopeExpiryAndRestart(t *testing.T) {
	n, _ := connectionNode(t, "cursor-a")
	other, _ := connectionNode(t, "cursor-b")
	e := n.getExport("files")
	fillBrowseFolder(t, e, 501)
	page, err := n.browsePage(context.Background(), e, "files", ".", "")
	if err != nil || page.NextCursor == "" {
		t.Fatal(err)
	}
	decoded, err := n.decodeBrowseCursor(page.NextCursor, "files", ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"tamper", "share", "path", "expired", "offset", "restart"} {
		t.Run(scenario, func(t *testing.T) {
			token, share, path, node := page.NextCursor, "files", ".", n
			switch scenario {
			case "tamper":
				token = "X" + token[1:]
			case "share":
				share = "other"
			case "path":
				path = "other"
			case "expired":
				value := decoded
				value.Expires = time.Now().Add(-time.Second).Unix()
				token = n.encodeBrowseCursor(value)
			case "offset":
				value := decoded
				value.Offset = 1
				token = n.encodeBrowseCursor(value)
			case "restart":
				node = other
			}
			if _, err := node.browsePage(context.Background(), e, share, path, token); !errors.Is(err, errBrowsePage) {
				t.Fatal("invalid cursor accepted", err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path, "new-file.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.browsePage(context.Background(), e, "files", ".", page.NextCursor); !errors.Is(err, errBrowsePage) {
		t.Fatal("changed folder merged", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := n.browsePage(ctx, e, "files", ".", ""); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled request continued", err)
	}
}

func TestPagedBrowseForwardsPinnedPeerAndItsStaleCursorRefusal(t *testing.T) {
	front, _ := connectionNode(t, "front-page")
	remote, _ := connectionNode(t, "remote-page")
	for _, pair := range [][2]*node{{front, remote}, {remote, front}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	e := remote.getExport("files")
	fillBrowseFolder(t, e, 501)
	base := "/api/files?" + url.Values{"node": {"remote-page"}, "share": {"files"}, "path": {"."}, "page": {"1"}}.Encode()
	pin := front.uploadTargetIdentity("remote-page")
	w := browseRequest(front, "GET", base, "", "X-NTM-Source-Identity", pin)
	var page fileList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Entries) != 500 || page.NextCursor == "" {
		t.Fatal(w.Code, w.Body.String())
	}
	next := base + "&cursor=" + url.QueryEscape(page.NextCursor)
	w = browseRequest(front, "GET", next, "", "X-NTM-Source-Identity", pin)
	var last fileList
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &last) != nil || len(last.Entries) != 1 || last.NextCursor != "" {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := os.WriteFile(filepath.Join(e.cfg.Path, "added.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	w = browseRequest(front, "GET", next, "", "X-NTM-Source-Identity", pin)
	if w.Code != 409 {
		t.Fatal("peer stale cursor became an opaque gateway error", w.Code, w.Body.String())
	}
	if w = browseRequest(front, "GET", next, "", "X-NTM-Source-Identity", strings.Repeat("a", 64)); w.Code != 409 {
		t.Fatal("stale identity accepted", w.Code)
	}
}

func TestPagedBrowseRejectsMalformedQueriesPrivatePathsAndExcessConcurrency(t *testing.T) {
	n, _ := connectionNode(t, "bounded-page")
	base := "/api/files?node=bounded-page&share=files&path=.&page=1"
	pin := n.uploadTargetIdentity(n.cfg.NodeID)
	for _, suffix := range []string{"&page=1", "&cursor=a&cursor=b", "&cursor=" + strings.Repeat("x", 1025)} {
		if w := browseRequest(n, "GET", base+suffix, "", "X-NTM-Source-Identity", pin); w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
	if w := browseRequest(n, "GET", base+"&cursor=invalid", "", "X-NTM-Source-Identity", pin); w.Code != 409 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"../private", stageDir, "@eaDir", "#recycle"} {
		if _, err := n.browsePage(context.Background(), n.getExport("files"), "files", path, ""); !errors.Is(err, errPath) {
			t.Fatal("private path accepted", path, err)
		}
	}
	n.pageSlots <- struct{}{}
	n.pageSlots <- struct{}{}
	w := browseRequest(n, "GET", base, "", "X-NTM-Source-Identity", pin)
	<-n.pageSlots
	<-n.pageSlots
	if w.Code != 429 {
		t.Fatal("unbounded page concurrency", w.Code)
	}
	if w = browseRequest(n, "GET", base, "", "X-NTM-Source-Identity", pin); w.Code != 200 {
		t.Fatal("busy gate was not released", w.Code)
	}
}
