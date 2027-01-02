package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type jobSpec struct {
	ID                     string    `json:"id"`
	Source                 sourceRef `json:"source"`
	Target                 string    `json:"target_node"`
	Share                  string    `json:"target_share"`
	Folder                 string    `json:"target_path,omitempty"`
	Name                   string    `json:"name"`
	Directory              bool      `json:"directory,omitempty"`
	Upload                 bool      `json:"upload,omitempty"`
	MaxBytesPerSecond      int64     `json:"max_bytes_per_second,omitempty"`
	ExpectedSourceIdentity string    `json:"expected_source_identity,omitempty"`
}

func (spec jobSpec) folder() string {
	if spec.Folder == "" {
		return "."
	}
	return spec.Folder
}

func (spec jobSpec) destination() string { return path.Join(spec.folder(), spec.Name) }

type job struct {
	Spec             jobSpec      `json:"spec"`
	State            string       `json:"state"`
	Reason           string       `json:"reason,omitempty"`
	Meta             fileMeta     `json:"source_meta"`
	Done             int64        `json:"bytes"`
	Rate             float64      `json:"bytes_per_second"`
	ResumedAt        int64        `json:"resumed_at"`
	Updated          time.Time    `json:"updated"`
	TargetIdentity   string       `json:"target_identity,omitempty"`
	RetryCount       int          `json:"retry_count,omitempty"`
	NextRetry        time.Time    `json:"next_retry,omitzero"`
	SourceIdentity   string       `json:"source_identity,omitempty"`
	Tree             *treeSummary `json:"tree,omitempty"`
	UploadReady      bool         `json:"upload_ready,omitempty"`
	ReceiverIdentity string       `json:"receiver_identity,omitempty"`
	ReceivedSHA256   string       `json:"received_sha256,omitempty"`
}

type jobStore struct {
	uploadMu      sync.Mutex
	node          *node
	dir           string
	lock          *os.File
	db            *sql.DB
	mu            sync.Mutex
	items         map[string]job
	active        string
	cancel        context.CancelFunc
	worker        sync.WaitGroup
	closed        bool
	persistMu     sync.Mutex
	persistFailed atomic.Bool
}

func openJobStore(n *node) (*jobStore, error) {
	dir := n.cfg.StateDir
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("create a private state directory before starting")
	}
	df, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	private := privateWriterDir(df) && privateMode(info)
	df.Close()
	if !private {
		return nil, errors.New("state directory must be private to the service")
	}
	lock, err := lockState(filepath.Join(dir, ".ntm-lock"))
	if err != nil {
		return nil, err
	}
	s := &jobStore{node: n, dir: dir, lock: lock, items: make(map[string]job)}
	s.db, err = openJobDatabase(dir)
	if err != nil {
		s.close()
		return nil, err
	}
	if n.auth != nil {
		if err := n.auth.loadCredentials(s.db); err != nil {
			s.close()
			return nil, err
		}
	}
	// Restore trusted peers before recovering jobs or checking completed staging aliases.
	if err := n.loadPeerRegistrations(s.db); err != nil {
		s.close()
		return nil, err
	}
	if err := n.loadApprovedShares(s.db); err != nil {
		s.close()
		return nil, err
	}
	if err := s.load(); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *jobStore) load() error {
	if err := s.importLegacy(); err != nil {
		return err
	}
	rows, err := s.db.Query("SELECT id, record FROM jobs ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		item, err := s.decodeSaved(id, []byte(raw))
		if err != nil {
			return err
		}
		switch item.State {
		case "running", "queued", "reconnecting", "receiving":
			item.State, item.Reason = "paused", "서비스가 다시 시작됐습니다. 이어받기를 선택하세요."
		case "paused", "failed", "complete":
		default:
			return errors.New("invalid saved job state")
		}
		item.Rate = 0
		item.NextRetry = time.Time{}
		s.items[id] = item
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	// Validate the full database before any finished-job staging cleanup.
	for id, item := range s.items {
		if item.State == "complete" && !item.Spec.Directory && s.validSpec(item.Spec) {
			target := s.node.getExport(item.Spec.Share)
			if _, err := target.root.Lstat(stageName(id)); err == nil {
				if err := target.cleanupCompleted(item); err != nil {
					item.Reason = "완료 파일의 내부 임시 이름을 확인하세요."
				}
			}
		}
		s.items[id] = item
	}
	return nil
}

func (s *jobStore) close() {
	s.quiesce()
	s.worker.Wait()
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if s.db != nil {
		s.db.Close()
	}
	s.lock.Close()
}

func (s *jobStore) validSpec(spec jobSpec) bool {
	ref := spec.Source
	e := s.node.getExport(spec.Share)
	return savedSpec(spec, s.node.cfg.NodeID) && e != nil && e.cfg.Writable &&
		(spec.Upload || ref.Node == s.node.cfg.NodeID || s.node.hasPeer(ref.Node))
}

func savedSpec(spec jobSpec, nodeID string) bool {
	base := hexDigest(spec.ID) && spec.Target == nodeID && ident.MatchString(spec.Share) && validName(spec.Name) && validPath(spec.folder()) && validPath(spec.destination()) && validCopyRate(spec.MaxBytesPerSecond)
	if spec.Upload {
		return base && !spec.Directory && spec.Source == (sourceRef{}) && spec.MaxBytesPerSecond == 0 && spec.ExpectedSourceIdentity == ""
	}
	return base && ident.MatchString(spec.Source.Node) && ident.MatchString(spec.Source.Share) && validPath(spec.Source.Path) && spec.Source.Path != "." && (spec.ExpectedSourceIdentity == "" || hexDigest(spec.ExpectedSourceIdentity))
}

func syncPath(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return syncDirectory(dir)
}

var errJobPersistence = errors.New("작업 기록 저장 결과가 불확실해 추가 전송을 중지했습니다. 부분 파일과 상태 DB를 보존하고 재시작 전에 상태를 확인하세요.")

// closed is protected by mu; persistence failure is also checked by the worker
// while it is outside that lock. A transient recovery never clears this latch.
func (s *jobStore) unavailableLocked() bool { return s.closed || s.persistFailed.Load() }

func (s *jobStore) haltLocked() {
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *jobStore) save(item job) error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if s.persistFailed.Load() {
		return errJobPersistence
	}
	record, err := json.Marshal(item)
	if err != nil {
		s.persistFailed.Store(true)
		return errJobPersistence
	}
	_, err = s.db.Exec("INSERT INTO jobs(id, record) VALUES(?, ?) ON CONFLICT(id) DO UPDATE SET record=excluded.record",
		item.Spec.ID, string(record))
	if err != nil {
		s.persistFailed.Store(true)
		return errJobPersistence
	}
	return nil
}

func (s *jobStore) submit(spec jobSpec) (job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.persistFailed.Load() {
		return job{}, errJobPersistence
	}
	if s.closed || spec.Upload || !s.validSpec(spec) {
		return job{}, errors.New("invalid transfer or destination export is read-only")
	}
	if found, ok := s.items[spec.ID]; ok {
		if found.Spec != spec {
			return job{}, errors.New("job identifier is already assigned")
		}
		return found, nil
	}
	// Capture and check the requested source before any staging/state writes.
	sourceIdentity := s.node.uploadTargetIdentity(spec.Source.Node)
	if sourceIdentity == "" || spec.ExpectedSourceIdentity != "" && spec.ExpectedSourceIdentity != sourceIdentity {
		return job{}, errPeerIdentity
	}
	target := s.node.getExport(spec.Share)
	destination, targetIdentity, err := target.targetDirectory(spec.folder(), "")
	if err != nil {
		return job{}, err
	}
	destination.Close()
	if _, err := target.root.Lstat(spec.destination()); !os.IsNotExist(err) {
		if err == nil {
			return job{}, errConflict
		}
		return job{}, err
	}
	pending, err := os.MkdirTemp(s.dir, ".new-job-")
	if err != nil {
		return job{}, err
	}
	item := job{Spec: spec, State: "queued", Updated: time.Now(), TargetIdentity: targetIdentity}
	if spec.Source.Node != s.node.cfg.NodeID {
		item.SourceIdentity = sourceIdentity
		if item.SourceIdentity == "" {
			return job{}, errors.New("원본 서버 등록을 확인하세요.")
		}
	}
	if err := os.Rename(pending, filepath.Join(s.dir, spec.ID)); err != nil {
		return job{}, err
	}
	if err := syncPath(s.dir); err != nil {
		return job{}, err
	}
	if err := s.save(item); err != nil {
		s.haltLocked()
		return job{}, err
	}
	s.items[spec.ID] = item
	if s.active == "" {
		if err := s.startLocked(spec.ID); err != nil {
			return job{}, err
		}
	}
	return s.items[spec.ID], nil
}

func (s *jobStore) startLocked(id string) error {
	if s.persistFailed.Load() {
		return errJobPersistence
	}
	item, ok := s.items[id]
	if !ok || item.Spec.Upload || item.State == "complete" || s.closed || !s.validSpec(item.Spec) {
		return errors.New("job cannot be resumed")
	}
	if !s.node.matchesExpectedNode(item.Spec.Source.Node, item.Spec.ExpectedSourceIdentity) {
		return errPeerIdentity
	}
	if item.Spec.Source.Node != s.node.cfg.NodeID && (item.SourceIdentity == "" || item.SourceIdentity != s.node.sourceIdentity(item.Spec.Source.Node)) {
		return errors.New("원본 서버 등록이 바뀌었거나 이전 작업에 등록 정보가 없습니다. 새 복사 작업을 만드세요.")
	}
	if s.active != "" {
		return errors.New("a copy is already running on this node")
	}
	item.State, item.Reason, item.Rate, item.Updated = "running", "", 0, time.Now()
	item.RetryCount, item.NextRetry = 0, time.Time{}
	if err := s.save(item); err != nil {
		s.haltLocked()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.items[id], s.active, s.cancel = item, id, cancel
	s.worker.Add(1)
	go s.run(ctx, item)
	return nil
}

func (s *jobStore) command(id, action string) (job, error) {
	s.mu.Lock()
	item, ok := s.items[id]
	if ok && item.Spec.Upload {
		s.mu.Unlock()
		return s.uploadCommand(id, action)
	}
	defer s.mu.Unlock()
	if s.persistFailed.Load() {
		return job{}, errJobPersistence
	}
	if !ok || s.closed {
		return job{}, errors.New("job does not exist")
	}
	switch action {
	case "resume":
		if err := s.startLocked(id); err != nil {
			return job{}, err
		}
		item = s.items[id]
	case "pause":
		if s.active == id {
			s.cancel()
		} else if item.State == "queued" {
			item.State, item.Rate, item.Updated = "paused", 0, time.Now()
			if err := s.save(item); err != nil {
				s.haltLocked()
				return job{}, err
			}
			s.items[id] = item
		}
	default:
		return job{}, errors.New("invalid job action")
	}
	return item, nil
}

func (s *jobStore) list() []job {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]job, 0, min(len(s.items), 100))
	for _, item := range s.items {
		// A blocked read must not keep advertising the last measured speed.
		if time.Since(item.Updated) > 3*time.Second {
			item.Rate = 0
		}
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Updated.After(result[j].Updated) })
	return result[:min(100, len(result))]
}

// Queued items retain their registration timestamp until they start.
func (s *jobStore) nextQueuedLocked() string {
	var selected string
	for id, candidate := range s.items {
		if candidate.State != "queued" || candidate.Spec.Upload {
			continue
		}
		if selected == "" || candidate.Updated.Before(s.items[selected].Updated) ||
			candidate.Updated.Equal(s.items[selected].Updated) && id < selected {
			selected = id
		}
	}
	return selected
}

func (s *jobStore) advanceQueueLocked() {
	for !s.unavailableLocked() && s.active == "" {
		id := s.nextQueuedLocked()
		if id == "" {
			return
		}
		if err := s.startLocked(id); err != nil {
			item := s.items[id]
			item.State, item.Reason, item.Rate, item.Updated = "failed", publicJobError(err), 0, time.Now()
			if s.save(item) != nil {
				s.closed = true
				return
			}
			s.items[id] = item
			continue
		}
		return
	}
}

func (s *jobStore) publishStatus(item job, persist bool) error {
	if s.persistFailed.Load() {
		return errJobPersistence
	}
	item.Updated = time.Now()
	if persist {
		if err := s.save(item); err != nil {
			s.quiesce()
			return err
		}
	}
	s.mu.Lock()
	s.items[item.Spec.ID] = item
	s.mu.Unlock()
	return nil
}

func (s *jobStore) run(ctx context.Context, item job) {
	defer s.worker.Done()
	ctx = withCopyPacer(ctx, item.Spec.MaxBytesPerSecond)
	err := reconnectTransfer(ctx, &item, s.copy, func(item job) error { return s.publishStatus(item, true) },
		[]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second})
	switch {
	case err == nil:
		item.State, item.Reason = "complete", ""
	case ctx.Err() != nil:
		item.State, item.Reason = "paused", "검증된 위치에서 이어받을 수 있습니다."
	default:
		item.State, item.Reason = "failed", publicJobError(err)
	}
	item.Rate, item.Updated = 0, time.Now()
	item.NextRetry = time.Time{}
	saveFailed := s.save(item) != nil
	if saveFailed {
		item.State, item.Reason = "failed", "작업 상태를 저장하지 못했습니다. 대상 파일과 상태를 확인하세요."
	} else if item.State == "complete" && !item.Spec.Directory {
		if err := s.node.getExport(item.Spec.Share).cleanupCompleted(item); err != nil {
			item.Reason = "검증은 완료됐습니다. 내부 임시 이름이 남아 있을 수 있습니다."
		}
	}
	s.mu.Lock()
	if saveFailed {
		s.closed = true
	}
	s.items[item.Spec.ID] = item
	s.cancel()
	s.cancel, s.active = nil, ""
	s.advanceQueueLocked()
	s.mu.Unlock()
}

func publicJobError(err error) string {
	if errors.Is(err, errSourceChanged) {
		return "전송 중 원본이 변경됐습니다. 부분 파일은 보존했습니다. 변경된 원본은 새 복사 작업으로 보내세요."
	}
	if errors.Is(err, errPeerIdentity) {
		return "서버 인증 또는 등록 정보가 달라졌습니다. 연결을 확인한 뒤 새 작업을 만드세요."
	}
	// Filesystem errors can include paths outside the administrator-visible namespace.
	var pathErr *os.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
		return "파일 작업에 실패했습니다. 권한, 저장 공간, 파일 시스템을 확인하세요."
	}
	return err.Error()
}

func (s *jobStore) copy(ctx context.Context, item *job) error {
	ctx = withCopyPacer(ctx, item.Spec.MaxBytesPerSecond)
	if item.Spec.Directory {
		return s.copyTree(ctx, item)
	}
	return s.copyFile(ctx, item, "", s.publishStatus)
}

// The chunk log remains the recovery authority. Persist occasional progress
// snapshots so an unclean restart can show a recent value without scanning the
// staged file at startup or committing a SQLite transaction for each chunk.
const copyProgressSaveInterval = 2 * time.Second

// A peer with multiple advertised origins can serve independent chunks over
// separate TCP connections. Use four in-flight chunks per advertised path so
// each NIC can have several requests outstanding (SMB multichannel also
// pipelines requests). Keep the fan-out bounded so a large file does not turn
// a peer with many advertised paths into an unbounded request pool. A single
// path also uses a small bounded fan-out to keep the connection busy while
// the peer reads and hashes other ranges.
func (n *node) transferParallelism(peer string) int {
	if peer == n.cfg.NodeID {
		return 1
	}
	n.peerMu.RLock()
	paths := len(n.peerOrigins[peer])
	n.peerMu.RUnlock()
	if paths < 1 {
		return 1
	}
	// Keep enough budget for the smallest useful range batch before selecting
	// the path fan-out. The actual range size is derived after this choice and
	// is divided across the selected requests.
	const minimumRangeChunks = 4
	budgetRequests := int(n.cfg.transferBufferBytes() / (minimumRangeChunks * chunkSize))
	if budgetRequests < 1 {
		budgetRequests = 1
	}
	return min(paths*4, min(8, budgetRequests))
}

func (n *node) hasMultipleOrigins(peer string) bool {
	n.peerMu.RLock()
	defer n.peerMu.RUnlock()
	return len(n.peerOrigins[peer]) > 1
}

// rangeBatchChunks chooses a wire read size for the current peer. A large
// file can use up to 1 GiB per range, while a small configured RAM budget or
// more parallel paths proportionally reduces each range. The result is always
// at least one durable checkpoint and the sum of all in-flight ranges is at
// most the configured transfer buffer (apart from ordinary allocator overhead).
func (n *node) rangeBatchChunks(peer string, totalBytes int64) int {
	parallel := n.transferParallelism(peer)
	if parallel < 1 {
		parallel = 1
	}
	budgetChunks := int(n.cfg.transferBufferBytes() / chunkSize)
	if budgetChunks < parallel {
		return 1
	}
	fileChunks := (totalBytes + chunkSize - 1) / chunkSize
	// Aim for roughly four rounds over the file. Small files therefore keep
	// the old 4 MiB durable boundary, while multi-gigabyte files grow toward
	// the 1 GiB wire-read ceiling instead of issuing thousands of tiny reads.
	target := (fileChunks + int64(parallel*4) - 1) / int64(parallel*4)
	target = max(4, target)
	return int(min(int64(maxRangeChunks), min(target, int64(max(1, budgetChunks/parallel)))))
}

type fetchedRange struct {
	index  int
	chunks [][]byte
	err    error
}

func (s *jobStore) fetchChunks(ctx context.Context, ref sourceRef, meta fileMeta, sourceIdentity string, offset int64, count, batch int) ([][]byte, error) {
	if batch < 1 || batch > maxRangeChunks {
		return nil, errors.New("invalid range batch size")
	}
	rangeCount := (count + batch - 1) / batch
	results := make(chan fetchedRange, rangeCount)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for index := 0; index < count; index += batch {
		index, chunkOffset := index, offset+int64(index)*chunkSize
		parts := min(batch, count-index)
		go func() {
			chunks, err := s.node.sourceRange(ctx, ref, meta, chunkOffset, parts, sourceIdentity)
			if errors.Is(err, errRangeUnsupported) {
				chunks = make([][]byte, parts)
				for part := range parts {
					chunks[part], err = s.node.sourceChunk(ctx, ref, meta, chunkOffset+int64(part)*chunkSize, sourceIdentity)
					if err != nil {
						break
					}
				}
			}
			results <- fetchedRange{index: index, chunks: chunks, err: err}
		}()
	}
	chunks := make([][]byte, count)
	var firstErr error
	for range rangeCount {
		result := <-results
		if result.err != nil {
			if firstErr == nil {
				firstErr = result.err
				cancel()
			}
			continue
		}
		if firstErr != nil {
			continue
		}
		for part, data := range result.chunks {
			index := result.index + part
			want := min(chunkSize, meta.Size-(offset+int64(index)*chunkSize))
			if int64(len(data)) != want {
				firstErr = errors.New("source returned unexpected chunk length")
				cancel()
				break
			}
			chunks[index] = data
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return chunks, nil
}

func (s *jobStore) copyFile(ctx context.Context, item *job, expectedVersion string, report func(job, bool) error) error {
	ctx = withCopyPacer(ctx, item.Spec.MaxBytesPerSecond)
	// A retry must calculate its own receiver digest. Never reuse a prior
	// attempt's value or manufacture one from the source manifest.
	item.ReceivedSHA256 = ""
	target := s.node.getExport(item.Spec.Share)
	if item.TargetIdentity == "" && item.Spec.folder() != "." {
		return errors.New("destination folder identity is missing")
	}
	destination, identity, err := target.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return err
	}
	defer destination.Close()
	item.TargetIdentity = identity
	if item.Meta.Version != "" {
		stage, dir, err := target.openStage(item.Spec.ID)
		if err != nil {
			return err
		}
		already, err := target.targetExists(stage, item.Spec.destination())
		if already && err == nil {
			checkpoint, openErr := os.Open(filepath.Join(s.dir, item.Spec.ID, "chunks"))
			if openErr != nil {
				stage.Close()
				dir.Close()
				return openErr
			}
			offset, verifyErr := committedBytes(ctx, checkpoint, stage, item.Meta.Size)
			checkpoint.Close()
			digest, hashErr := fileHash(ctx, stage, item.Meta.Size)
			metadataErr := verifyModificationTime(stage, item.Meta.Modified)
			stage.Close()
			dir.Close()
			if verifyErr != nil || hashErr != nil || metadataErr != nil || offset != item.Meta.Size || digest != item.Meta.SHA256 {
				return errors.New("published destination recovery verification failed")
			}
			item.Done = offset
			current, _, err := target.targetDirectory(item.Spec.folder(), item.TargetIdentity)
			if err != nil {
				return err
			}
			current.Close()
			if err := syncDirectory(destination); err != nil {
				return err
			}
			item.ReceivedSHA256 = digest
			return nil
		}
		stage.Close()
		dir.Close()
		if err != nil {
			return err
		}
	}
	ref := item.Spec.Source
	if !s.node.matchesExpectedNode(ref.Node, item.Spec.ExpectedSourceIdentity) {
		return errPeerIdentity
	}
	if ref.Node != s.node.cfg.NodeID && (item.SourceIdentity == "" || item.SourceIdentity != s.node.sourceIdentity(ref.Node)) {
		return errors.New("원본 서버 등록이 바뀌었습니다. 새 복사 작업을 만드세요.")
	}
	meta, err := s.node.sourceMeta(ctx, ref, item.SourceIdentity)
	if err != nil {
		return err
	}
	if expectedVersion != "" && meta.Version != expectedVersion {
		return errSourceChanged
	}
	if item.Meta.Version != "" && !matchesResumeMeta(item.Meta, meta) {
		return errSourceChanged
	}
	item.Meta = meta
	if err := report(*item, true); err != nil {
		return err
	}
	jobDir := filepath.Join(s.dir, item.Spec.ID)
	checkpoint, err := os.OpenFile(filepath.Join(jobDir, "chunks"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer checkpoint.Close()
	if err := syncPath(jobDir); err != nil {
		return err
	}
	stage, dir, err := target.openStage(item.Spec.ID)
	if err != nil {
		return err
	}
	defer stage.Close()
	defer dir.Close()
	if err := syncDirectory(dir); err != nil {
		return err
	}
	offset, err := committedBytes(ctx, checkpoint, stage, meta.Size)
	if err != nil {
		return err
	}
	item.Done, item.ResumedAt = offset, offset
	if err := report(*item, false); err != nil {
		return err
	}
	already, err := target.targetExists(stage, item.Spec.destination())
	if err != nil {
		return err
	}
	if already && offset != meta.Size {
		return errors.New("destination already published with incomplete checkpoint")
	}
	if !already {
		if err := stage.Truncate(offset); err != nil {
			return err
		}
	}
	start := time.Now()
	lastProgressSave := start
	rateStart, rateOffset := start, offset
	for offset < meta.Size {
		if err := ctx.Err(); err != nil {
			return err
		}
		parallel := s.node.transferParallelism(ref.Node)
		remaining := meta.Size - offset
		batch := s.node.rangeBatchChunks(ref.Node, remaining)
		// A rate-limited job intentionally keeps a small durable boundary so a
		// pause or shutdown can observe progress before a large wire read
		// finishes. Unrestricted jobs use the size-scaled range above.
		if item.Spec.MaxBytesPerSecond > 0 {
			batch = 1
		}
		count := int(min(int64(parallel*batch), (remaining+chunkSize-1)/chunkSize))
		for index := 0; index < count; index++ {
			if err := waitCopyPayload(ctx, min(chunkSize, remaining-int64(index)*chunkSize)); err != nil {
				return err
			}
		}
		chunks, err := s.fetchChunks(ctx, ref, meta, item.SourceIdentity, offset, count, batch)
		if err != nil {
			return err
		}
		if err := persistChunks(stage, checkpoint, chunks, offset); err != nil {
			return err
		}
		for _, data := range chunks {
			offset += int64(len(data))
			now := time.Now()
			item.Done = offset
			if now.Sub(rateStart) >= time.Second {
				item.Rate = float64(offset-rateOffset) / now.Sub(rateStart).Seconds()
				rateStart, rateOffset = now, offset
			}
			persist := now.Sub(lastProgressSave) >= copyProgressSaveInterval
			if err := report(*item, persist); err != nil {
				return err
			}
			if persist {
				lastProgressSave = time.Now()
			}
		}
	}
	if err := stage.Sync(); err != nil {
		return err
	}
	receivedDigest, err := fileHash(ctx, stage, meta.Size)
	if err != nil {
		return err
	}
	// Persist the receiver's independently calculated value with the final
	// status, including a mismatch failure. Publication still requires equality.
	item.ReceivedSHA256 = receivedDigest
	if receivedDigest != meta.SHA256 {
		return errors.New("complete destination SHA-256 mismatch")
	}
	fresh, err := s.node.sourceMeta(ctx, ref, item.SourceIdentity)
	if err != nil {
		return err
	}
	if fresh != meta {
		return errSourceChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	check, _, err := target.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return err
	}
	check.Close()
	if !already {
		if err := preserveModificationTime(stage, meta.Modified); err != nil {
			return err
		}
		if err := target.linkStage(destination, stage, item.Spec.ID, item.Spec.destination()); err != nil {
			return err
		}
	}
	linked, err := target.targetExists(stage, item.Spec.destination())
	if err != nil || !linked {
		return errors.New("published destination identity does not match the verified file; inspect before retrying")
	}
	// Retain the private alias until a durable completion record is available.
	// A restart before completion can compare the existing final inode to the staging inode.
	if err := syncDirectory(destination); err != nil {
		return fmt.Errorf("destination exists but directory sync failed: %w", err)
	}
	check, _, err = target.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return errors.New("destination folder changed after publication; inspect the saved job before retrying")
	}
	check.Close()
	return nil
}

type jobAction struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

func (n *node) jobRoutes(admin, peer func(string, http.HandlerFunc)) {
	n.copyBatchRoutes(admin, peer)
	admin("POST /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		var input copyRequest
		if !readJSON(w, r, &input) {
			return
		}
		spec := input.jobSpec
		if spec.ID != "" {
			fail(w, 400, "작업 ID는 서버에서 발급합니다.")
			return
		}
		targetPin := r.Header.Get("X-NTM-Target-Identity")
		if targetPin != "" && (!hexDigest(targetPin) || targetPin != n.uploadTargetIdentity(spec.Target)) {
			fail(w, 409, "대상 서버의 등록 정보가 바뀌었습니다. 복사 대상을 다시 확인하세요.")
			return
		}
		var err error
		if input.RequestKey != "" {
			if !hexDigest(input.RequestKey) || !hexDigest(targetPin) || !hexDigest(spec.ExpectedSourceIdentity) {
				fail(w, 400, "같은 복사 요청 확인에는 요청 키와 원본·대상 서버 식별자가 필요합니다.")
				return
			}
			spec.ID = copyRequestID(targetPin, input.RequestKey)
		} else {
			spec.ID, err = newID()
			if err != nil {
				fail(w, 500, "작업을 생성할 수 없습니다.")
				return
			}
		}
		if spec.Name == "" {
			spec.Name = path.Base(spec.Source.Path)
		}
		var item job
		if spec.Target == n.cfg.NodeID {
			item, err = n.jobs.submit(spec)
		} else {
			if targetPin != "" {
				err = n.peerJSONPinned(r.Context(), spec.Target, "POST", "/peer/jobs", spec, &item, targetPin)
			} else {
				err = n.peerJSON(r.Context(), spec.Target, "POST", "/peer/jobs", spec, &item)
			}
		}
		if err != nil {
			status := http.StatusConflict
			var rejected *peerRejection
			if input.RequestKey != "" && spec.Target != n.cfg.NodeID && !errors.As(err, &rejected) && !errors.Is(err, errPeerIdentity) {
				// An authenticated rejection differs from a missing/invalid reply:
				// the latter may have registered the durable receiving-side job.
				status = http.StatusBadGateway
			}
			fail(w, status, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	})
	peer("POST /peer/jobs", func(w http.ResponseWriter, r *http.Request) {
		var spec jobSpec
		if !readJSON(w, r, &spec) {
			return
		}
		item, err := n.jobs.submit(spec)
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	})
	peer("GET /peer/jobs", func(w http.ResponseWriter, _ *http.Request) { sendJSON(w, 200, n.jobs.list()) })
	admin("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("node")
		pin := r.Header.Get("X-NTM-Target-Identity")
		if pin != "" && (!hexDigest(pin) || pin != n.uploadTargetIdentity(id)) {
			fail(w, 409, "서버 등록 정보가 바뀌었습니다. 작업 목록을 다시 확인하세요.")
			return
		}
		if id == n.cfg.NodeID {
			sendJSON(w, 200, n.jobs.list())
			return
		}
		var jobs []job
		var err error
		if pin != "" {
			err = n.peerJSONPinned(r.Context(), id, "GET", "/peer/jobs", nil, &jobs, pin)
		} else {
			err = n.peerJSON(r.Context(), id, "GET", "/peer/jobs", nil, &jobs)
		}
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		sendJSON(w, 200, jobs)
	})
	action := func(w http.ResponseWriter, r *http.Request, local bool) {
		var input jobAction
		if !readJSON(w, r, &input) {
			return
		}
		var item job
		var err error
		id := r.URL.Query().Get("node")
		pin := r.Header.Get("X-NTM-Target-Identity")
		if !local && (!hexDigest(pin) || pin != n.uploadTargetIdentity(id)) {
			fail(w, 409, "서버 등록 정보가 바뀌었습니다. 작업 목록을 다시 확인하세요.")
			return
		}
		if local || id == n.cfg.NodeID {
			item, err = n.jobs.command(input.ID, input.Action)
		} else {
			err = n.peerJSONPinned(r.Context(), id, "POST", "/peer/jobs/action", input, &item, pin)
		}
		if err != nil {
			fail(w, 409, publicJobError(err))
			return
		}
		sendJSON(w, 200, item)
	}
	admin("POST /api/jobs/action", func(w http.ResponseWriter, r *http.Request) { action(w, r, false) })
	peer("POST /peer/jobs/action", func(w http.ResponseWriter, r *http.Request) { action(w, r, true) })
	peer("GET /peer/source/meta", n.serveSourceMeta)
	peer("GET /peer/source/chunk", n.serveSourceChunk)
	peer("GET /peer/source/range", n.serveSourceRange)
	peer("GET /peer/source/tree", n.serveSourceTree)
}
