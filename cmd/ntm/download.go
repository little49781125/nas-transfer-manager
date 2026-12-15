package main

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

var downloadRequestHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Match"}

func downloadHeaders(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
}

func (n *node) download(w http.ResponseWriter, r *http.Request, peer bool) {
	q := r.URL.Query()
	id, share, relative := q.Get("node"), q.Get("share"), q.Get("path")
	if peer {
		id = n.cfg.NodeID
	}
	pin := ""
	if !peer {
		pin = q.Get("source_identity")
		if !n.matchesExpectedNode(id, pin) {
			fail(w, 409, publicJobError(errPeerIdentity))
			return
		}
	}
	if !ident.MatchString(id) || !ident.MatchString(share) || !validPath(relative) || relative == "." {
		fail(w, 400, "다운로드할 서버·공유·파일을 확인하세요.")
		return
	}
	for _, key := range downloadRequestHeaders {
		values := r.Header.Values(key)
		if len(values) > 1 || len(r.Header.Get(key)) > 256 {
			fail(w, 400, "다운로드 요청 헤더가 올바르지 않습니다.")
			return
		}
	}
	if strings.Contains(r.Header.Get("Range"), ",") {
		fail(w, 400, "한 번에 하나의 바이트 범위만 다운로드할 수 있습니다.")
		return
	}
	if id != n.cfg.NodeID {
		response, err := n.requestPinned(r.Context(), id, r.Method, "/peer/download?"+url.Values{"share": {share}, "path": {relative}}.Encode(), nil, r.Header, pin)
		if err != nil {
			fail(w, 502, "원격 파일에 연결할 수 없습니다.")
			return
		}
		defer response.Body.Close()
		switch response.StatusCode {
		case 200, 206, 304, 412, 416:
		default:
			fail(w, 502, "원격 파일을 열 수 없습니다. 권한과 현재 경로를 확인하세요.")
			return
		}
		if (response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity") || response.ContentLength < 0 || response.ContentLength > maxFileSize {
			fail(w, 502, "원격 다운로드 응답을 확인할 수 없습니다.")
			return
		}
		for _, key := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "ETag"} {
			if value := response.Header.Get(key); value != "" {
				w.Header().Set(key, value)
			}
		}
		downloadHeaders(w, path.Base(relative))
		w.WriteHeader(response.StatusCode)
		if r.Method != http.MethodHead {
			// Errors after headers leave a truncated response. Never append JSON to file data.
			_, _ = io.CopyBuffer(w, response.Body, make([]byte, 64<<10))
		}
		return
	}
	f, err := n.openSource(sourceRef{Node: id, Share: share, Path: relative})
	if err != nil {
		fail(w, 403, "이 파일을 다운로드할 수 없습니다.")
		return
	}
	defer f.Close()
	version, length, err := fileVersion(f)
	if err != nil || length < 0 || length > maxFileSize {
		fail(w, 403, "파일 상태와 크기를 확인할 수 없습니다.")
		return
	}
	downloadHeaders(w, path.Base(relative))
	// Metadata is not a byte digest: use a weak validator. In particular, do not
	// advertise Last-Modified as a strong If-Range validator for mutable files.
	w.Header().Set("ETag", `W/"`+shaHex([]byte(version))+`"`)
	http.ServeContent(w, r, path.Base(relative), time.Time{}, io.NewSectionReader(f, 0, length))
}

func (n *node) downloadRoutes(admin, peer func(string, http.HandlerFunc)) {
	admin("GET /api/download", func(w http.ResponseWriter, r *http.Request) { n.download(w, r, false) })
	peer("GET /peer/download", func(w http.ResponseWriter, r *http.Request) { n.download(w, r, true) })
}
