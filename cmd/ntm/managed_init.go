package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const managedMarker = ".ntm-managed-initializing"
const managedReceipt = ".ntm-managed.json"

// All paths are within one previously empty private application directory.
// No account, ACL, ownership, or existing export is modified.
func initializeManaged(rootPath, id, listen, origin string, password []byte) (initializationResult, error) {
	return initializeManagedWithBuffer(rootPath, id, listen, origin, defaultTransferBufferMiB, password)
}

func initializeManagedWithBuffer(rootPath, id, listen, origin string, transferBufferMiB int64, password []byte) (initializationResult, error) {
	input := initialization{Directory: filepath.Join(rootPath, "node"), NodeID: id, Listen: listen, Origin: origin, TransferBufferMiB: transferBufferMiB,
		Exports: []exportConfig{{ID: "fixtures", Path: filepath.Join(rootPath, "fixtures")},
			{ID: "received", Path: filepath.Join(rootPath, "received"), Writable: true}}}
	if !filepath.IsAbs(rootPath) || filepath.Clean(rootPath) != rootPath || filepath.Dir(rootPath) == rootPath {
		return initializationResult{}, errors.New("managed initialization requires an absolute private data directory")
	}
	if err := input.validateBasics(); err != nil {
		return initializationResult{}, err
	}
	if len(password) < 12 || len(password) > 1024 {
		return initializationResult{}, errors.New("password must be 12–1024 bytes")
	}
	resolved, err := realDirectory(rootPath)
	if err != nil || resolved != rootPath {
		return initializationResult{}, errors.New("managed data directory must exist without aliases")
	}
	if err := validateInitializationAncestors(rootPath); err != nil {
		return initializationResult{}, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return initializationResult{}, err
	}
	defer root.Close()
	fd, err := root.Open(".")
	if err != nil {
		return initializationResult{}, err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil || !privateWriterDir(fd) || !privateMode(info) {
		return initializationResult{}, errors.New("managed data directory must already be service-owned and private; ownership is never repaired")
	}
	entries, err := fd.Readdirnames(1)
	if len(entries) != 0 || err != nil && !errors.Is(err, io.EOF) {
		return initializationResult{}, errors.New("managed data directory is not empty or cannot be checked; existing data was preserved")
	}
	if err := writeInitialFile(root, managedMarker, []byte("NTM managed setup incomplete\n")); err != nil {
		return initializationResult{}, err
	}
	failed := func(err error) (initializationResult, error) {
		return initializationResult{}, fmt.Errorf("managed setup incomplete; preserve this data directory before recovery: %w", err)
	}
	if err := syncDirectory(fd); err != nil {
		return failed(err)
	}
	for _, name := range []string{"fixtures", "received"} {
		if err := root.Mkdir(name, 0700); err != nil {
			return failed(err)
		}
	}
	fixtures, err := root.OpenRoot("fixtures")
	if err != nil {
		return failed(err)
	}
	defer fixtures.Close()
	if err := writeInitialFile(fixtures, "hello-"+id+".txt", []byte("NAS Transfer Manager synthetic fixture for "+id+"\n")); err != nil {
		return failed(err)
	}
	fixturesFD, err := fixtures.Open(".")
	if err != nil {
		return failed(err)
	}
	if err := syncDirectory(fixturesFD); err != nil {
		fixturesFD.Close()
		return failed(err)
	}
	fixturesFD.Close()
	receivedFD, err := root.Open("received")
	if err != nil {
		return failed(err)
	}
	if err := syncDirectory(receivedFD); err != nil {
		receivedFD.Close()
		return failed(err)
	}
	receivedFD.Close()
	result, err := initializeNodePending(input, password, true)
	if err != nil {
		return failed(err)
	}
	// The ordinary configuration marker remains until this outer setup commits.
	config, err := root.OpenRoot("node/config")
	if err != nil {
		return failed(err)
	}
	defer config.Close()
	configFD, err := config.Open(".")
	if err != nil {
		return failed(err)
	}
	defer configFD.Close()
	current, err := os.Stat(rootPath)
	if err != nil || !os.SameFile(info, current) {
		return failed(errors.New("managed data path changed"))
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return failed(err)
	}
	if err := writeInitialFile(root, managedReceipt, append(raw, '\n')); err != nil {
		return failed(err)
	}
	if err := syncDirectory(fd); err != nil {
		return failed(err)
	}
	if err := root.Remove(managedMarker); err != nil {
		return failed(err)
	}
	if err := syncDirectory(fd); err != nil {
		return failed(err)
	}
	if err := config.Remove(initializingMarker); err != nil {
		return failed(err)
	}
	if err := syncDirectory(configFD); err != nil {
		return initializationResult{}, fmt.Errorf("managed configuration published but final durability is unconfirmed; inspect before starting: %w", err)
	}
	return result, nil
}
