package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Only source licenses in GOROOT and the current module's dependency graph are
// copied. Runtime config, credentials, exports and job state are never inputs.
func collectNotices(goTool, output, binary string) error {
	build, err := buildinfo.ReadFile(binary)
	if err != nil {
		return err
	}
	needed := make(map[string]string)
	for _, module := range build.Deps {
		if module.Replace != nil {
			return errors.New("replaced dependency is not supported")
		}
		needed[module.Path] = module.Version
	}
	if err := os.Mkdir(output, 0700); err != nil {
		return err
	}
	list, err := exec.Command(goTool, "list", "-m", "-json", "all").Output()
	if err != nil {
		return errors.New("cannot list pinned Go modules; preserve the partial package")
	}
	rootRaw, err := exec.Command(goTool, "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	type record struct {
		Module  string            `json:"module"`
		Version string            `json:"version"`
		Files   map[string]string `json:"files"`
	}
	var records []record
	copyNotices := func(module, version, dir, folder string) error {
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		record := record{Module: module, Version: version, Files: make(map[string]string)}
		for _, file := range files {
			name := strings.ToUpper(file.Name())
			wanted := strings.HasPrefix(name, "LICENSE") || strings.HasPrefix(name, "COPYING") || strings.HasPrefix(name, "COPYRIGHT") || name == "NOTICE" || name == "PATENTS"
			if !wanted || file.IsDir() {
				continue
			}
			info, err := file.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
				return errors.New("invalid dependency notice")
			}
			data, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil {
				return err
			}
			target := filepath.Join(output, folder, file.Name())
			if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, writeErr := f.Write(data)
			closeErr := f.Close()
			if err := errors.Join(writeErr, closeErr); err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			record.Files[filepath.ToSlash(filepath.Join(folder, file.Name()))] = hex.EncodeToString(sum[:])
		}
		if len(record.Files) == 0 {
			return errors.New("dependency has no root license notice: " + module)
		}
		records = append(records, record)
		return nil
	}
	version, err := exec.Command(goTool, "version").Output()
	if err != nil {
		return err
	}
	if err := copyNotices("Go standard library", strings.TrimSpace(string(version)), strings.TrimSpace(string(rootRaw)), "go"); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(list))
	for {
		var module struct {
			Path, Version, Dir string
			Main               bool
			Replace            *json.RawMessage
		}
		err := decoder.Decode(&module)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if module.Main {
			continue
		}
		version, used := needed[module.Path]
		if !used {
			continue
		}
		if version != module.Version {
			return errors.New("executable and current module graph differ")
		}
		if module.Replace != nil || module.Dir == "" {
			return errors.New("dependency source directory is missing or replaced")
		}
		folder := "modules/" + strings.ReplaceAll(module.Path, "/", "--") + "@" + module.Version
		if err := copyNotices(module.Path, module.Version, module.Dir, folder); err != nil {
			return err
		}
		delete(needed, module.Path)
	}
	if len(needed) != 0 {
		return errors.New("compiled module is missing from the current graph")
	}
	if err := copyNotices("@noble/hashes", "2.4.0", filepath.Join("cmd", "ntm", "web", "vendor", "noble-hashes"), "noble-hashes"); err != nil {
		return err
	}
	manifest, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, "manifest.json"), append(manifest, '\n'), 0600)
}
