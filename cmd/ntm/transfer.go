package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

const chunkSize int64 = 1 << 20
const maxFileSize int64 = 64 << 30

type sourceRef struct {
	Node  string `json:"node"`
	Share string `json:"share"`
	Path  string `json:"path"`
}

type fileMeta struct {
	Size     int64     `json:"size"`
	Version  string    `json:"version"`
	SHA256   string    `json:"sha256"`
	Modified time.Time `json:"modified_at,omitzero"`
}

func shaHex(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func fileHash(ctx context.Context, file *os.File, length int64) (string, error) {
	hash := sha256.New()
	copied, err := io.Copy(hash, contextReader{ctx, io.NewSectionReader(file, 0, length)})
	if err != nil {
		return "", err
	}
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if copied != length || info.Size() != length {
		return "", errSourceChanged
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (n *node) openSource(ref sourceRef) (*os.File, error) {
	export := n.getExport(ref.Share)
	if export == nil || !validPath(ref.Path) || ref.Path == "." {
		return nil, errPath
	}
	return export.readFile(ref.Path)
}

func (n *node) localMeta(ctx context.Context, ref sourceRef) (fileMeta, error) {
	file, err := n.openSource(ref)
	if err != nil {
		return fileMeta{}, err
	}
	defer file.Close()
	version, length, err := fileVersion(file)
	if err != nil || length < 0 || length > maxFileSize {
		return fileMeta{}, errors.New("cannot verify source metadata or file exceeds size limit")
	}
	info, err := file.Stat()
	if err != nil {
		return fileMeta{}, err
	}
	digest, err := fileHash(ctx, file, length)
	if err != nil {
		return fileMeta{}, err
	}
	if end, _, err := fileVersion(file); err != nil || end != version {
		return fileMeta{}, errSourceChanged
	}
	return fileMeta{Size: length, Version: shaHex([]byte(version)), SHA256: digest, Modified: info.ModTime().UTC()}, nil
}

func sourceQuery(ref sourceRef) url.Values {
	return url.Values{"share": {ref.Share}, "path": {ref.Path}}
}

func (n *node) sourceMeta(ctx context.Context, ref sourceRef, sourceIdentity string) (fileMeta, error) {
	if ref.Node == n.cfg.NodeID {
		return n.localMeta(ctx, ref)
	}
	if !hexDigest(sourceIdentity) {
		return fileMeta{}, errPeerIdentity
	}
	var meta fileMeta
	err := n.peerJSONPinned(ctx, ref.Node, "GET", "/peer/source/meta?"+sourceQuery(ref).Encode(), nil, &meta, sourceIdentity)
	if err == nil && (meta.Size < 0 || meta.Size > maxFileSize || !hexDigest(meta.Version) || !hexDigest(meta.SHA256) || meta.Modified.IsZero()) {
		err = errors.New("invalid source metadata")
	}
	return meta, err
}

func (n *node) localChunk(ref sourceRef, version string, offset int64) ([]byte, error) {
	file, err := n.openSource(ref)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	initial, length, err := fileVersion(file)
	if err != nil || shaHex([]byte(initial)) != version || offset < 0 || offset%chunkSize != 0 || offset >= length {
		return nil, errSourceChanged
	}
	buf := make([]byte, min(chunkSize, length-offset))
	if _, err := file.ReadAt(buf, offset); err != nil {
		return nil, err
	}
	if end, _, err := fileVersion(file); err != nil || initial != end {
		return nil, errSourceChanged
	}
	return buf, nil
}

func (n *node) sourceChunk(ctx context.Context, ref sourceRef, meta fileMeta, offset int64, sourceIdentity string) ([]byte, error) {
	if ref.Node == n.cfg.NodeID {
		return n.localChunk(ref, meta.Version, offset)
	}
	if !hexDigest(sourceIdentity) {
		return nil, errPeerIdentity
	}
	q := sourceQuery(ref)
	q.Set("offset", strconv.FormatInt(offset, 10))
	q.Set("version", meta.Version)
	var r *http.Response
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		r, err = n.requestPinned(ctx, ref.Node, "GET", "/peer/source/chunk?"+q.Encode(), nil, nil, sourceIdentity)
		if err == nil {
			break
		}
		// Chunk reads are idempotent. If one advertised internal path is
		// temporarily unreachable, use the next path once. Never apply this
		// fallback to mutations or to a completed HTTP response.
		if attempt == 0 && n.transferParallelism(ref.Node) > 1 {
			continue
		}
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode == http.StatusServiceUnavailable {
		if n.transferParallelism(ref.Node) > 1 {
			fallback, fallbackErr := n.requestPinned(ctx, ref.Node, "GET", "/peer/source/chunk?"+q.Encode(), nil, nil, sourceIdentity)
			if fallbackErr == nil {
				r.Body.Close()
				r = fallback
				defer r.Body.Close()
			}
		}
		if r.StatusCode == http.StatusServiceUnavailable {
			return nil, errPeerUnavailable
		}
	}
	want := min(chunkSize, meta.Size-offset)
	if r.StatusCode != 200 || r.ContentLength != want {
		return nil, fmt.Errorf("source chunk unavailable (HTTP %d)", r.StatusCode)
	}
	buf := make([]byte, want)
	if _, err := io.ReadFull(r.Body, buf); err != nil {
		return nil, connectionError(ctx, err)
	}
	if r.Header.Get("X-Chunk-SHA256") != shaHex(buf) {
		return nil, errors.New("source chunk SHA-256 mismatch")
	}
	return buf, nil
}

func (n *node) serveSourceMeta(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	meta, err := n.localMeta(r.Context(), sourceRef{Share: q.Get("share"), Path: q.Get("path")})
	if err != nil {
		fail(w, http.StatusConflict, "원본에 접근할 수 없거나 원본이 변경됐습니다.")
		return
	}
	sendJSON(w, http.StatusOK, meta)
}

func (n *node) serveSourceChunk(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, err := strconv.ParseInt(q.Get("offset"), 10, 64)
	if err != nil || !hexDigest(q.Get("version")) {
		fail(w, http.StatusBadRequest, "잘못된 청크 요청입니다.")
		return
	}
	chunk, err := n.localChunk(sourceRef{Share: q.Get("share"), Path: q.Get("path")}, q.Get("version"), offset)
	if err != nil {
		fail(w, http.StatusConflict, "원본 청크를 읽을 수 없습니다.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
	w.Header().Set("X-Chunk-SHA256", shaHex(chunk))
	_, _ = w.Write(chunk)
}

// Each checkpoint row is the digest of one contiguous, already synced chunk.
func committedBytes(ctx context.Context, checkpoint, stage *os.File, size int64) (int64, error) {
	index, err := checkpoint.Stat()
	if err != nil {
		return 0, err
	}
	maximum := (size + chunkSize - 1) / chunkSize
	if index.Size()%sha256.Size != 0 || index.Size()/sha256.Size > maximum {
		return 0, errors.New("invalid transfer checkpoint")
	}
	var offset int64
	buffer := make([]byte, chunkSize)
	var expected [sha256.Size]byte
	for pos := int64(0); pos < index.Size(); pos += sha256.Size {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		length := min(chunkSize, size-offset)
		if _, err := checkpoint.ReadAt(expected[:], pos); err != nil {
			return 0, err
		}
		if _, err := stage.ReadAt(buffer[:length], offset); err != nil || sha256.Sum256(buffer[:length]) != expected {
			return 0, errors.New("committed destination chunk is missing or damaged")
		}
		offset += length
	}
	return offset, nil
}

func persistChunk(stage, checkpoint *os.File, data []byte, offset int64) error {
	return persistChunks(stage, checkpoint, [][]byte{data}, offset)
}

// persistChunks commits a fetched contiguous batch without syncing once per
// chunk. The stage is synced before checkpoint hashes are written, so a crash
// between those two syncs can only leave extra stage bytes that the old
// checkpoint will ignore on resume; it can never make an uncommitted hash
// describe non-durable data.
func persistChunks(stage, checkpoint *os.File, chunks [][]byte, offset int64) error {
	if len(chunks) == 0 || offset < 0 || offset%chunkSize != 0 {
		return errors.New("invalid transfer chunk batch")
	}
	current := offset
	for _, data := range chunks {
		if len(data) == 0 || int64(len(data)) > chunkSize {
			return errors.New("invalid transfer chunk length")
		}
		if _, err := stage.WriteAt(data, current); err != nil {
			return err
		}
		current += int64(len(data))
	}
	if err := stage.Sync(); err != nil {
		return err
	}
	current = offset
	for _, data := range chunks {
		hash := sha256.Sum256(data)
		if _, err := checkpoint.WriteAt(hash[:], current/chunkSize*sha256.Size); err != nil {
			return err
		}
		current += int64(len(data))
	}
	return checkpoint.Sync()
}
