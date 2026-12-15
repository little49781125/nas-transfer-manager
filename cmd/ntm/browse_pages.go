package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const browsePageSize = 500

var errBrowsePage = errors.New("folder listing changed or continuation expired")

type browseCursor struct {
	Scope   string `json:"scope"`
	Version string `json:"version"`
	Offset  int64  `json:"offset"`
	Expires int64  `json:"expires"`
}

func browseScope(share, path string) string {
	return shaHex([]byte("ntm-browse-v1\n" + share + "\n" + path))
}

func (n *node) encodeBrowseCursor(value browseCursor) string {
	raw, _ := json.Marshal(value)
	mac := hmac.New(sha256.New, n.pageKey[:])
	mac.Write([]byte("ntm-browse-cursor-v1\n"))
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (n *node) decodeBrowseCursor(token, share, path string) (browseCursor, error) {
	var result browseCursor
	left, right, ok := strings.Cut(token, ".")
	if !ok || len(token) > 1024 {
		return result, errBrowsePage
	}
	raw, err := base64.RawURLEncoding.DecodeString(left)
	signature, sigErr := base64.RawURLEncoding.DecodeString(right)
	if err != nil || sigErr != nil {
		return result, errBrowsePage
	}
	mac := hmac.New(sha256.New, n.pageKey[:])
	mac.Write([]byte("ntm-browse-cursor-v1\n"))
	mac.Write(raw)
	if !hmac.Equal(signature, mac.Sum(nil)) || parseJSON(strings.NewReader(string(raw)), &result) != nil ||
		result.Scope != browseScope(share, path) || !hexDigest(result.Version) || result.Offset < browsePageSize ||
		result.Offset%browsePageSize != 0 || result.Expires <= time.Now().Unix() || result.Expires > time.Now().Add(16*time.Minute).Unix() {
		return browseCursor{}, errBrowsePage
	}
	return result, nil
}

func (n *node) browsePage(ctx context.Context, e *export, share, path, token string) (fileList, error) {
	return n.browsePageWithReadiness(ctx, e, share, path, token, false)
}

func (n *node) browsePageWithReadiness(ctx context.Context, e *export, share, path, token string, readiness bool) (fileList, error) {
	if !ident.MatchString(share) || !validPath(path) {
		return fileList{}, errPath
	}
	var cursor browseCursor
	var err error
	if token != "" {
		cursor, err = n.decodeBrowseCursor(token, share, path)
		if err != nil {
			return fileList{}, err
		}
	}
	dir, err := e.open(path, true)
	if err != nil {
		return fileList{}, err
	}
	defer dir.Close()
	version, err := directoryVersion(dir)
	if err != nil {
		return fileList{}, err
	}
	if token != "" && cursor.Version != version {
		return fileList{}, errBrowsePage
	}
	// Reopen for each page: retain no file descriptor, goroutine or session after
	// the request. Skipping raw directory records never follows or opens entries.
	for remaining := cursor.Offset; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return fileList{}, err
		}
		rows, err := dir.ReadDir(int(min(remaining, browsePageSize)))
		if err != nil && err != io.EOF {
			return fileList{}, err
		}
		if len(rows) == 0 {
			return fileList{}, errBrowsePage
		}
		remaining -= int64(len(rows))
	}
	if err := ctx.Err(); err != nil {
		return fileList{}, err
	}
	rows, err := dir.ReadDir(browsePageSize + 1)
	if err != nil && err != io.EOF {
		return fileList{}, err
	}
	result := fileList{Entries: []fileEntry{}, Truncated: len(rows) > browsePageSize, ListingVersion: version}
	if result.Truncated {
		rows = rows[:browsePageSize]
	}
	result, err = e.listRowsContext(ctx, path, rows, result)
	if err != nil {
		return fileList{}, err
	}
	if readiness {
		result.Destination = e.destinationReadiness(ctx, path, dir)
	}
	// Detect ordinary additions/removals/renames and a replaced path binding.
	// This is a listing guard, not a snapshot of file contents or a defense
	// against a privileged actor restoring filesystem timestamps.
	after, err := directoryVersion(dir)
	if err != nil || after != version {
		return fileList{}, errBrowsePage
	}
	current, err := e.open(path, true)
	if err != nil {
		return fileList{}, errBrowsePage
	}
	rebound, versionErr := directoryVersion(current)
	current.Close()
	if versionErr != nil || rebound != version {
		return fileList{}, errBrowsePage
	}
	if result.Truncated {
		expires := cursor.Expires
		if token == "" {
			expires = time.Now().Add(15 * time.Minute).Unix()
		}
		result.NextCursor = n.encodeBrowseCursor(browseCursor{browseScope(share, path), version, cursor.Offset + browsePageSize, expires})
	}
	return result, ctx.Err()
}

func (n *node) pagedFiles(w http.ResponseWriter, r *http.Request, e *export, share, path, cursor string) {
	select {
	case n.pageSlots <- struct{}{}:
		defer func() { <-n.pageSlots }()
	default:
		fail(w, 429, "다른 파일 목록을 불러오는 중입니다. 잠시 후 다시 눌러 주세요.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	result, err := n.browsePageWithReadiness(ctx, e, share, path, cursor, r.URL.Query().Get("readiness") == "1")
	if errors.Is(err, errBrowsePage) {
		fail(w, 409, "폴더 내용이 바뀌었거나 목록 시간이 지났습니다. 새로고침해서 다시 열어 주세요.")
	} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		fail(w, 503, "목록을 불러오는 데 시간이 걸립니다. 잠시 후 다시 눌러 주세요.")
	} else if err != nil {
		fail(w, 403, "이 폴더를 열 수 없습니다. 접근 권한을 확인해 주세요.")
	} else {
		sendJSON(w, 200, result)
	}
}
