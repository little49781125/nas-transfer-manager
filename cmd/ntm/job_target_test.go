package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func queuedActionJob(t *testing.T, n *node) job {
	t.Helper()
	item := job{Spec: jobSpec{ID: shaHex([]byte("same displayed synthetic job")),
		Source: sourceRef{Node: n.cfg.NodeID, Share: "files", Path: "synthetic.bin"},
		Target: n.cfg.NodeID, Share: "files", Name: "copy.bin"}, State: "queued"}
	if err := n.jobs.save(item); err != nil {
		t.Fatal(err)
	}
	n.jobs.items[item.Spec.ID] = item
	return item
}

func actionRequest(n *node, target string, item job, pin string, body io.Reader) *httptest.ResponseRecorder {
	if body == nil {
		raw, _ := json.Marshal(jobAction{ID: item.Spec.ID, Action: "pause"})
		body = bytes.NewReader(raw)
	}
	r := httptest.NewRequest("POST", "/api/jobs/action?node="+target, body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", n.cfg.Origin)
	if pin != "" {
		r.Header.Set("X-NTM-Target-Identity", pin)
	}
	passwordSession(n.auth, "job-action-session")
	r.AddCookie(n.auth.sessionCookie("job-action-session", 0))
	w := httptest.NewRecorder()
	n.handler().ServeHTTP(w, r)
	return w
}

func TestJobActionRejectsStaleTargetRegistration(t *testing.T) {
	for _, phase := range []string{"before_request", "during_body"} {
		t.Run(phase, func(t *testing.T) {
			front, _ := connectionNode(t, "front")
			original, _ := connectionNode(t, "target")
			replacement, _ := connectionNode(t, "target")
			for _, target := range []*node{original, replacement} {
				if status, err := target.registerPeer(peerRegistration{front.identity, front.identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				queuedActionJob(t, target)
			}
			if status, err := front.registerPeer(peerRegistration{original.identity, original.identity.Fingerprint}); status != 200 || err != nil {
				t.Fatal(status, err)
			}
			listedIdentity := front.uploadTargetIdentity("target")
			var forwarded atomic.Int32
			replace := func() {
				if status, err := front.removePeer("target", original.identity.Fingerprint, original.identity.Origin); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				if status, err := front.registerPeer(peerRegistration{replacement.identity, replacement.identity.Fingerprint}); status != 200 || err != nil {
					t.Fatal(status, err)
				}
				front.peers["target"].Transport = uploadCountingTransport{front.peers["target"].Transport, &forwarded}
			}
			item := queuedActionJob(t, front)
			var body io.Reader
			if phase == "during_body" {
				raw, _ := json.Marshal(jobAction{ID: item.Spec.ID, Action: "pause"})
				body = &uploadRetargetReader{Reader: bytes.NewReader(raw), replace: replace}
			} else {
				replace()
			}
			w := actionRequest(front, "target", item, listedIdentity, body)
			if w.Code != 409 || forwarded.Load() != 0 || original.jobs.items[item.Spec.ID].State != "queued" || replacement.jobs.items[item.Spec.ID].State != "queued" {
				t.Fatal("stale action reached replacement", w.Code, forwarded.Load(), original.jobs.items[item.Spec.ID].State, replacement.jobs.items[item.Spec.ID].State)
			}
		})
	}
}

func TestJobActionRequiresMatchingIdentityBeforeLocalStateChange(t *testing.T) {
	n, _ := connectionNode(t, "local")
	item := queuedActionJob(t, n)
	for _, pin := range []string{"", "not-a-pin", shaHex([]byte("another node identity"))} {
		w := actionRequest(n, n.cfg.NodeID, item, pin, nil)
		if w.Code != 409 || n.jobs.items[item.Spec.ID].State != "queued" {
			t.Fatal("missing or wrong local target changed state", w.Code, pin)
		}
	}
	w := actionRequest(n, n.cfg.NodeID, item, n.uploadTargetIdentity(n.cfg.NodeID), nil)
	if w.Code != 200 || n.jobs.items[item.Spec.ID].State != "paused" {
		t.Fatal("valid local action failed", w.Code)
	}
}

func TestJobActionUsesThePinnedRemoteAndNeverForwardsInvalidPins(t *testing.T) {
	front, _ := connectionNode(t, "front")
	target, _ := connectionNode(t, "target")
	for _, pair := range [][2]*node{{front, target}, {target, front}} {
		if status, err := pair[0].registerPeer(peerRegistration{pair[1].identity, pair[1].identity.Fingerprint}); status != 200 || err != nil {
			t.Fatal(status, err)
		}
	}
	item := queuedActionJob(t, target)
	var forwarded atomic.Int32
	front.peers["target"].Transport = uploadCountingTransport{front.peers["target"].Transport, &forwarded}
	for _, pin := range []string{"", "malformed", shaHex([]byte("stale"))} {
		w := actionRequest(front, "target", item, pin, nil)
		if w.Code != 409 || forwarded.Load() != 0 || target.jobs.items[item.Spec.ID].State != "queued" {
			t.Fatal("invalid pin forwarded", w.Code, forwarded.Load())
		}
	}
	w := actionRequest(front, "target", item, front.uploadTargetIdentity("target"), nil)
	if w.Code != 200 || forwarded.Load() != 1 || target.jobs.items[item.Spec.ID].State != "paused" {
		t.Fatal("pinned remote action failed", w.Code, forwarded.Load())
	}
}
