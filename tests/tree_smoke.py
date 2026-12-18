"""Copy a synthetic directory through two actual local HTTPS/mTLS node processes."""
import argparse
from collections import deque
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

from mvp_smoke import BrowserAPI, await_server, free_port, hash_file, start, stop, wait_for


def inventory(root):
    dirs, files = [], []
    pending = deque([root])
    while pending:
        current = pending.popleft()
        dirs.append(current.relative_to(root).as_posix())
        for entry in sorted(current.iterdir(), key=lambda item: item.name):
            if entry.is_dir():
                pending.append(entry)
            else:
                files.append({"path":entry.relative_to(root).as_posix(),"size":entry.stat().st_size,"sha256":hash_file(entry)})
    content = {"directories":dirs,"files":files}
    checksum = hashlib.sha256(json.dumps(content,ensure_ascii=False,separators=(",",":")).encode()).hexdigest()
    return content, checksum


def run(binary,demo,browser_node=None,chrome=None,screenshot=None,full_tree=False):
    with tempfile.TemporaryDirectory(prefix="ntm-folder-test-") as local:
        root = Path(local) / "demo"
        ports = [free_port(),free_port()]
        while ports[0] == ports[1]:
            ports[1] = free_port()
        prepared = json.loads(subprocess.check_output([str(demo),"-binary",str(binary),"-dir",str(root),"-prepare-only",
                        "-port-a",str(ports[0]),"-port-b",str(ports[1])],timeout=20))
        configs = list(map(Path,prepared["configs"]))
        source = root / "demo-a" / "fixtures" / "tree-fixture"
        destination = root / "demo-b" / "received" / "tree-fixture"
        for relative in ["empty","nested/deep","한글"]:
            (source / relative).mkdir(parents=True)
        (source / "a-small.txt").write_text("synthetic first file\n",encoding="utf-8")
        with (source / "b-large.bin").open("xb") as large:
            block = bytes(range(256)) * 4096
            for _ in range(128):
                large.write(block)
            large.write(b"unaligned tail\r\n!")
        (source / "nested" / "deep" / "zero.bin").write_bytes(b"")
        (source / "한글" / "글.txt").write_text("합성 파일 내용\n",encoding="utf-8")
        if full_tree:
            # Five directories (including the root) and 507 files.
            for i in range(503):
                (source / "nested" / f"file-{i:04}.txt").write_text(f"synthetic entry {i}\n", encoding="utf-8")
        gui_source = source.parent / "gui-tree"
        (gui_source / "empty").mkdir(parents=True)
        (gui_source / "small.txt").write_bytes(b"folder copied from the actual Chrome UI\n")
        for i, file in enumerate(sorted(source.rglob("*"))):
            if file.is_file():
                timestamp = 1700000000123456700 + i * 100
                os.utime(file, ns=(timestamp, timestamp))
        expected_times = {file.relative_to(source).as_posix():file.stat().st_mtime_ns for file in source.rglob("*") if file.is_file()}
        expected,expected_checksum = inventory(source)
        apis = [BrowserAPI(f"https://127.0.0.1:{port}",root/"demo-ca.pem") for port in ports]
        logs = [Path(local)/f"node-{i}.log" for i in range(2)]
        processes = []
        try:
            for i in range(2):
                processes.append(start(binary,configs[i],logs[i]))
                await_server(apis[i],processes[i])
                apis[i].login(prepared["password"])
            api = apis[0]
            copy = {"source":{"node":"demo-a","share":"fixtures","path":"tree-fixture"},
                    "target_node":"demo-b","target_share":"received","directory":True}
            if full_tree:
                extra = source / "overflow.txt"
                extra.write_bytes(b"over the supported entry count")
                overflow = api.request("/api/jobs", {**copy, "name": "over-limit"})["spec"]["id"]
                def overflow_result():
                    item = next(job for job in api.get("/api/jobs", node="demo-b") if job["spec"]["id"] == overflow)
                    assert item["state"] != "complete"
                    return item if item["state"] == "failed" else None

                rejected = wait_for(overflow_result)
                assert "512개 항목" in rejected["reason"], rejected["reason"]
                assert rejected["bytes"] == 0 and not destination.with_name("over-limit").exists()
                assert extra.read_bytes() == b"over the supported entry count"
                extra.unlink()
            job_id = api.request("/api/jobs",copy)["spec"]["id"]
            def current():
                return next(job for job in api.get("/api/jobs",node="demo-b") if job["spec"]["id"]==job_id)
            def copying():
                item = current()
                assert item["state"] not in ["failed","complete"],item.get("reason","finished before interruption")
                return item["bytes"]>1048576 and item.get("tree",{}).get("verified",0)>=1
            wait_for(copying)
            api.job_action("demo-b",job_id,"pause")
            wait_for(lambda:current()["state"]=="paused")
            paused = current()["bytes"]
            assert 0 < paused < sum(file["size"] for file in expected["files"])
            assert not (destination / "b-large.bin").exists()
            stop(processes[1])
            processes[1] = start(binary,configs[1],logs[1])
            await_server(apis[1],processes[1])
            assert current()["state"]=="paused"
            api.job_action("demo-b",job_id,"resume")
            def complete():
                item = current()
                assert item["state"]!="failed",item.get("reason")
                return item if item["state"]=="complete" else None
            completed = wait_for(complete,180 if full_tree else 60)
            assert completed["resumed_at"]==paused,(completed["resumed_at"],paused)
            actual,actual_checksum = inventory(destination)
            assert {file.relative_to(destination).as_posix():file.stat().st_mtime_ns for file in destination.rglob("*") if file.is_file()} == expected_times
            assert actual==expected and actual_checksum==expected_checksum==completed["tree"]["manifest_sha256"]
            assert completed["tree"]["verified"]==completed["tree"]["files"]==len(expected["files"])
            api.request("/api/jobs",copy,status=409)
            assert inventory(destination)==(expected,expected_checksum)
            if browser_node:
                time.sleep(1.05)
                cfg = json.loads(configs[0].read_text(encoding="utf-8"))
                payload = {"origin":apis[0].origin,"password":prepared["password"],"cert":cfg["tls_cert"],
                           "chrome":str(chrome),"profile":str(Path(local)/"browser"),"treeMode":True,
                           "screenshot":str(screenshot) if screenshot else None}
                subprocess.run([str(browser_node),str(Path(__file__).with_name("mvp_browser.mjs"))],
                               input=json.dumps(payload).encode(),check=True,timeout=60)
                assert inventory(gui_source)==inventory(root/"demo-b"/"received"/"gui-tree")
            assert inventory(source)==(expected,expected_checksum)
            summary = {"local_processes":2,"directory_copy":True,"files":len(expected["files"]),"directories_including_root":len(expected["directories"]),
                       "bytes":completed["bytes"],"paused_bytes":paused,"resumed_at":completed["resumed_at"],
                       "independent_file_sha256":True,"manifest_sha256":expected_checksum,"restart_verified":True,
                       "empty_directory_preserved":True,"existing_target_preserved":True,"source_unchanged":True,
                       "file_modification_times_preserved":True,
                       "browser_tested":bool(browser_node),"entry_overflow_rejected":full_tree}
        finally:
            for process in processes:
                stop(process)
    summary["temporary_fixture_cleaned"] = True
    print(json.dumps(summary),flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ntm",type=Path,required=True)
    parser.add_argument("--demo",type=Path,required=True)
    parser.add_argument("--browser-node",type=Path)
    parser.add_argument("--chrome",type=Path)
    parser.add_argument("--screenshot",type=Path)
    parser.add_argument("--full-tree",action="store_true",help="exercise the 512-entry limit and reject one additional entry")
    args = parser.parse_args()
    if bool(args.browser_node)!=bool(args.chrome):
        parser.error("supply both browser-node and chrome")
    run(args.ntm.resolve(),args.demo.resolve(),args.browser_node,args.chrome,args.screenshot,args.full_tree)
