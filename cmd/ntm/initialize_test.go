package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func initializationFixture(t *testing.T) initialization {
	t.Helper()
	var root string
	if runtime.GOOS == "windows" {
		// This PC's shared TEMP ACL permits other principals to replace children.
		// Keep security-sensitive fixtures under the private user cache instead.
		base, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		root, err = os.MkdirTemp(base, "ntm-init-test-")
		if err != nil {
			t.Fatal(err)
		}
		relative, err := filepath.Rel(base, root)
		if err != nil || filepath.Base(relative) != relative || !strings.HasPrefix(relative, "ntm-init-test-") {
			t.Fatal("invalid fixture cleanup target")
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(root); err != nil {
				t.Error(err)
			}
		})
	} else {
		root = t.TempDir()
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source", "received"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return initialization{Directory: filepath.Join(root, "new-node"), NodeID: "init-a", Listen: "127.0.0.1:8443", Origin: "https://127.0.0.1:8443",
		Exports: []exportConfig{{ID: "source", Path: filepath.Join(root, "source")}, {ID: "received", Path: filepath.Join(root, "received"), Writable: true}}}
}

func TestInitializationCreatesUsableConfigWithoutTouchingExportsOrOverwriting(t *testing.T) {
	input := initializationFixture(t)
	password := []byte("synthetic initialization password 한글")
	sentinel := filepath.Join(input.Exports[0].Path, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("existing synthetic content"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := initializeNode(input, password)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID != input.NodeID || len(cfg.Peers) != 0 || cfg.StateDir != filepath.Join(input.Directory, "state") {
		t.Fatal("wrong generated configuration", cfg.NodeID)
	}
	if _, err := validatePeerIdentity(result.Identity, true); err != nil {
		t.Fatal(err)
	}
	before := make(map[string][]byte)
	for _, name := range []string{"node.json", "tls.pem", "tls.key", "admin.hash"} {
		content, err := os.ReadFile(filepath.Join(input.Directory, "config", name))
		if err != nil || bytes.Contains(content, password) {
			t.Fatal("invalid or sensitive output", name, err)
		}
		before[name] = content
	}
	auth, err := newAuth(strings.TrimSpace(string(before["admin.hash"])), input.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, status := auth.login(string(password)); status != 200 {
		t.Fatal("initialized password was not usable", status)
	}
	if _, err := initializeNode(input, password); err == nil {
		t.Fatal("existing node directory overwritten")
	}
	for name, previous := range before {
		current, err := os.ReadFile(filepath.Join(input.Directory, "config", name))
		if err != nil || !bytes.Equal(previous, current) {
			t.Fatal("existing initialization changed", name, err)
		}
	}
	for i, share := range input.Exports {
		entries, err := os.ReadDir(share.Path)
		if err != nil || (i == 0 && len(entries) != 1) || (i == 1 && len(entries) != 0) {
			t.Fatal("initializer changed export contents", share.ID, err)
		}
	}
	content, err := os.ReadFile(sentinel)
	if err != nil || string(content) != "existing synthetic content" {
		t.Fatal("existing content changed", err)
	}
	// Opening configuration and TLS is real, but serving and transfer are tested separately.
	n, err := openNode(cfg)
	if err != nil {
		t.Fatal("initialized node could not open", err)
	}
	n.close()
}

func TestInitializationRejectsOverlapAndWeakPasswordBeforeCreatingNode(t *testing.T) {
	input := initializationFixture(t)
	overlap := input
	overlap.Directory = filepath.Join(input.Exports[0].Path, "private")
	if _, err := initializeNode(overlap, []byte("synthetic strong password")); err == nil {
		t.Fatal("secrets allowed inside an export")
	}
	if _, err := os.Lstat(overlap.Directory); !os.IsNotExist(err) {
		t.Fatal("invalid setup created storage", err)
	}
	notDirectory := input
	notDirectory.Exports = append([]exportConfig(nil), input.Exports...)
	notDirectory.Exports[0].Path = filepath.Join(filepath.Dir(input.Directory), "regular-file")
	if err := os.WriteFile(notDirectory.Exports[0].Path, []byte("synthetic file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := initializeNode(notDirectory, []byte("synthetic strong password")); err == nil {
		t.Fatal("regular file accepted as a share")
	}
	if _, err := os.Lstat(input.Directory); !os.IsNotExist(err) {
		t.Fatal("invalid share created node storage", err)
	}
	if _, err := initializeNode(input, []byte("weak")); err == nil {
		t.Fatal("weak password accepted")
	}
	if _, err := os.Lstat(input.Directory); !os.IsNotExist(err) {
		t.Fatal("weak password created storage", err)
	}
	unclean := input
	unclean.Exports = append([]exportConfig(nil), input.Exports...)
	unclean.Exports[0].Path += string(os.PathSeparator) + "."
	if _, err := initializeNode(unclean, []byte("synthetic strong password")); err == nil {
		t.Fatal("noncanonical share path accepted")
	}
}

func TestInitializationUsesOneGiBTransferBufferByDefaultAndCapsAtFourGiB(t *testing.T) {
	input := initializationFixture(t)
	result, err := initializeNode(input, []byte("synthetic initialization password"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(result.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TransferBufferMiB != defaultTransferBufferMiB {
		t.Fatalf("default transfer buffer = %d MiB, want %d MiB", cfg.TransferBufferMiB, defaultTransferBufferMiB)
	}

	tooLarge := initializationFixture(t)
	tooLarge.TransferBufferMiB = maxTransferBufferMiB + 1
	if _, err := initializeNode(tooLarge, []byte("synthetic initialization password")); err == nil {
		t.Fatal("transfer buffer above 4 GiB was accepted")
	}

	maxed := initializationFixture(t)
	maxed.TransferBufferMiB = maxTransferBufferMiB
	maxResult, err := initializeNode(maxed, []byte("synthetic initialization password"))
	if err != nil {
		t.Fatal(err)
	}
	maxCfg, err := loadConfig(maxResult.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if maxCfg.TransferBufferMiB != maxTransferBufferMiB {
		t.Fatalf("maximum transfer buffer = %d MiB, want %d MiB", maxCfg.TransferBufferMiB, maxTransferBufferMiB)
	}
}

func TestIncompleteInitializationAndExclusiveFileCreation(t *testing.T) {
	input := initializationFixture(t)
	result, err := initializeNode(input, []byte("synthetic initialization password"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(filepath.Dir(result.ConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before, err := root.ReadFile("admin.hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeInitialFile(root, "admin.hash", []byte("replacement")); err == nil {
		t.Fatal("existing authentication file replaced")
	}
	after, err := root.ReadFile("admin.hash")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("existing hash changed", err)
	}
	if err := writeInitialFile(root, initializingMarker, []byte("synthetic interrupted setup\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(result.ConfigPath); err == nil || !strings.Contains(err.Error(), "initialization is incomplete") {
		t.Fatal("incomplete setup accepted", err)
	}
	alias := filepath.Join(filepath.Dir(input.Directory), "config-alias.json")
	if err := os.Link(result.ConfigPath, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(alias); err == nil {
		t.Fatal("hard-link alias bypassed incomplete initialization")
	}
}
