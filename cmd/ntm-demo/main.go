// ntm-demo creates disposable local fixtures and can start two native nodes.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type material struct {
	root, cert, key, pin string
}

func writePEM(file, kind string, der []byte, mode os.FileMode) error {
	return os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), mode)
}

func template(name string) (*x509.Certificate, error) {
	id, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	now := time.Now()
	return &x509.Certificate{SerialNumber: id, Subject: pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(48 * time.Hour), BasicConstraintsValid: true}, err
}

func createPKI(root string, ids []string) ([]material, string, error) {
	parent, err := template("NAS Transfer Manager local demo")
	if err != nil {
		return nil, "", err
	}
	parent.IsCA, parent.KeyUsage = true, x509.KeyUsageCertSign
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	ca, err := x509.CreateCertificate(rand.Reader, parent, parent, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, "", err
	}
	caPath := filepath.Join(root, "demo-ca.pem")
	if err := writePEM(caPath, "CERTIFICATE", ca, 0600); err != nil {
		return nil, "", err
	}
	var nodes []material
	for _, id := range ids {
		folder := filepath.Join(root, id)
		for _, name := range []string{"fixtures", "received", "received/archive", "state"} {
			if err := os.MkdirAll(filepath.Join(folder, name), 0700); err != nil {
				return nil, "", err
			}
		}
		meta, err := template(id)
		if err != nil {
			return nil, "", err
		}
		meta.KeyUsage = x509.KeyUsageDigitalSignature
		meta.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}
		meta.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		meta.DNSNames = []string{"localhost", id}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, "", err
		}
		der, err := x509.CreateCertificate(rand.Reader, meta, parent, &key.PublicKey, caKey)
		if err != nil {
			return nil, "", err
		}
		derKey, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, "", err
		}
		certPath, keyPath := filepath.Join(folder, "demo.pem"), filepath.Join(folder, "demo.key")
		if err := errors.Join(writePEM(certPath, "CERTIFICATE", der, 0600), writePEM(keyPath, "PRIVATE KEY", derKey, 0600)); err != nil {
			return nil, "", err
		}
		pin := sha256.Sum256(der)
		nodes = append(nodes, material{folder, certPath, keyPath, hex.EncodeToString(pin[:])})
	}
	return nodes, caPath, nil
}

func generate(binary, root string, ports []int, paired bool) (string, []string, error) {
	ids := []string{"demo-a", "demo-b"}
	nodes, ca, err := createPKI(root, ids)
	if err != nil {
		return "", nil, err
	}
	password := make([]byte, 16)
	if _, err := rand.Read(password); err != nil {
		return "", nil, err
	}
	secret := hex.EncodeToString(password)
	command := exec.Command(binary, "-hash-password")
	command.Stdin = strings.NewReader(secret + "\n")
	hash, err := command.Output()
	if err != nil {
		return "", nil, err
	}
	hashPath := filepath.Join(root, "admin.hash")
	if err := os.WriteFile(hashPath, hash, 0600); err != nil {
		return "", nil, err
	}
	origins := make([]string, 2)
	configs := make([]string, 2)
	for i, port := range ports {
		origins[i] = "https://127.0.0.1:" + strconv.Itoa(port)
	}
	for i, node := range nodes {
		other := 1 - i
		peers := []any{}
		if paired {
			peers = append(peers, map[string]any{"id": ids[other], "origin": origins[other], "fingerprint": nodes[other].pin})
		}
		cfg := map[string]any{
			"node_id": ids[i], "listen": strings.TrimPrefix(origins[i], "https://"), "origin": origins[i],
			"state_dir": filepath.Join(node.root, "state"), "admin_hash_file": hashPath,
			"tls_cert": node.cert, "tls_key": node.key, "peer_ca": ca,
			"exports": []any{
				map[string]any{"id": "fixtures", "path": filepath.Join(node.root, "fixtures"), "writable": false},
				map[string]any{"id": "received", "path": filepath.Join(node.root, "received"), "writable": true},
			},
			"peers": peers,
		}
		configs[i] = filepath.Join(node.root, "node.json")
		raw, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return "", nil, err
		}
		if err := os.WriteFile(configs[i], raw, 0600); err != nil {
			return "", nil, err
		}
		if err := os.WriteFile(filepath.Join(node.root, "fixtures", "hello-"+ids[i]+".txt"),
			[]byte("NAS Transfer Manager local demo "+ids[i]+"\n"), 0600); err != nil {
			return "", nil, err
		}
	}
	return secret, configs, nil
}

func main() {
	binary := flag.String("binary", "", "path to a locally built ntm executable")
	output := flag.String("dir", "", "new fixture directory")
	a := flag.Int("port-a", 8443, "first loopback port")
	b := flag.Int("port-b", 8444, "second loopback port")
	prepare := flag.Bool("prepare-only", false, "generate disposable fixtures and exit")
	unpaired := flag.Bool("unpaired", false, "start with no peers for browser registration")
	flag.Parse()
	if *binary == "" || *a == *b || *a < 1024 || *a > 65535 || *b < 1024 || *b > 65535 {
		log.Fatal("provide a local ntm binary and two different non-privileged ports")
	}
	program, err := filepath.Abs(*binary)
	if err != nil {
		log.Fatal(err)
	}
	var root string
	if *output == "" {
		root, err = os.MkdirTemp("", "ntm-local-demo-")
	} else {
		root, err = filepath.Abs(*output)
		if err == nil {
			err = os.Mkdir(root, 0700)
		}
	}
	if err != nil {
		log.Fatal(err)
	}
	secret, configs, err := generate(program, root, []int{*a, *b}, !*unpaired)
	if err != nil {
		log.Fatal(err)
	}
	if *prepare {
		// Only disposable fixture credentials are returned. Production passwords never appear here.
		json.NewEncoder(os.Stdout).Encode(map[string]any{"dir": root, "configs": configs, "password": secret})
		return
	}
	fmt.Printf("Demo folders: %s\nDemo password: %s\nOpen https://127.0.0.1:%d or https://127.0.0.1:%d\n",
		root, secret, *a, *b)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	type outcome struct{ err error }
	done := make(chan outcome, len(configs))
	started := 0
	for _, settings := range configs {
		cmd := exec.CommandContext(ctx, program, "-config", settings)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			log.Print(err)
			stop()
			break
		}
		started++
		go func() { done <- outcome{cmd.Wait()} }()
	}
	for range started {
		status := <-done
		if ctx.Err() == nil && status.err != nil {
			log.Print(status.err)
		}
		stop()
	}
}
