"""Run the MVP against two real loopback HTTPS processes and disposable data."""

import argparse
from contextlib import closing
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import socket
import ssl
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_for(function, timeout=30):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        result = function()
        if result:
            return result
        time.sleep(0.008)
    raise AssertionError(f"timed out waiting for {function.__name__}")


class BrowserAPI:
    def __init__(self, origin, ca):
        self.origin = origin
        context = ssl.create_default_context(cafile=str(ca))
        self.session = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=context),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()),
        )

    def request(self, path, body=None, *, status=200, raw=False, origin=None, headers=None):
        headers = {**(headers or {}), "Origin": self.origin if origin is None else origin}
        if body is not None:
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(
            self.origin + path, None if body is None else json.dumps(body).encode(), headers
        )
        try:
            response = self.session.open(request, timeout=10)
        except urllib.error.HTTPError as exc:
            response = exc
        with response:
            data = response.read()
            if response.code != status:
                raise AssertionError(f"{path}: expected HTTP {status}, got {response.code}: {data[:300]!r}")
            return data if raw else json.loads(data)

    def login(self, secret):
        return self.request("/api/login", {"password": secret})

    def get(self, endpoint, **query):
        return self.request(endpoint + "?" + urllib.parse.urlencode(query))

    def job_action(self, node, job_id, action, *, identity=None):
        # Native API scenarios choose the intended receiver explicitly. GUI
        # scenarios instead reuse the identity captured with the rendered list.
        if identity is None:
            identity = self.get("/api/uploads/target", node=node)["receiver_identity"]
        return self.request("/api/jobs/action?" + urllib.parse.urlencode({"node":node}),
                            {"id":job_id,"action":action},headers={"X-NTM-Target-Identity":identity})


def start(binary, config, logfile, env=None):
    with logfile.open("ab") as output:
        return subprocess.Popen(
            [str(binary), "-config", str(config)], stdin=subprocess.DEVNULL,
            stdout=output, stderr=subprocess.STDOUT,
            env=env,
            creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
        )


def stop(process):
    if process.poll() is None:
        process.kill()
    process.wait(timeout=10)


def await_server(api, process):
    def ready():
        if process.poll() is not None:
            raise AssertionError(f"node exited with {process.returncode}")
        try:
            return b"NAS Transfer Manager" in api.request("/", raw=True)
        except (urllib.error.URLError, ConnectionError, TimeoutError):
            return False
    wait_for(ready, 15)


def hash_file(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def run_mvp(binary, demo, browser_node=None, chrome=None, screenshot=None):
    with tempfile.TemporaryDirectory(prefix="ntm-mvp-test-") as local:
        root = Path(local) / "demo"
        ports = [free_port(), free_port()]
        while ports[0] == ports[1]:
            ports[1] = free_port()
        info = json.loads(subprocess.check_output(
            [str(demo), "-binary", str(binary), "-dir", str(root), "-prepare-only",
             "-unpaired", "-port-a", str(ports[0]), "-port-b", str(ports[1])], timeout=20
        ))
        secret, configs = info["password"], list(map(Path, info["configs"]))
        ca = root / "demo-ca.pem"
        origins = [f"https://127.0.0.1:{port}" for port in ports]
        apis = [BrowserAPI(origin, ca) for origin in origins]
        logs = [Path(local) / "node-a.log", Path(local) / "node-b.log"]
        processes = [None, None]
        try:
            for i in range(2):
                processes[i] = start(binary, configs[i], logs[i])
                await_server(apis[i], processes[i])
            a, b = apis
            a.request("/api/nodes", status=401)
            a.request("/api/settings", status=401)
            a.request("/api/identity", status=401)
            a.request("/peer/shares", status=403)
            a.request("/api/login", {"password": secret}, status=403, origin="https://invalid.example")
            assert a.login(secret) and b.login(secret)
            identity_a, identity_b = a.request("/api/identity"), b.request("/api/identity")
            assert a.get("/api/nodes")["nodes"] == ["demo-a"]
            assert "PRIVATE KEY" not in json.dumps(identity_a)
            register_b = {"identity": identity_b, "confirmed_fingerprint": identity_b["fingerprint"]}
            a.request("/api/peers", register_b | {"confirmed_fingerprint": "0" * 64}, status=400)
            a.request("/api/peers", {"identity": identity_b | {"fingerprint": "0" * 64}, "confirmed_fingerprint": "0" * 64}, status=400)
            b.request("/api/peers", {"identity": identity_a, "confirmed_fingerprint": identity_a["fingerprint"]})
            assert b.get("/api/peers/status", node="demo-a")["state"] == "unavailable"
            if browser_node:
                time.sleep(1.05)  # Respect the administrator's global login throttle.
                pairing = {"origin": origins[0], "password": secret, "chrome": str(chrome),
                           "cert": str(root / "demo-a" / "demo.pem"), "profile": str(Path(local) / "browser-pair"),
                           "pairIdentity": identity_b,
                           "pairScreenshot": str(screenshot) + ".peers.png" if screenshot else None}
                subprocess.run([str(browser_node), str(Path(__file__).with_name("mvp_browser.mjs"))],
                               input=json.dumps(pairing).encode(), check=True, timeout=60)
            else:
                a.request("/api/peers", register_b)
            a.request("/api/peers", register_b, status=409)
            assert a.get("/api/peers/status", node="demo-b")["state"] == "connected"
            assert b.get("/api/peers/status", node="demo-a")["state"] == "connected"
            settings = a.request("/api/settings")
            assert settings["peers"][0]["fingerprint"] == identity_b["fingerprint"]
            assert sorted(share["id"] for share in settings["shares"]) == ["fixtures", "received"]
            assert a.get("/api/nodes")["nodes"] == ["demo-a", "demo-b"]
            assert b.get("/api/nodes")["nodes"] == ["demo-b", "demo-a"]
            assert [item["name"] for item in a.get("/api/files", node="demo-b", share="fixtures")["entries"]] == [
                "hello-demo-b.txt"]
            a.request("/api/files?node=demo-a&share=fixtures&path=../state", status=400)
            folder = {"node": "demo-b", "share": "received", "path": "archive", "name": "api-created"}
            assert a.request("/api/folders", folder) == {"path": "archive/api-created"}
            assert (root / "demo-b" / "received" / "archive" / "api-created").is_dir()
            a.request("/api/folders", folder, status=409)
            a.request("/api/folders", folder | {"share": "fixtures"}, status=403)
            a.request("/api/folders", folder | {"path": "../state"}, status=400)
            a.request("/api/folders", folder | {"name": "../escape"}, status=400)
            assert b.request("/api/folders", folder | {"path": "archive/api-created", "name": "nested"}) == {"path": "archive/api-created/nested"}

            original = root / "demo-a" / "fixtures" / "resume.bin"
            received = root / "demo-b" / "received" / "resume.bin"
            block = bytes(range(256)) * 4096
            with original.open("xb") as fixture:
                for index in range(128):
                    fixture.write(index.to_bytes(4, "little"))
                    fixture.write(block[4:])
                fixture.write(b"unaligned tail\n")
            source_mtime_ns = 1700000000123456700
            os.utime(original, ns=(source_mtime_ns, source_mtime_ns))
            assert original.stat().st_mtime_ns == source_mtime_ns

            copy = {"source": {"node": "demo-a", "share": "fixtures", "path": "resume.bin"},
                    "target_node": "demo-b", "target_share": "received"}
            job_id = a.request("/api/jobs", copy)["spec"]["id"]

            def current():
                return next(job for job in a.get("/api/jobs", node="demo-b") if job["spec"]["id"] == job_id)

            def started():
                item = current()
                if item["state"] in ("complete", "failed"):
                    raise AssertionError(f"cannot interrupt: {item['state']} {item.get('reason', '')}")
                return item["state"] == "running" and item["bytes"] > 0

            wait_for(started)
            a.job_action("demo-b",job_id,"pause")
            wait_for(lambda: current()["state"] == "paused")
            paused = current()["bytes"]
            assert 0 < paused < original.stat().st_size and not received.exists()
            database = root / "demo-b" / "state" / "jobs.sqlite"
            with closing(sqlite3.connect(database.as_uri() + "?mode=ro", uri=True)) as persisted:
                stored = json.loads(persisted.execute("SELECT record FROM jobs WHERE id=?", (job_id,)).fetchone()[0])
                assert stored["state"] == "paused" and stored["bytes"] == paused
                assert persisted.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
            stop(processes[1])
            processes[1] = start(binary, configs[1], logs[1])
            b = BrowserAPI(origins[1], ca)
            await_server(b, processes[1])
            assert b.login(secret) and current()["state"] == "paused"
            a.job_action("demo-b",job_id,"resume")

            def completed():
                item = current()
                if item["state"] == "failed":
                    raise AssertionError(item.get("reason", "transfer failed"))
                return item if item["state"] == "complete" else None

            result = wait_for(completed, 60)
            assert result["resumed_at"] == paused
            assert hash_file(original) == hash_file(received) == result["source_meta"]["sha256"]
            assert result["bytes"] == original.stat().st_size
            a.request("/api/jobs", copy, status=409)
            assert hash_file(received) == result["source_meta"]["sha256"]

            reverse = {"source": {"node": "demo-b", "share": "received", "path": "resume.bin"},
                       "target_node": "demo-a", "target_share": "received"}
            reverse_id = b.request("/api/jobs", reverse)["spec"]["id"]

            def reverse_complete():
                item = next(job for job in b.get("/api/jobs", node="demo-a") if job["spec"]["id"] == reverse_id)
                if item["state"] == "failed":
                    raise AssertionError(item.get("reason", "reverse transfer failed"))
                return item if item["state"] == "complete" else None

            reverse_result = wait_for(reverse_complete, 60)
            assert hash_file(root / "demo-a" / "received" / "resume.bin") == reverse_result["source_meta"]["sha256"]
            assert reverse_result["source_meta"]["sha256"] == result["source_meta"]["sha256"]
            assert (root / "demo-a" / "received" / "resume.bin").stat().st_mtime_ns == source_mtime_ns
            nested_spec = copy | {"target_path": "archive"}
            nested_id = a.request("/api/jobs", nested_spec)["spec"]["id"]
            def nested_complete():
                item = next(job for job in a.get("/api/jobs", node="demo-b") if job["spec"]["id"] == nested_id)
                if item["state"] == "failed":
                    raise AssertionError(item.get("reason", "subfolder copy failed"))
                return item if item["state"] == "complete" else None
            nested_result = wait_for(nested_complete, 60)
            assert hash_file(root / "demo-b" / "received" / "archive" / "resume.bin") == result["source_meta"]["sha256"]
            assert nested_result["target_identity"]
            a.request("/api/jobs", nested_spec, status=409)
            a.request("/api/jobs", copy | {"target_path": "../state"}, status=409)
            reconnect_spec = copy | {"name": "reconnected.bin"}
            reconnect_id = a.request("/api/jobs", reconnect_spec)["spec"]["id"]
            def reconnect_job():
                return next(job for job in b.get("/api/jobs", node="demo-b") if job["spec"]["id"] == reconnect_id)
            wait_for(lambda: reconnect_job()["state"] == "running" and reconnect_job()["bytes"] > 0)
            stop(processes[0])
            wait_for(lambda: reconnect_job()["state"] == "reconnecting")
            disconnected_at = reconnect_job()["bytes"]
            assert disconnected_at > 0
            assert not (root / "demo-b" / "received" / "reconnected.bin").exists()
            processes[0] = start(binary, configs[0], logs[0])
            a = BrowserAPI(origins[0], ca)
            await_server(a, processes[0])
            a.login(secret)
            def reconnected_complete():
                item = reconnect_job()
                if item["state"] == "failed":
                    raise AssertionError(item.get("reason", "reconnection failed"))
                return item if item["state"] == "complete" else None
            reconnected = wait_for(reconnected_complete, 60)
            assert reconnected["retry_count"] >= 1 and reconnected["resumed_at"] == disconnected_at
            assert hash_file(root / "demo-b" / "received" / "reconnected.bin") == result["source_meta"]["sha256"]
            damaged_spec = copy | {"name": "damaged-copy.bin"}
            damaged_id = a.request("/api/jobs", damaged_spec)["spec"]["id"]
            def damaged_job():
                return next(job for job in a.get("/api/jobs", node="demo-b") if job["spec"]["id"] == damaged_id)
            wait_for(lambda: damaged_job()["state"] == "running" and damaged_job()["bytes"] > 0)
            a.job_action("demo-b",damaged_id,"pause")
            wait_for(lambda: damaged_job()["state"] == "paused")
            staged = root / "demo-b" / "received" / ".ntm-stage" / (damaged_id + ".bin")
            with staged.open("r+b") as synthetic:
                synthetic.write(b"corruption")
            a.job_action("demo-b",damaged_id,"resume")
            wait_for(lambda: damaged_job()["state"] == "failed")
            assert "damaged" in damaged_job()["reason"]
            assert not (root / "demo-b" / "received" / "damaged-copy.bin").exists()
            assert hash_file(original) == result["source_meta"]["sha256"]
            assert received.stat().st_mtime_ns == original.stat().st_mtime_ns == source_mtime_ns
            # Change synthetic source content while paused, keeping size and mtime.
            # A fresh whole-file source hash must prevent adoption of the old prefix.
            mutable=original.with_name("mutable.bin")
            with mutable.open("xb") as fixture:
                for _ in range(128):fixture.write(block)
            os.utime(mutable,ns=(source_mtime_ns,source_mtime_ns))
            old_mutable_digest=hash_file(mutable)
            changed_spec=copy | {"source":copy["source"] | {"path":"mutable.bin"},"name":"mutable-old.bin"}
            changed_id=a.request("/api/jobs",changed_spec)["spec"]["id"]
            def changed_job():
                return next(job for job in a.get("/api/jobs",node="demo-b") if job["spec"]["id"]==changed_id)
            wait_for(lambda: changed_job()["state"]=="running" and changed_job()["bytes"]>0)
            a.job_action("demo-b",changed_id,"pause")
            wait_for(lambda: changed_job()["state"]=="paused")
            changed_offset=changed_job()["bytes"]
            old_stage=root/"demo-b"/"received"/".ntm-stage"/(changed_id+".bin")
            old_chunks=root/"demo-b"/"state"/changed_id/"chunks"
            old_stage_digest,old_chunks_digest=hash_file(old_stage),hash_file(old_chunks)
            with mutable.open("r+b") as fixture:fixture.write(b"synthetic mutation")
            os.utime(mutable,ns=(source_mtime_ns,source_mtime_ns))
            new_mutable_digest=hash_file(mutable)
            assert new_mutable_digest!=old_mutable_digest and mutable.stat().st_size==128*len(block)
            assert mutable.stat().st_mtime_ns==source_mtime_ns
            a.job_action("demo-b",changed_id,"resume")
            wait_for(lambda: changed_job()["state"]=="failed")
            assert "원본이 변경" in changed_job()["reason"]
            assert not (root/"demo-b"/"received"/"mutable-old.bin").exists()
            assert hash_file(old_stage)==old_stage_digest and hash_file(old_chunks)==old_chunks_digest
            fresh_id=a.request("/api/jobs",changed_spec | {"name":"mutable-new.bin"})["spec"]["id"]
            def fresh_complete():
                item=next(job for job in a.get("/api/jobs",node="demo-b") if job["spec"]["id"]==fresh_id)
                if item["state"]=="failed":raise AssertionError(item.get("reason","fresh source copy failed"))
                return item if item["state"]=="complete" else None
            fresh=wait_for(fresh_complete,60)
            assert hash_file(root/"demo-b"/"received"/"mutable-new.bin")==new_mutable_digest==fresh["source_meta"]["sha256"]
            assert hash_file(mutable)==new_mutable_digest and hash_file(received)==result["source_meta"]["sha256"]
            print(json.dumps({"bytes": result["bytes"], "paused_bytes": paused, "resumed_at": result["resumed_at"],
                              "modification_time_ns": source_mtime_ns, "modification_time_preserved": True,
                              "sha256": result["source_meta"]["sha256"], "reverse_verified": True,
                              "existing_file_preserved": True, "process_restart_verified": True,
                              "sqlite_paused_state_verified": True,
                              "destination_subfolder_verified": True,
                              "folder_creation_verified": True,
                              "mutual_registration_verified": True,
                              "registration_restart_verified": True,
                              "automatic_reconnect_verified": True,
                              "reconnected_at": disconnected_at,
                              "damaged_checkpoint_blocked": True,
                              "changed_source_same_size_mtime_blocked":True,"changed_source_paused_offset":changed_offset,
                              "failed_stage_and_checkpoint_preserved":True,"fresh_source_copy_sha256":new_mutable_digest,
                              "gui_http": 200}), flush=True)
            if browser_node:
                script = Path(__file__).with_name("mvp_browser.mjs")
                payload = {"origin": origins[0], "password": secret, "chrome": str(chrome),
                           "cert": str(root / "demo-a" / "demo.pem"), "profile": str(Path(local) / "browser"),
                           "screenshot": str(screenshot) if screenshot else None}
                subprocess.run([str(browser_node), str(script)], input=json.dumps(payload).encode(), check=True, timeout=60)
                assert hash_file(root / "demo-a" / "received" / "hello-demo-b.txt") == hash_file(root / "demo-b" / "fixtures" / "hello-demo-b.txt")
        except BaseException:
            for log in logs:
                if log.exists():
                    print(log.read_text(encoding="utf-8", errors="replace"))
            raise
        finally:
            for process in processes:
                if process is not None:
                    stop(process)
    print(json.dumps({"native_test_finished": True, "temporary_fixture_cleaned": True,
                      "synthetic_processes_stopped": True, "nas_connection": False}), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ntm", type=Path, required=True)
    parser.add_argument("--demo", type=Path, required=True)
    parser.add_argument("--browser-node", type=Path)
    parser.add_argument("--chrome", type=Path)
    parser.add_argument("--screenshot", type=Path)
    arguments = parser.parse_args()
    if bool(arguments.browser_node) != bool(arguments.chrome):
        parser.error("supply both --browser-node and --chrome for the browser test")
    run_mvp(arguments.ntm.resolve(), arguments.demo.resolve(), arguments.browser_node, arguments.chrome,
            arguments.screenshot)
