package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	settings := flag.String("config", "/config/node.json", "node configuration")
	hash := flag.Bool("hash-password", false, "read password from stdin and print Argon2id hash")
	initDir := flag.String("init", "", "initialize a new absolute node directory; password via redirected stdin only")
	managedDir := flag.String("init-managed", "", "initialize an empty private app data directory with synthetic shares; password via redirected stdin")
	backupDir := flag.String("backup-managed", "", "back up a stopped private managed directory; no source writes")
	backupOutput := flag.String("backup-output", "", "new private tar file outside the source directory")
	backupStdout := flag.Bool("backup-stdout", false, "emit a completed offline backup as binary stdout; private temporary space is required")
	backupLimit := flag.Int64("backup-max-bytes", 128<<30, "maximum logical source bytes for offline backup")
	verifyArchive := flag.String("verify-backup", "", "verify a backup read-only without extracting files")
	verifyDigest := flag.String("backup-sha256", "", "original archive SHA-256 kept outside the backup")
	discoveryManaged := flag.String("configure-managed-discovery", "", "prepare the first scoped DSM addition for a stopped private managed directory; frozen JSON via stdin")
	discoveryInputSHA := flag.String("discovery-input-sha256", "", "SHA-256 of the exact reviewed discovery request")
	applyDiscovery := flag.Bool("apply-discovery", false, "apply the reviewed private configuration change; omitted means read-only validation")
	trialCopy := flag.Bool("enable-trial-copy", false, "serve the separately mounted service-owned /mnt/ntm/trials/copy directory; never changes saved configuration")
	initID := flag.String("node-id", "", "new node identifier for -init")
	initListen := flag.String("listen", "", "IP:port for -init")
	initOrigin := flag.String("origin", "", "public HTTPS origin for -init")
	initTransferBuffer := flag.Int64("transfer-buffer-mib", defaultTransferBufferMiB, "bounded RAM budget for transfer range reads (16-4096 MiB)")
	var initAlternateOrigins []string
	initAlternateList := flag.String("origin-alternates", "", "comma-separated additional HTTPS origins for -init, up to 3 times")
	var initExports exportFlags
	var mountedShares []discoveryVolume
	flag.Func("share-readonly", "ID=/absolute/path, repeatable for -init", func(value string) error { return initExports.add(value, false) })
	flag.Func("share-writable", "ID=/absolute/path, repeatable for -init", func(value string) error { return initExports.add(value, true) })
	flag.Func("origin-alternate", "additional HTTPS IP or DNS origin for -init, repeatable up to 3 times", func(value string) error {
		initAlternateOrigins = append(initAlternateOrigins, value)
		return nil
	})
	flag.Func("extra-readonly-share", "ID|container-path|DSM-share-path; repeatable when serving", func(value string) error {
		mapping, err := parseAdditionalReadOnlyShare(value)
		if err != nil || len(mountedShares) >= 64 {
			return errors.New("expected ID|container-path|DSM-share-path, at most 64 times")
		}
		mountedShares = append(mountedShares, mapping)
		return nil
	})
	flag.Parse()
	if strings.TrimSpace(*initAlternateList) != "" {
		for _, value := range strings.Split(*initAlternateList, ",") {
			value = strings.TrimSpace(value)
			if value == "" {
				log.Fatal("origin-alternates contains an empty address")
			}
			initAlternateOrigins = append(initAlternateOrigins, value)
		}
	}
	if len(mountedShares) != 0 && (*hash || *initDir != "" || *managedDir != "" || *backupDir != "" || *verifyArchive != "" || *discoveryManaged != "") {
		log.Fatal("extra read-only shares are only available when serving an existing configuration")
	}
	trialSpecified := false
	flag.Visit(func(item *flag.Flag) {
		if item.Name == "enable-trial-copy" {
			trialSpecified = true
		}
	})
	if trialSpecified && (*hash || *initDir != "" || *managedDir != "" || *backupDir != "" || *verifyArchive != "" || *discoveryManaged != "") {
		log.Fatal("trial copy is only available when serving an existing configuration")
	}
	discoveryRequested := false
	flag.Visit(func(item *flag.Flag) {
		if item.Name == "configure-managed-discovery" || item.Name == "discovery-input-sha256" || item.Name == "apply-discovery" {
			discoveryRequested = true
		}
	})
	if discoveryRequested {
		allowed := true
		flag.Visit(func(item *flag.Flag) {
			if item.Name != "configure-managed-discovery" && item.Name != "discovery-input-sha256" && item.Name != "apply-discovery" {
				allowed = false
			}
		})
		if !allowed || *discoveryManaged == "" || !hexDigest(*discoveryInputSHA) || flag.NArg() != 0 {
			log.Fatal("discovery configuration requires only -configure-managed-discovery, -discovery-input-sha256 and optional -apply-discovery")
		}
		info, err := os.Stdin.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			log.Fatal("provide the exact frozen configuration request through redirected stdin")
		}
		input, err := io.ReadAll(io.LimitReader(os.Stdin, (256<<10)+1))
		if err != nil {
			log.Fatal("cannot read configuration request")
		}
		result, configureErr := configureManagedDiscovery(*discoveryManaged, input, *discoveryInputSHA, *applyDiscovery)
		clear(input)
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal("cannot report configuration state; inspect retained artifacts before retrying")
		}
		if configureErr != nil {
			log.Fatal("configuration was not completed; preserve all artifacts: ", configureErr)
		}
		return
	}
	configSpecified := false
	flag.Visit(func(item *flag.Flag) {
		if item.Name == "config" {
			configSpecified = true
		}
	})
	backupRequested := false
	verifyRequested := false
	flag.Visit(func(item *flag.Flag) {
		if item.Name == "backup-managed" || item.Name == "backup-output" || item.Name == "backup-max-bytes" || item.Name == "backup-stdout" {
			backupRequested = true
		}
		if item.Name == "verify-backup" || item.Name == "backup-sha256" {
			verifyRequested = true
		}
	})
	if verifyRequested {
		if *verifyArchive == "" || *verifyDigest == "" || *backupDir != "" || *backupOutput != "" || *backupStdout || *hash || configSpecified || *initDir != "" || *managedDir != "" || *initID != "" || *initListen != "" || *initOrigin != "" || *initAlternateList != "" || len(initAlternateOrigins) != 0 || len(initExports) != 0 || flag.NArg() != 0 {
			log.Fatal("verification requires only -verify-backup, -backup-sha256 and optional -backup-max-bytes")
		}
		result, err := verifyBackup(*verifyArchive, *verifyDigest, *backupLimit)
		if err != nil {
			log.Fatal("backup verification failed: ", err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal("verification result could not be printed")
		}
		return
	}
	if backupRequested {
		if *backupDir == "" || (*backupOutput != "") == *backupStdout || *hash || configSpecified || *initDir != "" || *managedDir != "" || *initID != "" || *initListen != "" || *initOrigin != "" || *initAlternateList != "" || len(initAlternateOrigins) != 0 || len(initExports) != 0 || flag.NArg() != 0 {
			log.Fatal("backup requires -backup-managed and exactly one of -backup-output or -backup-stdout, with optional -backup-max-bytes")
		}
		var result backupResult
		var err error
		summary := os.Stdout
		if *backupStdout {
			info, statErr := os.Stdout.Stat()
			if statErr != nil || info.Mode()&os.ModeCharDevice != 0 {
				log.Fatal("binary backup stdout must be redirected to a private file or protected receiver; terminal output is refused")
			}
			result, err = backupManagedStream(*backupDir, os.TempDir(), *backupLimit, os.Stdout)
			summary = os.Stderr
		} else {
			result, err = backupManaged(*backupDir, *backupOutput, *backupLimit)
		}
		if err != nil {
			log.Fatal("backup failed; preserve any incomplete output for inspection: ", err)
		}
		if err := json.NewEncoder(summary).Encode(result); err != nil {
			log.Fatal("backup finished but summary could not be printed")
		}
		return
	}
	if *initDir != "" || *managedDir != "" {
		if *hash || configSpecified || flag.NArg() != 0 || *initDir != "" && *managedDir != "" || *managedDir != "" && (len(initExports) != 0 || len(initAlternateOrigins) != 0 || *initAlternateList != "") {
			log.Fatal("initialization modes cannot be mixed with each other, -config, -hash-password or positional arguments; managed mode chooses its own shares")
		}
		info, err := os.Stdin.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			log.Fatal("provide the administrator password through redirected stdin using hidden input; terminal echo input is refused")
		}
		input, err := io.ReadAll(io.LimitReader(os.Stdin, 1027))
		if err != nil {
			log.Fatal("cannot read initialization password")
		}
		password := bytes.TrimSuffix(bytes.TrimSuffix(input, []byte("\n")), []byte("\r"))
		var result initializationResult
		if *managedDir != "" {
			result, err = initializeManagedWithBuffer(*managedDir, *initID, *initListen, *initOrigin, *initTransferBuffer, password)
		} else {
			result, err = initializeNode(initialization{Directory: *initDir, NodeID: *initID, Listen: *initListen, Origin: *initOrigin, AlternateOrigins: initAlternateOrigins, Exports: initExports, TransferBufferMiB: *initTransferBuffer}, password)
		}
		clear(input)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
			log.Fatal("initialization finished but public result could not be printed; inspect the node directory")
		}
		return
	}
	if *initID != "" || *initListen != "" || *initOrigin != "" || *initAlternateList != "" || len(initAlternateOrigins) != 0 || len(initExports) != 0 || flag.NArg() != 0 {
		log.Fatal("initialization options require -init or -init-managed")
	}
	if *hash {
		if err := printPasswordHash(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := serveOptionsWithShares(*settings, *trialCopy, mountedShares); err != nil {
		log.Fatal(err)
	}
}

func printPasswordHash() error {
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 1027))
	if err != nil {
		return err
	}
	defer clear(input)
	password := bytes.TrimSuffix(bytes.TrimSuffix(input, []byte("\n")), []byte("\r"))
	hash, err := passwordHash(password)
	if err != nil {
		return err
	}
	fmt.Println(hash)
	return nil
}

func serve(settings string) error {
	return serveOptions(settings, false)
}

func serveOptions(settings string, trialCopy bool) error {
	return serveOptionsWithShares(settings, trialCopy, nil)
}

func serveOptionsWithShares(settings string, trialCopy bool, shares []discoveryVolume) error {
	stop, release := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer release()
	return serveWithContextShares(stop, settings, trialCopy, shares)
}

func serveWithContext(stop context.Context, settings string) error {
	return serveWithContextOptions(stop, settings, false)
}

func serveWithContextOptions(stop context.Context, settings string, trialCopy bool) error {
	return serveWithContextShares(stop, settings, trialCopy, nil)
}

func serveWithContextShares(stop context.Context, settings string, trialCopy bool, shares []discoveryVolume) error {
	cfg, err := loadConfig(settings)
	if err != nil {
		return err
	}
	if trialCopy {
		cfg, err = withTrialCopy(cfg, trialCopyPath)
		if err != nil {
			return err
		}
	}
	if len(shares) != 0 {
		cfg, err = withAdditionalReadOnlyShares(cfg, shares, verifyReadOnlyMount)
		if err != nil {
			return err
		}
	}
	n, err := openNode(cfg)
	if err != nil {
		return err
	}
	defer n.close()
	server := &http.Server{Addr: cfg.Listen, Handler: n.handler(), TLSConfig: n.tls,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 16 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	lifetime, release := context.WithCancel(stop)
	defer release()
	shutdownDone := make(chan error, 1)
	go func() {
		<-lifetime.Done()
		shutdownDone <- n.shutdownHTTP(server, 5*time.Second)
	}()
	log.Printf("NAS Transfer Manager %s at %s", cfg.NodeID, cfg.Origin)
	if len(n.lanSources) == 0 {
		err = server.ListenAndServeTLS("", "")
	} else {
		_, addresses, bindErr := lanSourcesFromEnv(cfg)
		var listeners []net.Listener
		if bindErr == nil {
			for _, address := range addresses {
				listener, e := net.Listen("tcp4", address)
				if e != nil {
					bindErr = e
					break
				}
				listeners = append(listeners, listener)
			}
		}
		if bindErr != nil {
			for _, listener := range listeners {
				listener.Close()
			}
			err = bindErr
		} else {
			results := make(chan error, len(listeners))
			for _, listener := range listeners {
				go func(l net.Listener) { results <- server.ServeTLS(l, "", "") }(listener)
			}
			err = <-results
		}
	}
	release()
	shutdownErr := <-shutdownDone
	if !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, shutdownErr)
	}
	return shutdownErr
}
