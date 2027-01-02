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

	fastsha256 "github.com/minio/sha256-simd"
)

const chunkSize int64 = 1 << 20

// Range reads coalesce durable 1 MiB checkpoints into one sequential source
// read. The checkpoint format stays at chunkSize. A single wire read may be as
// large as 1 GiB, but jobs derive the actual batch size from their configured
// RAM budget and number of paths so the total in-flight payload stays bounded.
const maxRangeChunks = 1024

// Largest integer exactly representable by browser JavaScript; not a storage quota.
const maxFileSize int64 = 1<<53 - 1

var errRangeUnsupported = errors.New("peer does not support range batches")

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
	// Large payloads benefit from SHA extensions even on CPUs without AVX.
	// Keep the standard implementation for small identity and protocol values.
	if len(data) >= 64<<10 {
		hash := fastsha256.Sum256(data)
		return hex.EncodeToString(hash[:])
	}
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
	hash := fastsha256.New()
	copied, err := io.CopyBuffer(hash, contextReader{ctx, io.NewSectionReader(file, 0, length)}, make([]byte, 1<<20))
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

// A version-only snapshot permits the receiver to overlap the independent
// source digest with range reads. It can never authorize publication.
func (n *node) localStat(ref sourceRef) (fileMeta, error) {
	file, err := n.openSource(ref)
	if err != nil {
		return fileMeta{}, err
	}
	defer file.Close()
	version, size, err := fileVersion(file)
	if err != nil || size < 0 || size > maxFileSize {
		return fileMeta{}, errSourceChanged
	}
	info, err := file.Stat()
	if err != nil {
		return fileMeta{}, err
	}
	return fileMeta{Size: size, Version: shaHex([]byte(version)), Modified: info.ModTime().UTC()}, nil
}

func (n *node) sourceStat(ctx context.Context, ref sourceRef, identity string) (fileMeta, error) {
	if ref.Node == n.cfg.NodeID {
		return n.localStat(ref)
	}
	if !hexDigest(identity) {
		return fileMeta{}, errPeerIdentity
	}
	q := sourceQuery(ref)
	q.Set("stat", "1")
	var meta fileMeta
	err := n.peerJSONPinned(ctx, ref.Node, "GET", "/peer/source/meta?"+q.Encode(), nil, &meta, identity)
	if err == nil && (meta.Size < 0 || meta.Size > maxFileSize || !hexDigest(meta.Version) ||
		(meta.SHA256 != "" && !hexDigest(meta.SHA256)) || meta.Modified.IsZero()) {
		err = errors.New("invalid source metadata")
	}
	return meta, err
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

// The initial metadata includes a full source SHA-256. At publication, check
// the same held-file version again without rereading the entire source. A
// range request validates identity, inode, size, mtime and ctime before and
// after the read. Old peers without range support use the full verification.
func (n *node) verifySourceVersion(ctx context.Context, ref sourceRef, meta fileMeta, sourceIdentity string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ref.Node == n.cfg.NodeID {
		file, err := n.openSource(ref)
		if err != nil {
			return err
		}
		defer file.Close()
		version, size, err := fileVersion(file)
		if err != nil || size != meta.Size || shaHex([]byte(version)) != meta.Version {
			return errSourceChanged
		}
		return nil
	}
	if meta.Size > 0 {
		offset := (meta.Size - 1) / chunkSize * chunkSize
		_, err := n.sourceRange(ctx, ref, meta, offset, 1, sourceIdentity)
		if !errors.Is(err, errRangeUnsupported) {
			return err
		}
	}
	fresh, err := n.sourceMeta(ctx, ref, sourceIdentity)
	if err != nil {
		return err
	}
	if fresh != meta {
		return errSourceChanged
	}
	return nil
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

func splitRange(data []byte, count int) ([][]byte, error) {
	if count < 1 || count > maxRangeChunks || len(data) <= (count-1)*int(chunkSize) || len(data) > count*int(chunkSize) {
		return nil, errors.New("invalid source range")
	}
	chunks := make([][]byte, count)
	for index := range chunks {
		start := index * int(chunkSize)
		end := min(len(data), start+int(chunkSize))
		if end <= start {
			return nil, errors.New("source range is shorter than requested")
		}
		chunks[index] = data[start:end]
	}
	return chunks, nil
}

func (n *node) localRange(ref sourceRef, version string, offset int64, count int) ([]byte, error) {
	file, err := n.openSource(ref)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	initial, length, err := fileVersion(file)
	if err != nil || shaHex([]byte(initial)) != version || offset < 0 || offset%chunkSize != 0 || count < 1 || count > maxRangeChunks || offset >= length {
		return nil, errSourceChanged
	}
	want := min(int64(count)*chunkSize, length-offset)
	data := make([]byte, want)
	if _, err := file.ReadAt(data, offset); err != nil && !(errors.Is(err, io.EOF) && int64(len(data)) == want) {
		return nil, err
	}
	if end, _, err := fileVersion(file); err != nil || initial != end {
		return nil, errSourceChanged
	}
	return data, nil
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
		if attempt == 0 && !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) && errors.Is(err, errPeerUnavailable) {
			continue
		}
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode == http.StatusServiceUnavailable {
		if !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) {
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

func (n *node) sourceRange(ctx context.Context, ref sourceRef, meta fileMeta, offset int64, count int, sourceIdentity string) ([][]byte, error) {
	return n.readRange(ctx, ref, meta, offset, count, sourceIdentity, nil, nil)
}

// When supplied, records receives the verified 1 MiB checkpoint hashes, in
// order. Its caller must discard both data and records on any error.
func (n *node) readRange(ctx context.Context, ref sourceRef, meta fileMeta, offset int64, count int, sourceIdentity string, records, buffer []byte) ([][]byte, error) {
	if count < 1 || count > maxRangeChunks || offset%chunkSize != 0 || offset < 0 || offset >= meta.Size ||
		(records != nil && (len(records) != count*sha256.Size || ref.Node == n.cfg.NodeID)) {
		return nil, errors.New("invalid source range request")
	}
	if ref.Node == n.cfg.NodeID {
		data, err := n.localRange(ref, meta.Version, offset, count)
		if err != nil {
			return nil, err
		}
		return splitRange(data, count)
	}
	if !hexDigest(sourceIdentity) {
		return nil, errPeerIdentity
	}
	q := sourceQuery(ref)
	q.Set("offset", strconv.FormatInt(offset, 10))
	q.Set("count", strconv.Itoa(count))
	q.Set("version", meta.Version)
	q.Set("stream", "1")
	if records != nil {
		q.Set("checksums", "chunks-v1")
	}
	for attempt := 0; attempt < 2; attempt++ {
		requestCtx := ctx
		if attempt > 0 {
			requestCtx = context.WithValue(ctx, rangeLaneKey{}, -1)
		}
		r, err := n.requestPinned(requestCtx, ref.Node, "GET", "/peer/source/range?"+q.Encode(), nil, nil, sourceIdentity)
		if err != nil {
			if attempt == 0 && !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) && errors.Is(err, errPeerUnavailable) {
				continue
			}
			return nil, err
		}
		if r.StatusCode == http.StatusServiceUnavailable {
			if r.Request != nil && r.Request.URL != nil {
				n.markOriginFailure(ref.Node, r.Request.URL.Scheme+"://"+r.Request.URL.Host)
			}
			r.Body.Close()
			if attempt == 0 && !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) {
				continue
			}
			return nil, errPeerUnavailable
		}
		if r.StatusCode == http.StatusNotFound {
			r.Body.Close()
			return nil, errRangeUnsupported
		}
		want := min(int64(count)*chunkSize, meta.Size-offset)
		stream := r.Header.Get("X-Range-Stream") == "1"
		if r.StatusCode != http.StatusOK ||
			(!stream && r.ContentLength != want) ||
			(stream && r.Header.Get("X-Range-Length") != strconv.FormatInt(want, 10)) {
			r.Body.Close()
			return nil, fmt.Errorf("source range unavailable (HTTP %d)", r.StatusCode)
		}
		data := buffer
		if data == nil {
			data = make([]byte, want)
		} else if int64(len(data)) != want {
			r.Body.Close()
			return nil, errors.New("invalid receive buffer size")
		}
		mode := r.Header.Get("X-Range-Checksums")
		if mode != "" && (mode != "chunks-v1" || !stream || records == nil) {
			r.Body.Close()
			return nil, errors.New("unsupported range checksum mode")
		}
		var readErr error
		if mode == "chunks-v1" {
			for i := 0; i < count; i++ {
				start := i * int(chunkSize)
				if start >= len(data) {
					r.Body.Close()
					return nil, errors.New("source range is shorter than requested")
				}
				part := data[start:min(start+int(chunkSize), len(data))]
				if _, readErr = io.ReadFull(r.Body, part); readErr != nil {
					break
				}
				sum := fastsha256.Sum256(part)
				copy(records[i*sha256.Size:], sum[:])
			}
		} else {
			_, readErr = io.ReadFull(r.Body, data)
		}
		if readErr != nil {
			r.Body.Close()
			err = connectionError(ctx, readErr)
			if attempt == 0 && !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) && errors.Is(err, errPeerUnavailable) {
				if r.Request != nil && r.Request.URL != nil {
					n.markOriginFailure(ref.Node, r.Request.URL.Scheme+"://"+r.Request.URL.Host)
				}
				continue
			}
			return nil, err
		}
		digest := r.Header.Get("X-Range-SHA256")
		if stream {
			// Reading through EOF populates HTTP trailers. Reject truncated,
			// overlong, or source-changed responses before using any bytes.
			var extra [1]byte
			extraBytes, endErr := r.Body.Read(extra[:])
			if extraBytes == 0 && endErr != nil && !errors.Is(endErr, io.EOF) {
				r.Body.Close()
				cause := connectionError(ctx, endErr)
				if attempt == 0 && !primaryRead(ctx) && n.hasMultipleOrigins(ref.Node) && errors.Is(cause, errPeerUnavailable) {
					if r.Request != nil && r.Request.URL != nil {
						n.markOriginFailure(ref.Node, r.Request.URL.Scheme+"://"+r.Request.URL.Host)
					}
					continue
				}
				return nil, cause
			}
			if extraBytes != 0 || !errors.Is(endErr, io.EOF) || r.Trailer.Get("X-Range-Valid") != "1" {
				r.Body.Close()
				return nil, errSourceChanged
			}
			digest = r.Trailer.Get("X-Range-SHA256")
		}
		r.Body.Close()
		if mode == "chunks-v1" {
			if r.Trailer.Get("X-Chunk-List-SHA256") != shaHex(records) {
				return nil, errors.New("source checkpoint list SHA-256 mismatch")
			}
		} else if digest != shaHex(data) {
			return nil, errors.New("source range SHA-256 mismatch")
		}
		chunks, err := splitRange(data, count)
		if err == nil && records != nil && mode == "" {
			hashChunks(chunks, records)
		}
		return chunks, err
	}
	return nil, errPeerUnavailable
}

func (n *node) serveSourceMeta(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("stat") == "1" {
		meta, err := n.localStat(sourceRef{Share: q.Get("share"), Path: q.Get("path")})
		if err != nil {
			fail(w, http.StatusConflict, "원본에 접근할 수 없거나 원본이 변경됐습니다.")
			return
		}
		sendJSON(w, http.StatusOK, meta)
		return
	}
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

func (n *node) serveSourceRange(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, offsetErr := strconv.ParseInt(q.Get("offset"), 10, 64)
	count, countErr := strconv.Atoi(q.Get("count"))
	if offsetErr != nil || countErr != nil || !hexDigest(q.Get("version")) || count < 1 || count > maxRangeChunks {
		fail(w, http.StatusBadRequest, "잘못된 범위 요청입니다.")
		return
	}
	if q.Get("stream") == "1" {
		n.serveStreamingRange(w, r, offset, count)
		return
	}
	data, err := n.localRange(sourceRef{Share: q.Get("share"), Path: q.Get("path")}, q.Get("version"), offset, count)
	if err != nil {
		fail(w, http.StatusConflict, "원본 범위를 읽을 수 없습니다.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Range-SHA256", shaHex(data))
	_, _ = w.Write(data)
}

// Stream a bounded, version-checked range without first allocating and hashing
// the entire range. A trailer is emitted only after the held file is checked
// again. Older peers continue to use the original header-based response.
func (n *node) serveStreamingRange(w http.ResponseWriter, r *http.Request, offset int64, count int) {
	q := r.URL.Query()
	file, err := n.openSource(sourceRef{Share: q.Get("share"), Path: q.Get("path")})
	if err != nil {
		fail(w, http.StatusConflict, "원본 범위를 읽을 수 없습니다.")
		return
	}
	defer file.Close()
	version, size, err := fileVersion(file)
	if err != nil || shaHex([]byte(version)) != q.Get("version") ||
		offset < 0 || offset%chunkSize != 0 || offset >= size {
		fail(w, http.StatusConflict, "원본이 변경됐습니다.")
		return
	}
	length := min(int64(count)*chunkSize, size-offset)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Range-Stream", "1")
	w.Header().Set("X-Range-Length", strconv.FormatInt(length, 10))
	w.Header().Add("Trailer", "X-Range-Valid")
	if q.Get("checksums") == "chunks-v1" {
		// A fixed-size trailer authenticates the ordered list of individual
		// chunk digests. The independent whole-file SHA-256 remains mandatory.
		w.Header().Set("X-Range-Checksums", "chunks-v1")
		w.Header().Add("Trailer", "X-Chunk-List-SHA256")
		records := make([]byte, 0, count*sha256.Size)
		buf := make([]byte, min(length, chunkSize))
		for pos := int64(0); pos < length; {
			part := buf[:min(chunkSize, length-pos)]
			if r.Context().Err() != nil {
				return
			}
			if _, err := file.ReadAt(part, offset+pos); err != nil {
				return
			}
			sum := fastsha256.Sum256(part)
			records = append(records, sum[:]...)
			if n, err := w.Write(part); err != nil || n != len(part) {
				return
			}
			pos += int64(len(part))
		}
		if end, _, err := fileVersion(file); err != nil || end != version {
			return
		}
		w.Header().Set("X-Chunk-List-SHA256", shaHex(records))
		w.Header().Set("X-Range-Valid", "1")
		return
	}
	w.Header().Add("Trailer", "X-Range-SHA256")
	hash := fastsha256.New()
	written, err := io.CopyBuffer(io.MultiWriter(w, hash),
		contextReader{r.Context(), io.NewSectionReader(file, offset, length)}, make([]byte, 1<<20))
	if err != nil || written != length {
		return
	}
	if end, _, err := fileVersion(file); err != nil || end != version {
		return
	}
	w.Header().Set("X-Range-SHA256", hex.EncodeToString(hash.Sum(nil)))
	w.Header().Set("X-Range-Valid", "1")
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
		if _, err := stage.ReadAt(buffer[:length], offset); err != nil || fastsha256.Sum256(buffer[:length]) != expected {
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
	return persistVerifiedChunks(stage, checkpoint, chunks, offset, nil)
}

func hashChunks(chunks [][]byte, hashes []byte) {
	for i, data := range chunks {
		sum := fastsha256.Sum256(data)
		copy(hashes[i*sha256.Size:], sum[:])
	}
}

func persistVerifiedChunks(stage, checkpoint *os.File, chunks [][]byte, offset int64, hashes []byte) error {
	if len(chunks) == 0 || offset < 0 || offset%chunkSize != 0 || (hashes != nil && len(hashes) != len(chunks)*sha256.Size) {
		return errors.New("invalid transfer chunk batch")
	}
	// Batch small writes and checkpoint records. The hashes remain one per
	// 1 MiB chunk, and no checkpoint is written before the stage is durable.
	if hashes == nil {
		hashes = make([]byte, len(chunks)*sha256.Size)
		hashChunks(chunks, hashes)
	}
	for i, data := range chunks {
		if len(data) == 0 || int64(len(data)) > chunkSize || i < len(chunks)-1 && int64(len(data)) != chunkSize {
			return errors.New("invalid transfer chunk length")
		}
	}

	checkpointOffset := offset / chunkSize * sha256.Size
	// splitRange returns adjacent views of a single allocation. Extend a
	// write only when the next view really starts inside that allocation.
	for i := 0; i < len(chunks); {
		data := chunks[i]
		i++
		for i < len(chunks) && len(data) < 8<<20 {
			next := chunks[i]
			end := len(data) + len(next)
			if end > cap(data) || &data[:end][len(data)] != &next[0] {
				break
			}
			data = data[:end]
			i++
		}
		if _, err := stage.WriteAt(data, offset); err != nil {
			return err
		}
		offset += int64(len(data))
	}

	if err := stage.Sync(); err != nil {
		return err
	}
	if _, err := checkpoint.WriteAt(hashes, checkpointOffset); err != nil {
		return err
	}
	return checkpoint.Sync()
}
