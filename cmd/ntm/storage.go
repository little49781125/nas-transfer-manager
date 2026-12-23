package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

var errPath = errors.New("path is outside the permitted file scope")
var errConflict = errors.New("a file already exists at the destination")
var errSourceChanged = errors.New("source changed during transfer")

func validPath(path string) bool {
	if len(path) > 4096 || !fs.ValidPath(path) {
		return false
	}
	if path == "." {
		return true
	}
	for _, part := range strings.Split(path, "/") {
		if !validName(part) {
			return false
		}
	}
	return true
}

func validName(name string) bool {
	for _, reserved := range []string{"@eaDir", "@tmp", "#recycle", "#snapshot"} {
		if strings.EqualFold(name, reserved) {
			return false
		}
	}
	if len(name) > 255 || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "/\\:") ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.HasPrefix(strings.ToLower(name), ".ntm-") {
		return false
	}
	return !strings.ContainsFunc(name, unicode.IsControl)
}

type export struct {
	cfg     exportConfig
	root    *os.Root
	dir     *os.File
	blocked map[string]bool
	revoked atomic.Bool
	mutationMu sync.Mutex
}

func (e *export) allowedFile(file *os.File) bool {
	if e.revoked.Load() {
		return false
	}
	if len(e.blocked) == 0 {
		return true
	}
	id, err := directoryIdentity(file)
	return err == nil && !e.blocked[id]
}

func (e *export) open(path string, dir bool) (*os.File, error) {
	if e.revoked.Load() {
		return nil, errPath
	}
	f, err := e.openRaw(path, dir)
	if err != nil {
		return nil, err
	}
	if !e.allowedFile(f) {
		f.Close()
		return nil, errPath
	}
	return f, nil
}

func newExport(cfg exportConfig) (*export, error) {
	info, err := os.Lstat(cfg.Path)
	if err != nil || !info.IsDir() {
		return nil, errPath
	}
	root, err := os.OpenRoot(cfg.Path)
	if err != nil {
		return nil, err
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	if actual, err := dir.Stat(); err != nil || !os.SameFile(info, actual) {
		dir.Close()
		root.Close()
		return nil, errPath
	}
	e := &export{cfg: cfg, root: root, dir: dir}
	if cfg.writerACL != nil {
		if cfg.ID != trialCopyID || !cfg.Writable || cfg.writerACL.checkRoot(dir) != nil {
			e.close()
			return nil, errPath
		}
	}
	if cfg.Writable {
		if err := e.initStage(); err != nil {
			e.close()
			return nil, err
		}
	}
	return e, nil
}

func (e *export) close() {
	e.dir.Close()
	e.root.Close()
}

const stageDir = ".ntm-stage"

func (e *export) initStage() error {
	if !e.privateWriterDirectory(e.dir) {
		return errors.New("writable export must be a service-owned private directory")
	}
	if err := e.root.Mkdir(stageDir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	stage, err := e.open(stageDir, true)
	if err != nil {
		return err
	}
	defer stage.Close()
	if !e.privateStageDirectory(stage) {
		return errors.New("staging directory must be private to the service")
	}
	return syncDirectory(e.dir)
}

type fileEntry struct {
	Name     string    `json:"name"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified_at,omitzero"`
}

type fileList struct {
	Entries        []fileEntry           `json:"entries"`
	Truncated      bool                  `json:"truncated"`
	Skipped        int                   `json:"skipped,omitempty"`
	NextCursor     string                `json:"next_cursor,omitempty"`
	ListingVersion string                `json:"listing_version,omitempty"`
	Destination    *destinationReadiness `json:"destination,omitempty"`
}

func (e *export) list(path string) (fileList, error) {
	return e.listContext(context.Background(), path, 2000)
}

func (e *export) listContext(ctx context.Context, path string, limit int) (fileList, error) {
	if !validPath(path) {
		return fileList{}, errPath
	}
	dir, err := e.open(path, true)
	if err != nil {
		return fileList{}, err
	}
	defer dir.Close()
	if limit < 1 || limit > 2000 {
		return fileList{}, errPath
	}
	rows, err := dir.ReadDir(limit + 1)
	if err != nil && err != io.EOF {
		return fileList{}, err
	}
	result := fileList{Entries: make([]fileEntry, 0, len(rows)), Truncated: len(rows) > limit}
	if result.Truncated {
		rows = rows[:limit]
	}
	return e.listRowsContext(ctx, path, rows, result)
}

// Reuse the same per-entry permission, link, mount and metadata checks for
// both bounded legacy listing and paged browsing. No file payload is read.
func (e *export) listRowsContext(ctx context.Context, path string, rows []os.DirEntry, result fileList) (fileList, error) {
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !validName(row.Name()) || !row.Type().IsRegular() && !row.IsDir() {
			result.Skipped++
			continue
		}
		if row.IsDir() {
			name := row.Name()
			if path != "." {
				name = path + "/" + name
			}
			child, openErr := e.open(name, true)
			if openErr != nil {
				result.Skipped++
				continue
			}
			child.Close()
			result.Entries = append(result.Entries, fileEntry{Name: row.Name(), Dir: true})
			continue
		}
		name := row.Name()
		if path != "." {
			name = path + "/" + name
		}
		file, err := e.readFile(name)
		if err != nil {
			result.Skipped++
			continue
		}
		info, err := file.Stat()
		file.Close()
		if err == nil {
			result.Entries = append(result.Entries, fileEntry{Name: row.Name(), Size: info.Size(), Modified: info.ModTime().UTC()})
		} else {
			result.Skipped++
		}
	}
	sort.Slice(result.Entries, func(i, j int) bool {
		first, second := result.Entries[i], result.Entries[j]
		if first.Dir != second.Dir {
			return first.Dir
		}
		return first.Name < second.Name
	})
	return result, nil
}

func (e *export) readFile(path string) (*os.File, error) {
	if !validPath(path) || path == "." {
		return nil, errPath
	}
	return e.open(path, false)
}

func stageName(id string) string { return stageDir + "/" + id + ".bin" }

func (e *export) openStage(id string) (*os.File, *os.File, error) {
	return e.openStageMode(id, true)
}

func (e *export) openStageMode(id string, create bool) (*os.File, *os.File, error) {
	if !e.cfg.Writable || !hexDigest(id) || !e.privateWriterDirectory(e.dir) {
		return nil, nil, errPath
	}
	dir, err := e.open(stageDir, true)
	if err != nil {
		return nil, nil, err
	}
	if !e.privateStageDirectory(dir) {
		dir.Close()
		return nil, nil, errPath
	}
	stage, err := e.openStageFile(dir, id, create)
	if err != nil {
		dir.Close()
		return nil, nil, err
	}
	return stage, dir, nil
}

func (e *export) targetExists(stage *os.File, name string) (bool, error) {
	links, err := linkCount(stage)
	if err != nil {
		return false, err
	}
	exists, same, err := e.finalMatches(stage, name)
	if err == nil && !exists && links == 1 {
		return false, nil
	}
	if err == nil && exists && same && links == 2 {
		return true, nil
	}
	return false, errConflict
}

func (e *export) removeStageAlias(id, name string) error {
	stage, dir, err := e.openStageMode(id, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	defer stage.Close()
	same, err := e.targetExists(stage, name)
	if err != nil || !same {
		return errConflict
	}
	if err := e.unlinkStage(dir, stage, id); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func (e *export) targetDirectory(path, expected string) (*os.File, string, error) {
	return e.targetDirectoryContext(context.Background(), path, expected)
}

func (e *export) targetDirectoryContext(ctx context.Context, path, expected string) (*os.File, string, error) {
	if !e.cfg.Writable || !validPath(path) {
		return nil, "", errPath
	}
	prefix := "."
	parts := []string{}
	if path != "." {
		parts = strings.Split(path, "/")
	}
	// Require every ancestor to remain service-owned and not writable by others.
	var target *os.File
	for i := 0; i <= len(parts); i++ {
		if err := ctx.Err(); err != nil {
			if target != nil {
				target.Close()
			}
			return nil, "", err
		}
		if i > 0 {
			prefix = strings.Join(parts[:i], "/")
		}
		dir, err := e.open(prefix, true)
		if target != nil {
			target.Close()
		}
		if err != nil {
			return nil, "", err
		}
		if !e.privateWriterDirectory(dir) {
			dir.Close()
			return nil, "", errPath
		}
		target = dir
	}
	identity, err := directoryIdentity(target)
	if err != nil || expected != "" && expected != identity {
		target.Close()
		return nil, "", errors.New("destination folder identity changed")
	}
	return target, identity, nil
}

func (e *export) cleanupCompleted(item job) error {
	dir, _, err := e.targetDirectory(item.Spec.folder(), item.TargetIdentity)
	if err != nil {
		return err
	}
	defer dir.Close()
	return e.removeStageAlias(item.Spec.ID, item.Spec.destination())
}

