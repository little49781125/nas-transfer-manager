// ntm-image packages a static Linux executable as a single-layer Docker archive.
// It never connects to Docker, a registry, SSH or a NAS.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const smokeTests = "^(TestPathsAndDestinationCollision|TestFolderCopyPreservesStructureAndVerifiesAllFiles|TestLocalDownloadUsesGuardedFileAndSingleRange)$"

type fileItem struct {
	name string
	mode int64
	data []byte
}
type imageConfig struct {
	Created      string `json:"created"`
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		User       string            `json:"User"`
		Env        []string          `json:"Env"`
		Entrypoint []string          `json:"Entrypoint"`
		Cmd        []string          `json:"Cmd"`
		WorkingDir string            `json:"WorkingDir"`
		Labels     map[string]string `json:"Labels"`
	} `json:"config"`
	RootFS struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
	History []struct {
		Created   string `json:"created"`
		CreatedBy string `json:"created_by"`
	} `json:"history"`
}
type receipt struct {
	Archive         string `json:"archive"`
	ArchiveSHA256   string `json:"archive_sha256"`
	ImageID         string `json:"image_id"`
	Tag             string `json:"tag"`
	BinarySHA256    string `json:"binary_sha256"`
	LayerDiffID     string `json:"layer_diff_id"`
	Bytes           int64  `json:"bytes"`
	Platform        string `json:"platform"`
	Kind            string `json:"kind"`
	RuntimeVerified bool   `json:"runtime_verified"`
}

func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func staticBinary(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 64<<20 {
		return nil, errors.New("expected a regular executable no larger than 64 MiB")
	}
	image, err := elf.NewFile(f)
	if err != nil {
		return nil, errors.New("expected a Linux ELF executable, not a Windows build")
	}
	if image.Class != elf.ELFCLASS64 || image.Data != elf.ELFDATA2LSB || image.Machine != elf.EM_X86_64 || image.Type != elf.ET_EXEC && image.Type != elf.ET_DYN {
		return nil, errors.New("expected a linux/amd64 ELF executable")
	}
	build, err := buildinfo.Read(f)
	if err != nil {
		return nil, errors.New("Go build metadata is required")
	}
	settings := make(map[string]string)
	for _, item := range build.Settings {
		settings[item.Key] = item.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != "amd64" || settings["CGO_ENABLED"] != "0" {
		return nil, errors.New("build must use GOOS=linux GOARCH=amd64 CGO_ENABLED=0")
	}
	for _, p := range image.Progs {
		if p.Type == elf.PT_INTERP {
			return nil, errors.New("dynamic ELF interpreter is not available in the scratch image")
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<20+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("executable changed while being read")
	}
	after, err := f.Stat()
	if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, errors.New("executable changed while being read")
	}
	return data, nil
}

func licenseFiles(root string) ([]fileItem, error) {
	var files []fileItem
	var bytes int64
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("license bundle must not contain symlinks")
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("invalid license bundle object")
		}
		bytes += info.Size()
		if bytes > 8<<20 || len(files) >= 256 {
			return errors.New("license bundle exceeds limits")
		}
		rel, err := filepath.Rel(root, name)
		if err != nil || !fs.ValidPath(filepath.ToSlash(rel)) {
			return errors.New("invalid license path")
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		files = append(files, fileItem{name: "licenses/" + filepath.ToSlash(rel), mode: 0444, data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("license bundle is required")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return files, nil
}

func writeFile(tw *tar.Writer, item fileItem) error {
	header := &tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(item.data)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	_, err := tw.Write(item.data)
	return err
}

func packageImage(binary, licenses, output, kind string) (receipt, error) {
	var result receipt
	if kind != "app" && kind != "smoke" {
		return result, errors.New("kind must be app or smoke")
	}
	data, err := staticBinary(binary)
	if err != nil {
		return result, err
	}
	items, err := licenseFiles(licenses)
	if err != nil {
		return result, err
	}
	binaryHash := digest(data)
	entrypoint := "/ntm"
	command := []string{"-config", "/config/node.json"}
	if kind == "smoke" {
		entrypoint = "/ntm.test"
		command = []string{"-test.run", smokeTests, "-test.count=1", "-test.timeout=12s", "-test.v"}
	}
	var layer bytes.Buffer
	lw := tar.NewWriter(&layer)
	if err := lw.WriteHeader(&tar.Header{Name: "tmp/", Mode: 01777, Typeflag: tar.TypeDir, ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}); err != nil {
		return result, err
	}
	if kind == "app" {
		if err := lw.WriteHeader(&tar.Header{Name: "data/", Mode: 0700, Uid: 61042, Gid: 61042, Typeflag: tar.TypeDir, ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}); err != nil {
			return result, err
		}
	}
	if err := writeFile(lw, fileItem{name: strings.TrimPrefix(entrypoint, "/"), mode: 0555, data: data}); err != nil {
		return result, err
	}
	for _, item := range items {
		if err := writeFile(lw, item); err != nil {
			return result, err
		}
	}
	if err := lw.Close(); err != nil {
		return result, err
	}
	layerHash := digest(layer.Bytes())
	created := "1970-01-01T00:00:00Z"
	config := imageConfig{Created: created, Architecture: "amd64", OS: "linux"}
	config.Config.User = "61042:61042"
	config.Config.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=96MiB", "TMPDIR=/tmp"}
	config.Config.Entrypoint = []string{entrypoint}
	config.Config.Cmd = command
	config.Config.WorkingDir = "/"
	config.Config.Labels = map[string]string{"org.ntm.package.kind": kind, "org.ntm.package.format": "scratch-v1", "org.ntm.binary.sha256": binaryHash}
	config.RootFS.Type = "layers"
	config.RootFS.DiffIDs = []string{"sha256:" + layerHash}
	config.History = append(config.History, struct {
		Created   string `json:"created"`
		CreatedBy string `json:"created_by"`
	}{created, "NAS Transfer Manager scratch package v1"})
	configRaw, err := json.Marshal(config)
	if err != nil {
		return result, err
	}
	configHash := digest(configRaw)
	tag := "nas-transfer-manager-local:" + kind + "-v1-" + binaryHash[:12]
	layerPath := layerHash + "/layer.tar"
	manifest, err := json.Marshal([]struct {
		Config   string
		RepoTags []string
		Layers   []string
	}{{Config: configHash + ".json", RepoTags: []string{tag}, Layers: []string{layerPath}}})
	if err != nil {
		return result, err
	}
	archive, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	closed := false
	defer func() {
		if !closed {
			archive.Close()
		}
	}()
	hash := sha256.New()
	outer := tar.NewWriter(io.MultiWriter(archive, hash))
	for _, item := range []fileItem{{"manifest.json", 0444, manifest}, {configHash + ".json", 0444, configRaw}, {layerPath, 0444, layer.Bytes()}} {
		if err := writeFile(outer, item); err != nil {
			return result, err
		}
	}
	if err := outer.Close(); err != nil {
		return result, err
	}
	if err := archive.Sync(); err != nil {
		return result, err
	}
	info, err := archive.Stat()
	if err != nil {
		return result, err
	}
	if err := archive.Close(); err != nil {
		return result, err
	}
	closed = true
	abs, err := filepath.Abs(output)
	if err != nil {
		return result, err
	}
	return receipt{Archive: abs, ArchiveSHA256: hex.EncodeToString(hash.Sum(nil)), ImageID: "sha256:" + configHash, Tag: tag, BinarySHA256: binaryHash, LayerDiffID: "sha256:" + layerHash, Bytes: info.Size(), Platform: "linux/amd64", Kind: kind, RuntimeVerified: false}, nil
}

func main() {
	collect := flag.String("collect-licenses", "", "create a new third-party notice directory for the current module")
	goTool := flag.String("go", "go", "Go executable used to collect notices")
	binary := flag.String("binary", "", "static Linux amd64 executable")
	licenses := flag.String("licenses", "", "directory containing third-party notices")
	output := flag.String("output", "", "new Docker archive filename; existing files are preserved")
	kind := flag.String("kind", "app", "app or smoke")
	flag.Parse()
	if *collect != "" {
		if *binary == "" || *licenses != "" || *output != "" || flag.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "license collection cannot be combined with packaging")
			os.Exit(2)
		}
		if err := collectNotices(*goTool, *collect, *binary); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *binary == "" || *licenses == "" || *output == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "binary, licenses and output are required")
		os.Exit(2)
	}
	result, err := packageImage(*binary, *licenses, *output, *kind)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
