package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const initializingMarker = ".ntm-initializing"

type exportFlags []exportConfig

func (flags *exportFlags) String() string { return "ID=/absolute/path" }
func (flags *exportFlags) add(value string, writable bool) error {
	id, path, ok := strings.Cut(value, "=")
	if !ok || !ident.MatchString(id) || !filepath.IsAbs(path) {
		return errors.New("share must be ID=/absolute/path")
	}
	*flags = append(*flags, exportConfig{ID: id, Path: path, Writable: writable})
	return nil
}

type initialization struct {
	Directory         string
	NodeID            string
	Listen            string
	Origin            string
	AlternateOrigins  []string
	Exports           []exportConfig
	TransferBufferMiB int64
}

type initializationResult struct {
	ConfigPath string       `json:"config_path"`
	Identity   nodeIdentity `json:"identity"`
}

func (input initialization) validateBasics() error {
	if !ident.MatchString(input.NodeID) || !validOrigin(input.Origin) || !filepath.IsAbs(input.Directory) ||
		filepath.Clean(input.Directory) != input.Directory || len(input.Exports) == 0 || len(input.Exports) > 64 {
		return errors.New("provide a node ID, HTTPS origin, new absolute node directory and 1–64 shares")
	}
	host, port, err := net.SplitHostPort(input.Listen)
	parsedPort, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || parsedPort < 1 || parsedPort > 65535 || net.ParseIP(host) == nil {
		return errors.New("listen must be an explicit IP address and port")
	}
	origin, _ := url.Parse(input.Origin)
	if runtime.GOOS == "windows" && (!net.ParseIP(host).IsLoopback() || !net.ParseIP(origin.Hostname()).IsLoopback()) {
		return errors.New("native Windows initialization requires loopback addresses")
	}
	if origin.Port() != "" {
		value, err := strconv.Atoi(origin.Port())
		if err != nil || value < 1 || value > 65535 {
			return errors.New("invalid HTTPS origin port")
		}
	}
	if input.TransferBufferMiB < minTransferBufferMiB || input.TransferBufferMiB > maxTransferBufferMiB {
		return fmt.Errorf("transfer buffer must be between %d and %d MiB", minTransferBufferMiB, maxTransferBufferMiB)
	}
	return nil
}

func (input initialization) validate() error {
	if err := input.validateBasics(); err != nil {
		return err
	}
	if err := validateAlternateOrigins(input.Origin, input.AlternateOrigins); err != nil {
		return err
	}
	parent, err := realDirectory(filepath.Dir(input.Directory))
	if err != nil {
		return errors.New("node directory parent must exist without symlinks")
	}
	parentFD, err := os.Open(parent)
	if err != nil {
		return err
	}
	info, statErr := parentFD.Stat()
	private := statErr == nil && privateWriterDir(parentFD) && privateMode(info)
	parentFD.Close()
	if !private {
		return errors.New("node directory parent must be service-owned and private")
	}
	if _, err := os.Lstat(input.Directory); !os.IsNotExist(err) {
		return errors.New("node directory already exists or cannot be checked; nothing was overwritten")
	}
	paths, ids := []string{input.Directory}, map[string]bool{}
	for _, share := range input.Exports {
		if !ident.MatchString(share.ID) || ids[share.ID] || !filepath.IsAbs(share.Path) || filepath.VolumeName(share.Path)+string(os.PathSeparator) == filepath.Clean(share.Path) {
			return errors.New("invalid or duplicate share")
		}
		resolved, err := realDirectory(share.Path)
		if err != nil {
			return errors.New("share directories must already exist without symlinks")
		}
		for _, other := range paths {
			if contains(other, resolved) || contains(resolved, other) {
				return errors.New("shares and node storage must be disjoint")
			}
		}
		if share.Writable {
			fd, err := os.Open(resolved)
			if err != nil {
				return err
			}
			private := privateWriterDir(fd)
			fd.Close()
			if !private {
				return errors.New("writable shares must be service-owned with no other writers")
			}
		}
		paths, ids[share.ID] = append(paths, resolved), true
	}
	return nil
}

func writeInitialFile(directory *os.Root, name string, content []byte) error {
	file, err := directory.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(content)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

// Only this new application directory is written. Export contents are never modified.
// An incomplete directory is preserved and cannot be reused by another init attempt.
func initializeNode(input initialization, password []byte) (initializationResult, error) {
	return initializeNodePending(input, password, false)
}

func initializeNodePending(input initialization, password []byte, keepMarker bool) (initializationResult, error) {
	if input.TransferBufferMiB == 0 {
		input.TransferBufferMiB = defaultTransferBufferMiB
	}
	if err := input.validate(); err != nil {
		return initializationResult{}, err
	}
	parentPath := filepath.Dir(input.Directory)
	if err := validateInitializationAncestors(parentPath); err != nil {
		return initializationResult{}, err
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return initializationResult{}, err
	}
	defer parent.Close()
	parentFD, err := parent.Open(".")
	if err != nil {
		return initializationResult{}, err
	}
	defer parentFD.Close()
	parentInfo, err := parentFD.Stat()
	if err != nil || !privateWriterDir(parentFD) || !privateMode(parentInfo) {
		return initializationResult{}, errors.New("initialization parent is no longer private")
	}
	hash, err := passwordHash(password)
	if err != nil {
		return initializationResult{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return initializationResult{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return initializationResult{}, err
	}
	meta := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: input.NodeID},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true}
	origin, _ := url.Parse(input.Origin)
	if address := net.ParseIP(origin.Hostname()); address != nil {
		meta.IPAddresses = []net.IP{address}
	} else {
		meta.DNSNames = []string{origin.Hostname()}
	}
	for _, alternate := range input.AlternateOrigins {
		alt, _ := url.Parse(alternate)
		if address := net.ParseIP(alt.Hostname()); address != nil {
			meta.IPAddresses = append(meta.IPAddresses, address)
		} else {
			meta.DNSNames = append(meta.DNSNames, alt.Hostname())
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, meta, meta, &key.PublicKey, key)
	if err != nil {
		return initializationResult{}, err
	}
	identity := nodeIdentity{Version: 1, ID: input.NodeID, Origin: input.Origin, AlternateOrigins: append([]string(nil), input.AlternateOrigins...), Fingerprint: certificateDigest(der), Certificate: certificatePEM(der)}
	if _, err := validatePeerIdentity(identity, true); err != nil {
		return initializationResult{}, errors.New("origin cannot be represented by a valid TLS identity")
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return initializationResult{}, err
	}
	defer clear(encodedKey)
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey})
	defer clear(privatePEM)
	if err := parent.Mkdir(filepath.Base(input.Directory), 0700); err != nil {
		return initializationResult{}, err
	}
	failed := func(err error) (initializationResult, error) {
		return initializationResult{}, fmt.Errorf("initialization incomplete; preserve the new node directory before retrying: %w", err)
	}
	if err := syncDirectory(parentFD); err != nil {
		return failed(err)
	}
	root, err := parent.OpenRoot(filepath.Base(input.Directory))
	if err != nil {
		return failed(err)
	}
	defer root.Close()
	nodeFD, err := root.Open(".")
	if err != nil {
		return failed(err)
	}
	defer nodeFD.Close()
	if err := protectNewInitializationDirectory(input.Directory, nodeFD); err != nil {
		return failed(err)
	}
	// A mismatch is a stop condition before private authentication material is written.
	nodeInfo, err := nodeFD.Stat()
	if err != nil {
		return failed(err)
	}
	if current, err := os.Stat(parentPath); err != nil || !os.SameFile(current, parentInfo) {
		return failed(errors.New("initialization parent path changed"))
	}
	if current, err := os.Stat(input.Directory); err != nil || !os.SameFile(current, nodeInfo) {
		return failed(errors.New("initialization path changed"))
	}
	for _, name := range []string{"config", "state"} {
		if err := root.Mkdir(name, 0700); err != nil {
			return failed(err)
		}
	}
	configDir, err := root.OpenRoot("config")
	if err != nil {
		return failed(err)
	}
	defer configDir.Close()
	configFD, err := configDir.Open(".")
	if err != nil {
		return failed(err)
	}
	defer configFD.Close()
	stateFD, err := root.Open("state")
	if err != nil {
		return failed(err)
	}
	defer stateFD.Close()
	if err := writeInitialFile(configDir, initializingMarker, []byte("NTM setup incomplete\n")); err != nil {
		return failed(err)
	}
	if err := syncDirectory(configFD); err != nil {
		return failed(err)
	}
	for _, file := range []struct {
		name    string
		content []byte
	}{{"tls.pem", []byte(identity.Certificate)}, {"tls.key", privatePEM}, {"admin.hash", []byte(hash + "\n")}} {
		if err := writeInitialFile(configDir, file.name, file.content); err != nil {
			return failed(err)
		}
	}
	base := filepath.Join(input.Directory, "config")
	cfg := config{NodeID: input.NodeID, Listen: input.Listen, Origin: input.Origin, AlternateOrigins: append([]string(nil), input.AlternateOrigins...), StateDir: filepath.Join(input.Directory, "state"),
		AdminHashFile: filepath.Join(base, "admin.hash"), TLSCert: filepath.Join(base, "tls.pem"), TLSKey: filepath.Join(base, "tls.key"),
		PeerCA: filepath.Join(base, "tls.pem"), Exports: input.Exports, Peers: []peerConfig{}, TransferBufferMiB: input.TransferBufferMiB}
	if err := cfg.validate(); err != nil {
		return failed(err)
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return failed(err)
	}
	if err := writeInitialFile(configDir, "node.json", append(raw, '\n')); err != nil {
		return failed(err)
	}
	for _, file := range []*os.File{configFD, stateFD, nodeFD} {
		if err := syncDirectory(file); err != nil {
			return failed(err)
		}
	}
	if keepMarker {
		return initializationResult{ConfigPath: filepath.Join(base, "node.json"), Identity: identity}, nil
	}
	if err := configDir.Remove(initializingMarker); err != nil {
		return failed(err)
	}
	if err := syncDirectory(configFD); err != nil {
		return initializationResult{}, fmt.Errorf("configuration was published but final directory durability is unconfirmed; inspect it before starting or retrying: %w", err)
	}
	return initializationResult{ConfigPath: filepath.Join(base, "node.json"), Identity: identity}, nil
}
