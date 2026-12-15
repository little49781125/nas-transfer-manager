package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const searchEntries = 5000
const searchDirectories = 128
const searchDepth = 16
const searchMatches = 200

type searchEntry struct {
	fileEntry
	Path string `json:"path"`
}

type searchResult struct {
	Entries     []searchEntry `json:"entries"`
	Examined    int           `json:"examined"`
	Directories int           `json:"directories"`
	Skipped     int           `json:"skipped"`
	Limits      []string      `json:"limits"`
}

func searchKey(value string) string { return strings.ToLower(norm.NFC.String(value)) }

func validSearch(query string) bool {
	return len(query) > 0 && len(query) <= 512 && utf8.ValidString(query) &&
		strings.TrimSpace(query) != "" && !strings.ContainsFunc(query, unicode.IsControl)
}

func (e *export) search(ctx context.Context, base, query string) (searchResult, error) {
	result := searchResult{Entries: []searchEntry{}, Limits: []string{}}
	if !validPath(base) || !validSearch(query) {
		return result, errPath
	}
	addLimit := func(reason string) {
		if !slices.Contains(result.Limits, reason) {
			result.Limits = append(result.Limits, reason)
		}
	}
	type directory struct {
		path  string
		depth int
	}
	pending := []directory{{base, 0}}
	folded := searchKey(query)
	for len(pending) != 0 {
		if e.revoked.Load() {
			return result, errPath
		}
		if err := ctx.Err(); err != nil {
			if !errors.Is(err, context.DeadlineExceeded) {
				return result, err
			}
			addLimit("time_limit")
			break
		}
		if result.Examined >= searchEntries {
			addLimit("entry_limit")
			break
		}
		if result.Directories >= searchDirectories {
			addLimit("directory_limit")
			break
		}
		current := pending[0]
		pending = pending[1:]
		result.Directories++
		listing, err := e.listContext(ctx, current.path, min(2000, searchEntries-result.Examined))
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			if current.path == base {
				return result, err
			}
			result.Skipped++
			continue
		}
		result.Examined += len(listing.Entries) + listing.Skipped
		result.Skipped += listing.Skipped
		if listing.Truncated {
			addLimit("list_limit")
		}
		for _, entry := range listing.Entries {
			relative := path.Join(current.path, entry.Name)
			if !validPath(relative) {
				result.Skipped++
				continue
			}
			if strings.Contains(searchKey(entry.Name), folded) {
				result.Entries = append(result.Entries, searchEntry{fileEntry: entry, Path: relative})
				if len(result.Entries) == searchMatches {
					addLimit("match_limit")
					return result, nil
				}
			}
			if entry.Dir {
				if current.depth >= searchDepth {
					addLimit("depth_limit")
					continue
				}
				if len(pending)+result.Directories >= searchDirectories {
					addLimit("directory_limit")
					continue
				}
				pending = append(pending, directory{relative, current.depth + 1})
			}
		}
		if err != nil {
			addLimit("time_limit")
			break
		}
	}
	if e.revoked.Load() {
		return result, errPath
	}
	return result, nil
}

func (n *node) searchFiles(w http.ResponseWriter, r *http.Request, remote bool) {
	q := r.URL.Query()
	share, base, query, id := q.Get("share"), q.Get("path"), q.Get("query"), q.Get("node")
	pin := ""
	if remote {
		pin = r.Header.Get("X-NTM-Source-Identity")
		if !n.matchesExpectedNode(id, pin) {
			fail(w, 409, publicJobError(errPeerIdentity))
			return
		}
	}
	if base == "" {
		base = "."
	}
	if !ident.MatchString(share) || !validPath(base) || !validSearch(query) {
		fail(w, 400, "검색어와 검색할 폴더를 확인하세요.")
		return
	}
	if !n.searchMu.TryLock() {
		fail(w, 409, "이미 다른 검색을 처리하고 있습니다. 잠시 후 다시 검색하세요.")
		return
	}
	defer n.searchMu.Unlock()
	if remote && id != n.cfg.NodeID {
		var result searchResult
		endpoint := "/peer/search?" + url.Values{"share": {share}, "path": {base}, "query": {query}}.Encode()
		if err := n.peerJSONPinned(r.Context(), id, "GET", endpoint, nil, &result, pin); err != nil {
			fail(w, 502, "상대 서버의 검색을 완료하지 못했습니다. 연결 상태를 확인하세요.")
			return
		}
		sendJSON(w, 200, result)
		return
	}
	e := n.getExport(share)
	if e == nil {
		fail(w, 404, "공유를 찾을 수 없습니다.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	result, err := e.search(ctx, base, query)
	if err != nil {
		fail(w, 403, "이 폴더를 검색할 수 없습니다.")
		return
	}
	sendJSON(w, 200, result)
}

func (n *node) searchRoutes(admin, peer func(string, http.HandlerFunc)) {
	admin("GET /api/search", func(w http.ResponseWriter, r *http.Request) { n.searchFiles(w, r, true) })
	peer("GET /peer/search", func(w http.ResponseWriter, r *http.Request) { n.searchFiles(w, r, false) })
}
