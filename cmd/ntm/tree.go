package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const maxTreeEntries = 512
const maxTreeBytes int64 = 1<<53 - 1
const treePlanPrefix = "folder-plan/"

var errTreeEntries = errors.New("선택한 폴더 자체와 안의 파일·폴더를 합쳐 복사 한도인 512개 항목을 넘습니다. 더 작은 폴더를 선택하세요.")
var errTreeBytes = errors.New("폴더 크기를 안전하게 처리할 수 없습니다. 더 작은 폴더를 선택하세요.")

type treeDirectory struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}
type treeFile struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Size    int64  `json:"size"`
}
type treeManifest struct {
	Directories []treeDirectory `json:"directories"`
	Files       []treeFile      `json:"files"`
	Size        int64           `json:"size"`
}
type treeSummary struct {
	Files          int    `json:"files"`
	Verified       int    `json:"verified"`
	Directories    int    `json:"directories"`
	Current        string `json:"current,omitempty"`
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
}
type treeDirectoryState struct {
	Path      string `json:"path"`
	Identity  string `json:"identity,omitempty"`
	Attempted bool   `json:"attempted"`
}
type treeFileState struct {
	Job      job  `json:"job"`
	Complete bool `json:"complete"`
}
type treePlan struct {
	Spec        jobSpec              `json:"spec"`
	Manifest    treeManifest         `json:"manifest"`
	Directories []treeDirectoryState `json:"directories"`
	Files       []treeFileState      `json:"files"`
}

func insideTree(parent, child string) bool {
	return parent == "." || child == parent || strings.HasPrefix(child, parent+"/")
}
func manifestHash(manifest treeManifest) string { raw, _ := json.Marshal(manifest); return shaHex(raw) }

func validateTreeManifest(m treeManifest) error {
	if len(m.Directories)+len(m.Files) > maxTreeEntries {
		return errTreeEntries
	}
	if m.Size > maxTreeBytes {
		return errTreeBytes
	}
	if len(m.Directories) == 0 || m.Files == nil || m.Directories[0].Path != "." || m.Size < 0 {
		return errors.New("invalid folder manifest")
	}
	seen := make(map[string]bool)
	directories := make(map[string]bool)
	pathBytes := 0
	for i, d := range m.Directories {
		if !validPath(d.Path) || !hexDigest(d.Version) || seen[d.Path] || i > 0 && !seen[path.Dir(d.Path)] || strings.Count(d.Path, "/") > 31 {
			return errPath
		}
		seen[d.Path] = true
		directories[d.Path] = true
		pathBytes += len(d.Path)
	}
	var size int64
	for _, f := range m.Files {
		if !validPath(f.Path) || f.Path == "." || !hexDigest(f.Version) || f.Size < 0 || f.Size > maxFileSize || seen[f.Path] || !directories[path.Dir(f.Path)] {
			return errPath
		}
		seen[f.Path] = true
		pathBytes += len(f.Path)
		if f.Size > maxTreeBytes-size {
			return errTreeBytes
		}
		size += f.Size
	}
	if size != m.Size || pathBytes > 128<<10 {
		return errors.New("folder manifest exceeds limits or has inconsistent size")
	}
	return nil
}

func (n *node) localTree(ctx context.Context, ref sourceRef) (treeManifest, error) {
	e := n.getExport(ref.Share)
	if e == nil || !validPath(ref.Path) || ref.Path == "." {
		return treeManifest{}, errPath
	}
	m := treeManifest{Directories: []treeDirectory{}, Files: []treeFile{}}
	pending := []string{"."}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return treeManifest{}, err
		}
		rel := pending[0]
		pending = pending[1:]
		if strings.Count(rel, "/") > 31 {
			return treeManifest{}, errors.New("folder depth exceeds 32 levels")
		}
		full := path.Join(ref.Path, rel)
		if !validPath(full) {
			return treeManifest{}, errPath
		}
		dir, err := e.open(full, true)
		if err != nil {
			return treeManifest{}, err
		}
		version, err := directoryVersion(dir)
		dir.Close()
		if err != nil {
			return treeManifest{}, err
		}
		m.Directories = append(m.Directories, treeDirectory{rel, version})
		list, err := e.list(full)
		if err != nil {
			return treeManifest{}, err
		}
		if list.Truncated || list.Skipped != 0 {
			return treeManifest{}, errors.New("폴더에 목록 한도·읽기 제한·링크 등 지원하지 않는 항목이 있습니다. 원본은 변경하지 않았습니다.")
		}
		for _, entry := range list.Entries {
			child := path.Join(rel, entry.Name)
			if entry.Dir {
				pending = append(pending, child)
			} else {
				f, err := e.readFile(path.Join(ref.Path, child))
				if err != nil {
					return treeManifest{}, err
				}
				version, size, err := fileVersion(f)
				f.Close()
				if err != nil || size != entry.Size || size < 0 || size > maxFileSize {
					return treeManifest{}, errSourceChanged
				}
				m.Files = append(m.Files, treeFile{Path: child, Version: shaHex([]byte(version)), Size: size})
				if size > maxTreeBytes-m.Size {
					return treeManifest{}, errTreeBytes
				}
				m.Size += size
			}
			if len(m.Directories)+len(m.Files)+len(pending) > maxTreeEntries {
				return treeManifest{}, errTreeEntries
			}
			if m.Size > maxTreeBytes {
				return treeManifest{}, errTreeBytes
			}
		}
	}
	if err := validateTreeManifest(m); err != nil {
		return treeManifest{}, err
	}
	// Check every directory again after traversal, including the root.
	for _, d := range m.Directories {
		f, err := e.open(path.Join(ref.Path, d.Path), true)
		if err != nil {
			return treeManifest{}, err
		}
		version, err := directoryVersion(f)
		f.Close()
		if err != nil || version != d.Version {
			return treeManifest{}, errSourceChanged
		}
	}
	return m, nil
}

func (n *node) sourceTree(ctx context.Context, ref sourceRef, sourceIdentity string) (treeManifest, error) {
	if ref.Node == n.cfg.NodeID {
		return n.localTree(ctx, ref)
	}
	if !hexDigest(sourceIdentity) {
		return treeManifest{}, errPeerIdentity
	}
	var m treeManifest
	if err := n.peerJSONPinned(ctx, ref.Node, "GET", "/peer/source/tree?"+sourceQuery(ref).Encode(), nil, &m, sourceIdentity); err != nil {
		return m, err
	}
	return m, validateTreeManifest(m)
}

func (n *node) serveSourceTree(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30e9)
	defer cancel()
	m, err := n.localTree(ctx, sourceRef{Node: n.cfg.NodeID, Share: r.URL.Query().Get("share"), Path: r.URL.Query().Get("path")})
	if err != nil {
		fail(w, 403, publicJobError(err))
		return
	}
	sendJSON(w, 200, m)
}

func childTreeSpec(parent jobSpec, rel string) jobSpec {
	return jobSpec{ID: shaHex([]byte("ntm-tree-child-v1\n" + parent.ID + "\n" + rel)),
		Source: sourceRef{Node: parent.Source.Node, Share: parent.Source.Share, Path: path.Join(parent.Source.Path, rel)},
		Target: parent.Target, Share: parent.Share, Folder: path.Join(parent.destination(), path.Dir(rel)), Name: path.Base(rel),
		MaxBytesPerSecond: parent.MaxBytesPerSecond, ExpectedSourceIdentity: parent.ExpectedSourceIdentity}
}

func (s *jobStore) saveTreePlan(plan treePlan) error {
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) > 1<<20 {
		return errors.New("folder plan is too large")
	}
	_, err = s.db.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", treePlanPrefix+plan.Spec.ID, string(raw))
	return err
}

func validTreeSummary(summary *treeSummary) bool {
	return summary != nil && summary.Files >= 0 && summary.Files <= maxTreeEntries && summary.Verified >= 0 && summary.Verified <= summary.Files && summary.Directories > 0 && summary.Directories <= maxTreeEntries && summary.Files+summary.Directories <= maxTreeEntries &&
		(summary.Current == "" || validPath(summary.Current)) && (summary.ManifestSHA256 == "" || hexDigest(summary.ManifestSHA256))
}

func (s *jobStore) validateTreePlan(plan treePlan, parent job) error {
	if plan.Spec != parent.Spec || validateTreeManifest(plan.Manifest) != nil || len(plan.Directories) != len(plan.Manifest.Directories) || len(plan.Files) != len(plan.Manifest.Files) {
		return errors.New("invalid saved folder plan; preserve the state")
	}
	for i, d := range plan.Directories {
		if d.Path != plan.Manifest.Directories[i].Path || len(d.Identity) > 256 || d.Identity != "" && !d.Attempted {
			return errPath
		}
	}
	for i, f := range plan.Files {
		expected := plan.Manifest.Files[i]
		if f.Job.Spec != childTreeSpec(parent.Spec, expected.Path) || f.Job.Tree != nil || f.Job.SourceIdentity != parent.SourceIdentity || f.Job.Done < 0 || f.Job.Done > expected.Size || len(f.Job.TargetIdentity) > 256 ||
			f.Job.Meta.Version != "" && (f.Job.Meta.Version != expected.Version || f.Job.Meta.Size != expected.Size || !hexDigest(f.Job.Meta.SHA256)) ||
			f.Job.Meta.Version == "" && f.Job.Meta != (fileMeta{}) ||
			f.Complete && (f.Job.Meta.Version == "" || f.Job.Done != expected.Size || f.Job.TargetIdentity == "") ||
			!validReceivedChecksum(f.Job, f.Complete) {
			return errors.New("invalid saved folder child; preserve the state")
		}
	}
	return nil
}

func (s *jobStore) loadTreePlan(ctx context.Context, item *job) (treePlan, error) {
	var raw string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key=?", treePlanPrefix+item.Spec.ID).Scan(&raw)
	if err == nil {
		var plan treePlan
		if len(raw) > 1<<20 || parseJSON(bytes.NewBufferString(raw), &plan) != nil {
			return plan, errors.New("invalid saved folder plan; preserve the state")
		}
		return plan, s.validateTreePlan(plan, *item)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return treePlan{}, err
	}
	if item.Tree != nil {
		return treePlan{}, errors.New("saved folder plan is missing; preserve partial results")
	}
	if item.Spec.Source.Node == item.Spec.Target && item.Spec.Source.Share == item.Spec.Share && insideTree(item.Spec.Source.Path, item.Spec.destination()) {
		return treePlan{}, errors.New("원본 폴더 안으로 복사할 수 없습니다.")
	}
	manifest, err := s.node.sourceTree(ctx, item.Spec.Source, item.SourceIdentity)
	if err != nil {
		return treePlan{}, err
	}
	plan := treePlan{Spec: item.Spec, Manifest: manifest, Directories: []treeDirectoryState{}, Files: []treeFileState{}}
	for _, d := range manifest.Directories {
		if !validPath(path.Join(item.Spec.destination(), d.Path)) {
			return plan, errPath
		}
		plan.Directories = append(plan.Directories, treeDirectoryState{Path: d.Path})
	}
	for _, f := range manifest.Files {
		spec := childTreeSpec(item.Spec, f.Path)
		if !savedSpec(spec, item.Spec.Target) || !validPath(spec.destination()) {
			return plan, errPath
		}
		plan.Files = append(plan.Files, treeFileState{Job: job{Spec: spec, State: "paused", SourceIdentity: item.SourceIdentity}})
	}
	return plan, s.saveTreePlan(plan)
}

func (s *jobStore) copyTree(ctx context.Context, item *job) error {
	ctx = withCopyPacer(ctx, item.Spec.MaxBytesPerSecond)
	if !s.node.matchesExpectedNode(item.Spec.Source.Node, item.Spec.ExpectedSourceIdentity) {
		return errPeerIdentity
	}
	if item.Spec.Source.Node != s.node.cfg.NodeID && (item.SourceIdentity == "" || item.SourceIdentity != s.node.sourceIdentity(item.Spec.Source.Node)) {
		return errors.New("원본 서버 등록이 바뀌었습니다.")
	}
	plan, err := s.loadTreePlan(ctx, item)
	if err != nil {
		return err
	}
	target := s.node.getExport(item.Spec.Share)
	if target == nil || !target.cfg.Writable {
		return errPath
	}
	parent, _, err := target.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return err
	}
	parent.Close()
	item.Meta.Size = plan.Manifest.Size
	item.Tree = &treeSummary{Files: len(plan.Files), Directories: len(plan.Directories)}
	if err := s.publishStatus(*item, true); err != nil {
		return err
	}
	identities := map[string]string{}
	for i := range plan.Directories {
		if err := ctx.Err(); err != nil {
			return err
		}
		d := &plan.Directories[i]
		destination := path.Join(item.Spec.destination(), d.Path)
		if d.Identity == "" {
			if d.Attempted {
				return errors.New("폴더 생성 결과가 미확인입니다. 부분 결과를 보존하고 대상을 확인하세요.")
			}
			d.Attempted = true
			if err := s.saveTreePlan(plan); err != nil {
				return err
			}
			expectedParent := item.TargetIdentity
			if d.Path != "." {
				expectedParent = identities[path.Dir(d.Path)]
			}
			parent, _, err := target.targetDirectory(path.Dir(destination), expectedParent)
			if err != nil {
				return err
			}
			parent.Close()
			if _, err := target.createFolder(path.Dir(destination), path.Base(destination)); err != nil {
				return err
			}
			created, id, err := target.targetDirectory(destination, "")
			if err != nil {
				return err
			}
			created.Close()
			d.Identity = id
			if err := s.saveTreePlan(plan); err != nil {
				return err
			}
		}
		check, _, err := target.targetDirectory(destination, d.Identity)
		if err != nil {
			return err
		}
		check.Close()
		identities[d.Path] = d.Identity
	}
	var base int64
	verified := 0
	resumedCaptured := false
	rateStart := time.Now()
	var rateBytes int64
	for i := range plan.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		state := &plan.Files[i]
		file := plan.Manifest.Files[i]
		root, _, err := target.targetDirectory(item.Spec.destination(), identities["."])
		if err != nil {
			return err
		}
		root.Close()
		child := state.Job
		parentID := identities[path.Dir(file.Path)]
		if child.TargetIdentity != "" && child.TargetIdentity != parentID {
			return errPath
		}
		child.TargetIdentity = parentID
		if state.Complete {
			if err := s.verifyTreeChild(ctx, target, child); err != nil {
				return err
			}
			base += file.Size
			verified++
			continue
		}
		if err := os.Mkdir(filepath.Join(s.dir, child.Spec.ID), 0700); err != nil && !os.IsExist(err) {
			return err
		}
		if err := syncPath(s.dir); err != nil {
			return err
		}
		// The first two reports describe metadata and the verified checkpoint.
		// Neither represents bytes transferred during this run.
		checkpointRead := false
		var previousDone int64
		update := func(progress job, persist bool) error {
			plan.Files[i].Job = progress
			item.Done = base + progress.Done
			if !checkpointRead && !persist {
				checkpointRead, previousDone = true, progress.Done
			} else if checkpointRead && progress.Done >= previousDone {
				rateBytes += progress.Done - previousDone
				previousDone = progress.Done
				if now := time.Now(); now.Sub(rateStart) >= time.Second {
					item.Rate = float64(rateBytes) / now.Sub(rateStart).Seconds()
					rateStart, rateBytes = now, 0
				}
			}
			if !resumedCaptured && !persist {
				item.ResumedAt = base + progress.ResumedAt
				resumedCaptured = true
			}
			item.Tree = &treeSummary{Files: len(plan.Files), Verified: verified, Directories: len(plan.Directories), Current: file.Path}
			if persist {
				if err := s.saveTreePlan(plan); err != nil {
					return err
				}
			}
			return s.publishStatus(*item, persist)
		}
		if err := s.copyFile(ctx, &child, file.Version, update); err != nil {
			return err
		}
		child.Done = file.Size
		child.State = "complete"
		plan.Files[i] = treeFileState{Job: child, Complete: true}
		if err := s.saveTreePlan(plan); err != nil {
			return err
		}
		if err := s.verifyTreeChild(ctx, target, child); err != nil {
			return err
		}
		base += file.Size
		verified++
		item.Done = base
		item.Tree = &treeSummary{Files: len(plan.Files), Verified: verified, Directories: len(plan.Directories)}
		if err := s.publishStatus(*item, true); err != nil {
			return err
		}
	}
	// Detect source changes since the plan, including removed/added entries.
	current, err := s.node.sourceTree(ctx, item.Spec.Source, item.SourceIdentity)
	if err != nil {
		return err
	}
	if manifestHash(current) != manifestHash(plan.Manifest) {
		return errSourceChanged
	}
	for _, d := range plan.Directories {
		dir, _, err := target.targetDirectory(path.Join(item.Spec.destination(), d.Path), d.Identity)
		if err != nil {
			return err
		}
		dir.Close()
	}
	if !resumedCaptured {
		item.ResumedAt = base
	}
	item.Done = base
	item.Tree = &treeSummary{Files: len(plan.Files), Verified: verified, Directories: len(plan.Directories), ManifestSHA256: treeContentHash(plan)}
	return s.publishStatus(*item, true)
}

func (s *jobStore) verifyTreeChild(ctx context.Context, target *export, child job) error {
	dir, _, err := target.targetDirectory(child.Spec.folder(), child.TargetIdentity)
	if err != nil {
		return err
	}
	dir.Close()
	if _, err := target.root.Lstat(stageName(child.Spec.ID)); err == nil {
		if err := target.cleanupCompleted(child); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := target.readFile(child.Spec.destination())
	if err != nil {
		return err
	}
	defer f.Close()
	hash, err := fileHash(ctx, f, child.Meta.Size)
	if err != nil || hash != child.Meta.SHA256 {
		return errors.New("completed folder child SHA-256 mismatch; preserve partial results")
	}
	return verifyModificationTime(f, child.Meta.Modified)
}

func treeContentHash(plan treePlan) string {
	type contentFile struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	content := struct {
		Directories []string      `json:"directories"`
		Files       []contentFile `json:"files"`
	}{Directories: []string{}, Files: []contentFile{}}
	for _, d := range plan.Manifest.Directories {
		content.Directories = append(content.Directories, d.Path)
	}
	for i, f := range plan.Manifest.Files {
		content.Files = append(content.Files, contentFile{f.Path, f.Size, plan.Files[i].Job.Meta.SHA256})
	}
	raw, _ := json.Marshal(content)
	return shaHex(raw)
}
