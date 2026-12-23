package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

type uploadRequest struct {
	Node             string    `json:"target_node"`
	Share            string    `json:"target_share"`
	Folder           string    `json:"target_path"`
	Name             string    `json:"name"`
	Size             int64     `json:"size"`
	SHA256           string    `json:"sha256"`
	ReceiverIdentity string    `json:"receiver_identity"`
	Modified         time.Time `json:"modified_at,omitzero"`
}
type uploadFinish struct {
	Node             string `json:"target_node"`
	ID               string `json:"id"`
	ReceiverIdentity string `json:"receiver_identity"`
}

func uploadVersion(name string, size int64, digest string, modified time.Time) string {
	if !modified.IsZero() {
		return shaHex([]byte(fmt.Sprintf("ntm-upload-v2\n%s\n%d\n%s\n%s", name, size, digest, modified.UTC().Format(time.RFC3339Nano))))
	}
	return shaHex([]byte(fmt.Sprintf("ntm-upload-v1\n%s\n%d\n%s", name, size, digest)))
}

func validUploadTime(modified time.Time) bool {
	return modified.IsZero() || modified.UTC().Year() >= 1601 && modified.UTC().Year() <= 9999
}

func (s *jobStore) uploadItem(id string) (job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if s.persistFailed.Load() {
		return job{}, errJobPersistence
	}
	if s.closed || !ok || !item.Spec.Upload || !s.validSpec(item.Spec) || item.ReceiverIdentity != s.node.uploadTargetIdentity(s.node.cfg.NodeID) {
		return job{}, errors.New("upload or writable destination is unavailable")
	}
	return item, nil
}

func (s *jobStore) saveUpload(item *job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persistFailed.Load() {
		return errJobPersistence
	}
	if s.closed {
		return errors.New("service is stopping; preserve the upload")
	}
	item.Updated = time.Now()
	if err := s.save(*item); err != nil {
		s.haltLocked()
		return err
	}
	s.items[item.Spec.ID] = *item
	return nil
}

func (s *jobStore) uploadCommand(id, action string) (job, error) {
	if action != "pause" {
		return job{}, errors.New("같은 PC 파일을 선택하고 업로드를 눌러 검증 후 재개하세요.")
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	item, err := s.uploadItem(id)
	if err != nil {
		return job{}, err
	}
	if item.State != "complete" && item.State != "failed" {
		item.State, item.Rate = "paused", 0
		err = s.saveUpload(&item)
	}
	return item, err
}

func (s *jobStore) openUpload(item job) (*export, *os.File, *os.File, *os.File, error) {
	e := s.node.getExport(item.Spec.Share)
	if e == nil || !item.UploadReady {
		return nil, nil, nil, nil, errors.New("업로드 초기화 결과가 미확인입니다. 기존 부분 파일을 보존하세요.")
	}
	parent, _, err := e.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	parent.Close()
	stage, dir, err := e.openStageMode(item.Spec.ID, false)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	checkpoint, err := os.OpenFile(filepath.Join(s.dir, item.Spec.ID, "chunks"), os.O_RDWR, 0600)
	if err != nil {
		stage.Close()
		dir.Close()
		return nil, nil, nil, nil, errors.New("upload checkpoint is unavailable; preserve partial data")
	}
	info, statErr := checkpoint.Stat()
	links, linkErr := linkCount(checkpoint)
	if statErr != nil || linkErr != nil || !info.Mode().IsRegular() || links != 1 {
		checkpoint.Close()
		stage.Close()
		dir.Close()
		return nil, nil, nil, nil, errPath
	}
	return e, stage, dir, checkpoint, nil
}

func (s *jobStore) beginUpload(ctx context.Context, input uploadRequest) (job, error) {
	if !s.uploadMu.TryLock() {
		return job{}, errors.New("다른 업로드 요청을 처리 중입니다.")
	}
	defer s.uploadMu.Unlock()
	if input.Folder == "" {
		input.Folder = "."
	}
	input.Modified = input.Modified.UTC()
	if input.Node != s.node.cfg.NodeID || !ident.MatchString(input.Share) || !validPath(input.Folder) || !validName(input.Name) || input.Size < 0 || input.Size > maxFileSize || !hexDigest(input.SHA256) || !validUploadTime(input.Modified) || input.ReceiverIdentity != s.node.uploadTargetIdentity(s.node.cfg.NodeID) {
		return job{}, errPath
	}
	version := uploadVersion(input.Name, input.Size, input.SHA256, input.Modified)
	var existing *job
	s.mu.Lock()
	if s.persistFailed.Load() {
		s.mu.Unlock()
		return job{}, errJobPersistence
	}
	if s.closed {
		s.mu.Unlock()
		return job{}, errors.New("service is stopping")
	}
	for _, saved := range s.items {
		if !saved.Spec.Upload || saved.State == "complete" {
			continue
		}
		sameTarget := saved.Spec.Share == input.Share && saved.Spec.folder() == input.Folder && saved.Spec.Name == input.Name
		if sameTarget && saved.Meta.Size == input.Size && saved.Meta.SHA256 == input.SHA256 && !saved.Meta.Modified.IsZero() && !saved.Meta.Modified.Equal(input.Modified) {
			s.mu.Unlock()
			return job{}, errors.New("PC 파일의 수정 시각이 이전 업로드와 다릅니다. 부분 파일을 보존했습니다. 원래 파일을 선택하거나 다른 저장 이름을 사용하세요.")
		}
		legacy := saved.Meta.Modified.IsZero() && saved.Meta.Version == uploadVersion(input.Name, input.Size, input.SHA256, time.Time{})
		match := sameTarget && (saved.Meta.Version == version || legacy)
		if saved.State == "receiving" && !match {
			s.mu.Unlock()
			return job{}, errors.New("다른 PC 업로드를 중단한 뒤 시작하세요.")
		}
		if match {
			if existing != nil {
				s.mu.Unlock()
				return job{}, errors.New("중복된 업로드 기록을 확인하세요.")
			}
			value := saved
			existing = &value
		}
	}
	s.mu.Unlock()
	var item job
	if existing != nil {
		item = *existing
		if item.ReceiverIdentity != input.ReceiverIdentity {
			return job{}, errors.New("수신 서버 인증 정보가 바뀌었습니다. 이전 업로드를 확인하세요.")
		}
	} else {
		id, err := newID()
		if err != nil {
			return job{}, err
		}
		item = job{Spec: jobSpec{ID: id, Target: input.Node, Share: input.Share, Folder: input.Folder, Name: input.Name, Upload: true}, State: "paused", Meta: fileMeta{Version: version, Size: input.Size, SHA256: input.SHA256, Modified: input.Modified}, ReceiverIdentity: input.ReceiverIdentity}
		if !s.validSpec(item.Spec) {
			return job{}, errPath
		}
		e := s.node.getExport(input.Share)
		parent, identity, err := e.targetDirectory(input.Folder, "")
		if err != nil {
			return job{}, err
		}
		parent.Close()
		item.TargetIdentity = identity
		if _, err := e.root.Lstat(item.Spec.destination()); !os.IsNotExist(err) {
			return job{}, errConflict
		}
		if err := os.Mkdir(filepath.Join(s.dir, id), 0700); err != nil {
			return job{}, err
		}
		if err := syncPath(s.dir); err != nil {
			return job{}, err
		}
		// Persist the initialization intent before creating any staging objects.
		if err := s.saveUpload(&item); err != nil {
			return job{}, err
		}
		if _, err := e.root.Lstat(stageName(id)); !os.IsNotExist(err) {
			return job{}, errConflict
		}
		stage, dir, err := e.openStage(id)
		if err != nil {
			return job{}, err
		}
		checkpoint, err := os.OpenFile(filepath.Join(s.dir, id, "chunks"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			stage.Close()
			dir.Close()
			return job{}, err
		}
		err = errors.Join(stage.Sync(), checkpoint.Sync(), syncDirectory(dir), syncPath(filepath.Join(s.dir, id)))
		checkpoint.Close()
		stage.Close()
		dir.Close()
		if err != nil {
			return job{}, err
		}
		item.UploadReady = true
		if err := s.saveUpload(&item); err != nil {
			return job{}, err
		}
	}
	e, stage, dir, checkpoint, err := s.openUpload(item)
	if err != nil {
		return job{}, err
	}
	defer stage.Close()
	defer dir.Close()
	defer checkpoint.Close()
	offset, err := committedBytes(ctx, checkpoint, stage, item.Meta.Size)
	if err != nil {
		return job{}, err
	}
	already, err := e.targetExists(stage, item.Spec.destination())
	if err != nil {
		return job{}, err
	}
	if already && offset != item.Meta.Size {
		return job{}, errors.New("published upload has an incomplete checkpoint")
	}
	if item.Meta.Modified.IsZero() && !input.Modified.IsZero() {
		// A legacy prefix may be upgraded only after its committed chunks were
		// independently rehashed. A published inode is verified, never repaired.
		if already {
			if err := verifyModificationTime(stage, input.Modified); err != nil {
				return job{}, err
			}
		}
		item.Meta.Modified, item.Meta.Version = input.Modified, version
	}
	if !already {
		if err := stage.Truncate(offset); err != nil {
			return job{}, err
		}
		if err := stage.Sync(); err != nil {
			return job{}, err
		}
	}
	item.Done, item.ResumedAt, item.State, item.Reason, item.Rate = offset, offset, "receiving", "", 0
	item.ReceivedSHA256 = ""
	if err := s.saveUpload(&item); err != nil {
		return job{}, err
	}
	return item, nil
}

func (s *jobStore) receiveUploadChunk(ctx context.Context, id string, offset int64, digest string, data []byte) (job, error) {
	if !s.uploadMu.TryLock() {
		return job{}, errors.New("다른 업로드 요청을 처리 중입니다.")
	}
	defer s.uploadMu.Unlock()
	item, err := s.uploadItem(id)
	if err != nil {
		return job{}, err
	}
	if item.State != "receiving" || offset < 0 || offset >= item.Meta.Size || offset%chunkSize != 0 || !hexDigest(digest) || shaHex(data) != digest || int64(len(data)) != min(chunkSize, item.Meta.Size-offset) {
		return job{}, errors.New("upload chunk position, length or SHA-256 mismatch")
	}
	if err := ctx.Err(); err != nil {
		return job{}, err
	}
	e, stage, dir, checkpoint, err := s.openUpload(item)
	if err != nil {
		return job{}, err
	}
	defer stage.Close()
	defer dir.Close()
	defer checkpoint.Close()
	if _, err := e.targetExists(stage, item.Spec.destination()); err != nil {
		return job{}, err
	}
	info, err := checkpoint.Stat()
	if err != nil || info.Size() != ((item.Done+chunkSize-1)/chunkSize)*sha256.Size {
		return job{}, errors.New("업로드 위치를 다시 검증하려면 같은 파일을 선택해 재개하세요.")
	}
	if offset < item.Done {
		var expected [sha256.Size]byte
		if _, err := checkpoint.ReadAt(expected[:], offset/chunkSize*sha256.Size); err != nil || fmt.Sprintf("%x", expected) != digest {
			return job{}, errors.New("duplicate upload chunk does not match the checkpoint")
		}
		actual := make([]byte, len(data))
		if _, err := stage.ReadAt(actual, offset); err != nil || shaHex(actual) != digest {
			return job{}, errors.New("committed upload chunk is damaged")
		}
		return item, nil
	}
	if offset != item.Done {
		return job{}, errors.New("upload chunk is out of order")
	}
	if err := persistChunk(stage, checkpoint, data, offset); err != nil {
		return job{}, err
	}
	item.Done += int64(len(data))
	// Include the interval since the previous committed chunk: measuring only
	// persistChunk reports disk speed and omits receiving data from the PC.
	item.Rate = float64(len(data)) / max(time.Since(item.Updated).Seconds(), 0.001)
	if err := s.saveUpload(&item); err != nil {
		return job{}, err
	}
	return item, nil
}

func (s *jobStore) finishUpload(ctx context.Context, id string) (job, error) {
	if !s.uploadMu.TryLock() {
		return job{}, errors.New("다른 업로드 요청을 처리 중입니다.")
	}
	defer s.uploadMu.Unlock()
	item, err := s.uploadItem(id)
	if err != nil {
		return job{}, err
	}
	if item.State == "complete" {
		return item, nil
	}
	if item.State != "receiving" {
		return job{}, errors.New("업로드를 재개한 뒤 완료를 확인하세요.")
	}
	e, stage, dir, checkpoint, err := s.openUpload(item)
	if err != nil {
		return job{}, err
	}
	defer stage.Close()
	defer dir.Close()
	defer checkpoint.Close()
	offset, err := committedBytes(ctx, checkpoint, stage, item.Meta.Size)
	if err != nil || offset != item.Meta.Size {
		return job{}, errors.New("upload has missing or damaged chunks")
	}
	digest, err := fileHash(ctx, stage, item.Meta.Size)
	if err != nil {
		return job{}, err
	}
	item.ReceivedSHA256 = digest
	if digest != item.Meta.SHA256 {
		item.State, item.Rate, item.Reason = "failed", 0, "전체 업로드 SHA-256이 일치하지 않습니다. 부분 데이터를 보존했습니다."
		if err := s.saveUpload(&item); err != nil {
			return job{}, err
		}
		return job{}, errors.New(item.Reason)
	}
	parent, _, err := e.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return job{}, err
	}
	defer parent.Close()
	if err := ctx.Err(); err != nil {
		return job{}, err
	}
	already, err := e.targetExists(stage, item.Spec.destination())
	if err != nil {
		return job{}, err
	}
	if already {
		if err := verifyModificationTime(stage, item.Meta.Modified); err != nil {
			return job{}, err
		}
	} else {
		if !item.Meta.Modified.IsZero() {
			if err := preserveModificationTime(stage, item.Meta.Modified); err != nil {
				return job{}, err
			}
		}
		if err := e.linkStage(parent, stage, id, item.Spec.destination()); err != nil {
			return job{}, err
		}
	}
	linked, err := e.targetExists(stage, item.Spec.destination())
	if err != nil || !linked {
		return job{}, errors.New("upload publication is unconfirmed; preserve the target")
	}
	if err := syncDirectory(parent); err != nil {
		return job{}, err
	}
	check, _, err := e.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return job{}, err
	}
	check.Close()
	item.State, item.Done, item.Rate, item.Reason = "complete", item.Meta.Size, 0, ""
	if err := s.saveUpload(&item); err != nil {
		return job{}, err
	}
	if err := e.cleanupCompleted(item); err != nil {
		item.Reason = "업로드는 검증됐습니다. 내부 임시 이름을 확인하세요."
	}
	return item, nil
}

func (n *node) uploadRoutes(admin, peer func(string, http.HandlerFunc)) {
	admin("GET /api/uploads/target", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("node")
		identity := n.uploadTargetIdentity(id)
		if !ident.MatchString(id) || identity == "" {
			fail(w, 409, "현재 대상 서버의 등록 정보를 확인하세요.")
			return
		}
		sendJSON(w, 200, map[string]string{"node": id, "receiver_identity": identity})
	})
	begin := func(w http.ResponseWriter, r *http.Request, local bool) {
		var input uploadRequest
		if !readJSON(w, r, &input) {
			return
		}
		if local && input.Node != n.cfg.NodeID || !ident.MatchString(input.Node) || !hexDigest(input.ReceiverIdentity) || input.ReceiverIdentity != n.uploadTargetIdentity(input.Node) {
			fail(w, 400, "대상 서버를 확인하세요.")
			return
		}
		var item job
		var err error
		if input.Node == n.cfg.NodeID {
			item, err = n.jobs.beginUpload(r.Context(), input)
		} else {
			err = n.peerJSONPinned(r.Context(), input.Node, "POST", "/peer/uploads/begin", input, &item, input.ReceiverIdentity)
		}
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	}
	finish := func(w http.ResponseWriter, r *http.Request, local bool) {
		var input uploadFinish
		if !readJSON(w, r, &input) {
			return
		}
		if !hexDigest(input.ID) || !ident.MatchString(input.Node) || local && input.Node != n.cfg.NodeID || input.ReceiverIdentity != n.uploadTargetIdentity(input.Node) {
			fail(w, 400, "업로드 작업을 확인하세요.")
			return
		}
		var item job
		var err error
		if input.Node == n.cfg.NodeID {
			item, err = n.jobs.finishUpload(r.Context(), input.ID)
		} else {
			err = n.peerJSONPinned(r.Context(), input.Node, "POST", "/peer/uploads/finish", input, &item, input.ReceiverIdentity)
		}
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	}
	chunk := func(w http.ResponseWriter, r *http.Request, local bool) {
		q := r.URL.Query()
		id, nodeID, digest := q.Get("id"), q.Get("node"), q.Get("sha256")
		receiverIdentity := q.Get("receiver")
		if local {
			nodeID = n.cfg.NodeID
		}
		offset, err := strconv.ParseInt(q.Get("offset"), 10, 64)
		typ, _, mimeErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mimeErr != nil || typ != "application/octet-stream" || offset < 0 || !hexDigest(id) || !hexDigest(digest) || !ident.MatchString(nodeID) || !hexDigest(receiverIdentity) || receiverIdentity != n.uploadTargetIdentity(nodeID) {
			fail(w, 400, "업로드 청크 요청을 확인하세요.")
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, chunkSize))
		if err != nil {
			fail(w, 413, "청크가 너무 크거나 완전하지 않습니다.")
			return
		}
		var item job
		if nodeID == n.cfg.NodeID {
			item, err = n.jobs.receiveUploadChunk(r.Context(), id, offset, digest, data)
		} else {
			response, requestErr := n.requestPinned(r.Context(), nodeID, "POST", "/peer/uploads/chunk?"+url.Values{"id": {id}, "offset": {strconv.FormatInt(offset, 10)}, "sha256": {digest}, "receiver": {receiverIdentity}}.Encode(), bytes.NewReader(data), nil, receiverIdentity)
			if requestErr != nil {
				err = requestErr
			} else {
				defer response.Body.Close()
				if response.StatusCode != 200 {
					err = errors.New("원격 청크 수신 결과를 확인할 수 없습니다. 같은 파일로 재개하세요.")
				} else {
					err = parseJSON(io.LimitReader(response.Body, 64<<10), &item)
				}
			}
		}
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	}
	admin("POST /api/uploads/begin", func(w http.ResponseWriter, r *http.Request) { begin(w, r, false) })
	peer("POST /peer/uploads/begin", func(w http.ResponseWriter, r *http.Request) { begin(w, r, true) })
	admin("POST /api/uploads/finish", func(w http.ResponseWriter, r *http.Request) { finish(w, r, false) })
	peer("POST /peer/uploads/finish", func(w http.ResponseWriter, r *http.Request) { finish(w, r, true) })
	admin("POST /api/uploads/chunk", func(w http.ResponseWriter, r *http.Request) { chunk(w, r, false) })
	peer("POST /peer/uploads/chunk", func(w http.ResponseWriter, r *http.Request) { chunk(w, r, true) })
}
