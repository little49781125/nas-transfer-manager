package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type exportConfig struct {
	writerACL writerACLPolicy
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path"`
	Writable  bool   `json:"writable"`
}

type peerConfig struct {
	ID               string   `json:"id"`
	Origin           string   `json:"origin"`
	AlternateOrigins []string `json:"alternate_origins,omitempty"`
	Fingerprint      string   `json:"fingerprint"`
}

type config struct {
	configFile       string
	NodeID           string           `json:"node_id"`
	Listen           string           `json:"listen"`
	Origin           string           `json:"origin"`
	AlternateOrigins []string         `json:"alternate_origins,omitempty"`
	StateDir         string           `json:"state_dir"`
	AdminHashFile    string           `json:"admin_hash_file"`
	TLSCert          string           `json:"tls_cert"`
	TLSKey           string           `json:"tls_key"`
	PeerCA           string           `json:"peer_ca"`
	Exports          []exportConfig   `json:"exports"`
	Peers            []peerConfig     `json:"peers"`
	Discovery        *discoveryConfig `json:"discovery,omitempty"`
	// TransferBufferMiB is a safety budget for in-memory range reads. It is a
	// cap, not a reservation; the transfer still uses only the bounded number
	// of active requests needed by the advertised paths.
	TransferBufferMiB int64 `json:"transfer_buffer_mib,omitempty"`
}

var ident = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

const maxAlternateOrigins = 3

const (
	defaultTransferBufferMiB = 1024
	minTransferBufferMiB     = 16
	maxTransferBufferMiB     = 4096
)

func (c config) transferBufferBytes() int64 {
	mib := c.TransferBufferMiB
	if mib == 0 {
		mib = defaultTransferBufferMiB
	}
	return mib * 1 << 20
}

func validateAlternateOrigins(primary string, alternates []string) error {
	seen := map[string]bool{primary: true}
	if len(alternates) > maxAlternateOrigins {
		return errors.New("too many alternate HTTPS origins")
	}
	for _, origin := range alternates {
		if !validOrigin(origin) || seen[origin] {
			return errors.New("invalid or duplicate alternate HTTPS origin")
		}
		u, _ := url.Parse(origin)
		// Alternate paths are the optional multi-LAN feature. Keep them on
		// private/local interfaces; a public address or an unresolved DNS name
		// must never silently become a parallel transfer route.
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return errors.New("alternate HTTPS origins must be private IP addresses")
		}
		if runtime.GOOS == "windows" && !net.ParseIP(u.Hostname()).IsLoopback() {
			return errors.New("native Windows alternate origins require loopback addresses")
		}
		seen[origin] = true
	}
	return nil
}

func hexDigest(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil && len(value) == sha256.Size*2 && value == strings.ToLower(value)
}

func validOrigin(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Opaque == "" && u.Hostname() != "" &&
		u.User == nil && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		value == "https://"+u.Host
}

func parseJSON(r io.Reader, value any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("unexpected content after JSON")
	}
	return nil
}

func loadConfig(path string) (config, error) {
	var c config
	absolute, err := filepath.Abs(path)
	if err != nil {
		return c, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return c, err
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(resolved, absolute) {
			return c, errors.New("configuration symlink aliases are not allowed")
		}
	} else if resolved != absolute {
		return c, errors.New("configuration symlink aliases are not allowed")
	}
	path = absolute
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), initializingMarker)); !os.IsNotExist(err) {
		return c, errors.New("node initialization is incomplete; preserve the configuration before recovery")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return c, errors.New("configuration must be a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	actual, statErr := f.Stat()
	links, linkErr := linkCount(f)
	if statErr != nil || linkErr != nil || links != 1 || !os.SameFile(info, actual) {
		return c, errors.New("configuration must have a single stable file identity")
	}
	if err := parseJSON(io.LimitReader(f, 128<<10), &c); err != nil {
		return c, err
	}
	for _, e := range c.Exports {
		resolved, err := filepath.EvalSymlinks(e.Path)
		if err != nil || contains(resolved, absolute) {
			return c, errors.New("configuration must be outside exported folders")
		}
	}
	c.configFile = absolute
	return c, c.validate()
}

func (c config) validate() error {
	if !ident.MatchString(c.NodeID) || c.Listen == "" || !validOrigin(c.Origin) ||
		!filepath.IsAbs(c.StateDir) || c.TLSCert == "" || c.TLSKey == "" || c.PeerCA == "" || c.AdminHashFile == "" {
		return errors.New("missing or invalid node, listen, HTTPS, TLS or state configuration")
	}
	if err := validateAlternateOrigins(c.Origin, c.AlternateOrigins); err != nil {
		return err
	}
	if c.TransferBufferMiB != 0 && (c.TransferBufferMiB < minTransferBufferMiB || c.TransferBufferMiB > maxTransferBufferMiB) {
		return fmt.Errorf("transfer buffer must be between %d and %d MiB", minTransferBufferMiB, maxTransferBufferMiB)
	}
	if len(c.Peers) > maxPeers {
		return errors.New("too many configured peers")
	}
	ids, certs := map[string]bool{c.NodeID: true}, make(map[string]bool)
	for _, p := range c.Peers {
		if !ident.MatchString(p.ID) || ids[p.ID] || certs[p.Fingerprint] || !validOrigin(p.Origin) ||
			p.Origin == c.Origin || !hexDigest(p.Fingerprint) || validateAlternateOrigins(p.Origin, p.AlternateOrigins) != nil {
			return errors.New("invalid or duplicate peer registration")
		}
		ids[p.ID], certs[p.Fingerprint] = true, true
	}
	ids = make(map[string]bool)
	state, err := realDirectory(c.StateDir)
	if err != nil {
		return err
	}
	paths := []string{state}
	for _, e := range c.Exports {
		if !ident.MatchString(e.ID) || ids[e.ID] || e.Name != "" && !validName(e.Name) || !filepath.IsAbs(e.Path) || filepath.VolumeName(e.Path)+string(os.PathSeparator) == filepath.Clean(e.Path) {
			return errors.New("invalid or duplicate export")
		}
		clean, err := realDirectory(e.Path)
		if err != nil {
			return err
		}
		for _, p := range paths {
			if contains(p, clean) || contains(clean, p) {
				return errors.New("export and state roots must be separate and disjoint")
			}
		}
		ids[e.ID] = true
		paths = append(paths, clean)
		for _, secret := range []string{c.AdminHashFile, c.TLSCert, c.TLSKey, c.PeerCA} {
			resolved, err := filepath.EvalSymlinks(secret)
			if err != nil || !filepath.IsAbs(resolved) || contains(clean, resolved) {
				return errors.New("authentication files must exist outside all exports")
			}
		}
	}
	if len(c.Exports) == 0 {
		return errors.New("at least one export is required")
	}
	if c.Discovery != nil {
		return c.Discovery.validate(c)
	}
	return nil
}

func realDirectory(path string) (string, error) {
	clean := filepath.Clean(path)
	if clean != path {
		return "", errors.New("directory paths must be canonical and contain no dot components")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	same := resolved == clean
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(resolved, clean)
	}
	if !same {
		return "", errors.New("export and state paths must have no symlink components")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("export and state roots must be existing directories")
	}
	return resolved, nil
}

func contains(parent, child string) bool {
	diff, err := filepath.Rel(parent, child)
	return err == nil && diff != ".." && !strings.HasPrefix(diff, ".."+string(os.PathSeparator))
}
