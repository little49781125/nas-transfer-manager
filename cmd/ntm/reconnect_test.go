package main

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestReconnectRetriesOnlyTemporaryTransportFailures(t *testing.T) {
	item := job{}
	attempts, saved := 0, 0
	err := reconnectTransfer(context.Background(), &item, func(_ context.Context, item *job) error {
		attempts++
		if attempts == 1 {
			item.Done = chunkSize
			return errPeerUnavailable
		}
		if item.State != "running" || item.Done != chunkSize {
			t.Fatal("retry lost confirmed transfer state")
		}
		return nil
	}, func(item job) error {
		saved++
		if item.RetryCount != 1 {
			t.Fatal("retry attempt not persisted")
		}
		return nil
	}, []time.Duration{0})
	if err != nil || attempts != 2 || saved != 2 {
		t.Fatal(attempts, saved, err)
	}
	for _, failure := range []error{errPeerIdentity, errSourceChanged, errConflict, errors.New("SHA-256 mismatch")} {
		attempts = 0
		err := reconnectTransfer(context.Background(), &job{}, func(context.Context, *job) error {
			attempts++
			return failure
		}, func(job) error { t.Fatal("retried a terminal error"); return nil }, []time.Duration{0})
		if !errors.Is(err, failure) || attempts != 1 {
			t.Fatal("terminal failure was retried", err)
		}
	}
}

func TestReconnectIsBoundedAndCancellable(t *testing.T) {
	attempts := 0
	err := reconnectTransfer(context.Background(), &job{}, func(context.Context, *job) error {
		attempts++
		return errPeerUnavailable
	}, func(job) error { return nil }, []time.Duration{0, 0})
	if attempts != 3 || !errors.Is(err, errPeerUnavailable) {
		t.Fatal("retry bound was not enforced", attempts, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	started := time.Now()
	err = reconnectTransfer(ctx, &job{}, func(context.Context, *job) error {
		attempts++
		return errPeerUnavailable
	}, func(job) error { cancel(); return nil }, []time.Duration{time.Hour})
	if attempts != 1 || !errors.Is(err, context.Canceled) || time.Since(started) > time.Second {
		t.Fatal("pause did not interrupt reconnection wait", attempts, err)
	}
}

func TestConnectionClassificationKeepsCertificateFailuresTerminal(t *testing.T) {
	ctx := context.Background()
	cert := &url.Error{Err: &net.OpError{Op: "dial", Net: "tcp", Err: x509.UnknownAuthorityError{}}}
	if !errors.Is(connectionError(ctx, cert), errPeerIdentity) {
		t.Fatal("certificate failure classified as temporary")
	}
	disconnect := &url.Error{Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	if !errors.Is(connectionError(ctx, disconnect), errPeerUnavailable) {
		t.Fatal("connection refusal was not retriable")
	}
	if !errors.Is(connectionError(ctx, &url.Error{Err: errPeerIdentity}), errPeerIdentity) {
		t.Fatal("certificate pin failure classified as temporary")
	}
	alert := &net.OpError{Op: "remote error", Net: "tls", Err: errors.New("bad certificate")}
	if !errors.Is(connectionError(ctx, alert), errPeerIdentity) {
		t.Fatal("remote TLS rejection was retried")
	}
}

type readFailure struct{ err error }

func (r readFailure) Read([]byte) (int, error) { return 0, r.err }

func TestPeerJSONRetainsResponseBodyTransportErrors(t *testing.T) {
	failure := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}
	for _, partial := range []string{`{"size":`, `{"size":1}`} {
		var decoded any
		err := parseJSON(io.MultiReader(strings.NewReader(partial), readFailure{failure}), &decoded)
		if !errors.Is(connectionError(context.Background(), err), errPeerUnavailable) {
			t.Fatal("body failure was hidden as a JSON error", err)
		}
	}
}

func TestPeerChunkStalledBodyHitsBoundedReadDeadline(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		w.WriteHeader(200)
		w.Write([]byte{1})
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	n := &node{cfg: config{NodeID: "target"}, peers: map[string]*http.Client{"source": server.Client()},
		origins: map[string]string{"source": server.URL}}
	n.peerInfo = map[string]peerConfig{"source": {ID: "source", Origin: server.URL, Fingerprint: strings.Repeat("b", 64)}}
	started := time.Now()
	_, err := n.sourceChunk(context.Background(), sourceRef{Node: "source", Share: "files", Path: "file.bin"},
		fileMeta{Size: chunkSize, Version: strings.Repeat("a", 64)}, 0, n.sourceIdentity("source"))
	if !errors.Is(err, errPeerUnavailable) || time.Since(started) > 25*time.Second {
		t.Fatal("stalled chunk did not become a bounded reconnectable error", err, time.Since(started))
	}
}
