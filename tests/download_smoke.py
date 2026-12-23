"""Exercise authenticated local/remote downloads through real local node processes."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

from mvp_smoke import BrowserAPI, await_server, free_port, hash_file, start, stop


def fetch(api,node,relative,headers=None,method="GET",expected=200):
    url=api.origin+"/api/download?"+urllib.parse.urlencode({"node":node,"share":"fixtures","path":relative})
    request=urllib.request.Request(url,headers=headers or {},method=method)
    try:
        response=api.session.open(request,timeout=20)
    except urllib.error.HTTPError as error:
        response=error
    with response:
        data=response.read()
        assert response.code==expected,(response.code,expected,data[:100])
        return response.headers,data


def run(binary,demo,browser_node=None,chrome=None,screenshot=None):
    with tempfile.TemporaryDirectory(prefix="ntm-download-test-") as local:
        root=Path(local)/"demo"
        ports=[free_port(),free_port()]
        while ports[0]==ports[1]:
            ports[1]=free_port()
        prepared=json.loads(subprocess.check_output([str(demo),"-binary",str(binary),"-dir",str(root),"-prepare-only",
                "-port-a",str(ports[0]),"-port-b",str(ports[1])],timeout=20))
        configs=list(map(Path,prepared["configs"]))
        relative="nested/자료 & sample.bin"
        if browser_node:
            large = root / "demo-a" / "fixtures" / "large-list"
            large.mkdir()
            for index in range(510):
                (large / f"item-{index:04}.txt").touch()
            (root / "demo-a" / "fixtures" / ("long-name-" + "a" * 100 + ".txt")).touch()
            for name in ("drag-root.txt", "drag-folder.txt", "drag-existing.txt", "drag-mouse.txt"):
                (root / "demo-a" / "fixtures" / name).write_bytes(("synthetic source " + name).encode())
            (root / "demo-b" / "fixtures" / "drag-reverse.txt").write_bytes(b"synthetic reverse drag")
            (root / "demo-b" / "fixtures" / "drag-right.txt").write_bytes(b"synthetic right to left drag")
            for name in ("drag-multi-a.txt", "drag-multi-b.txt", "right-guard.txt", "drag-mobile.txt", "right-folder.txt"):
                (root / "demo-b" / "fixtures" / name).write_bytes(("synthetic reverse " + name).encode())
            (root / "demo-a" / "received" / "right-guard.txt").write_bytes(b"preserve reverse destination")
            tree = root / "demo-a" / "fixtures" / "drag-tree"
            tree.mkdir()
            (tree / "child.txt").write_bytes(b"synthetic folder copy")
            (root / "demo-b" / "received" / "drag-existing.txt").write_bytes(b"preserve existing file")
        for name, data, modified in [("sort-small.bin", b"a", 1700000000), ("sort-large.bin", b"abcd", 1700000300)]:
            fixture = root / "demo-a" / "fixtures" / name
            fixture.write_bytes(data)
            os.utime(fixture, (modified, modified))
        sources=[]
        for i,node in enumerate(["demo-a","demo-b"]):
            source=root/node/"fixtures"/relative
            source.parent.mkdir()
            source.write_bytes(bytes(range(256))*(32768-i)+b"synthetic tail\r\n!")
            sources.append(source)
        apis=[BrowserAPI(f"https://127.0.0.1:{port}",root/"demo-ca.pem") for port in ports]
        processes=[]
        try:
            for i in range(2):
                processes.append(start(binary,configs[i],Path(local)/f"node-{i}.log"))
                await_server(apis[i],processes[i])
            api=apis[0]
            fetch(api,"demo-a",relative,expected=401)
            api.request("/peer/download?share=fixtures&path=hello-demo-a.txt",status=403)
            api.login(prepared["password"])
            hashes=[]
            for i,node in enumerate(["demo-a","demo-b"]):
                header,data=fetch(api,node,relative)
                expected=sources[i].read_bytes()
                digest=hashlib.sha256(data).hexdigest()
                assert digest==hash_file(sources[i]) and data==expected
                hashes.append(digest)
                assert header["Content-Type"]=="application/octet-stream" and header["Content-Disposition"].startswith("attachment;")
                assert "filename*=" in header["Content-Disposition"] and header["X-Content-Type-Options"]=="nosniff"
                assert header["Cache-Control"]=="no-store" and not header.get("Last-Modified")
                assert header["ETag"].startswith('W/"')
                ranged,slice_data=fetch(api,node,relative,{"Range":"bytes=1048570-1048601"},expected=206)
                assert slice_data==expected[1048570:1048602] and ranged["Content-Range"]==f"bytes 1048570-1048601/{len(expected)}"
                _,tail=fetch(api,node,relative,{"Range":"bytes=-17"},expected=206)
                assert tail==expected[-17:]
                _,not_modified=fetch(api,node,relative,{"If-None-Match":header["ETag"]},expected=304)
                assert not not_modified
                _,restart=fetch(api,node,relative,{"Range":"bytes=100-","If-Range":header["ETag"]})
                assert restart==expected
                heads,body=fetch(api,node,relative,method="HEAD")
                assert not body and int(heads["Content-Length"])==len(expected)
                fetch(api,node,relative,{"Range":"bytes=999999999-"},expected=416)
                fetch(api,node,relative,{"Range":"bytes=0-1,3-4"},expected=400)
                listing=api.request("/api/files?"+urllib.parse.urlencode({"node":node,"share":"fixtures","path":"nested"}))
                assert listing["entries"][0]["modified_at"]
            fetch(api,"demo-a","../outside",expected=400)
            fetch(api,"demo-a",".ntm-stage/secret",expected=400)
            fetch(api,"demo-a","nested",expected=403)
            if browser_node:
                time.sleep(1.05)
                downloads=Path(local)/"downloads"
                downloads.mkdir()
                cfg=json.loads(configs[0].read_text(encoding="utf-8"))
                expected_text={node:(root/node/"fixtures"/f"hello-{node}.txt").read_text(encoding="utf-8") for node in ["demo-a","demo-b"]}
                payload={"origin":api.origin,"password":prepared["password"],"cert":cfg["tls_cert"],"chrome":str(chrome),
                         "profile":str(Path(local)/"browser"),"downloadMode":True,"downloadDirectory":str(downloads),
                         "downloadExpected":expected_text,"screenshot":str(screenshot) if screenshot else None}
                subprocess.run([str(browser_node),str(Path(__file__).with_name("mvp_browser.mjs"))],
                               input=json.dumps(payload).encode(),check=True,timeout=60)
                for node in ["demo-a","demo-b"]:
                    assert hash_file(downloads/f"hello-{node}.txt")==hash_file(root/node/"fixtures"/f"hello-{node}.txt")
                assert hash_file(downloads/"drag-right.txt")==hash_file(root/"demo-b"/"fixtures"/"drag-right.txt")
                assert hash_file(root / "demo-b" / "received" / "hello-demo-b.txt") == hash_file(root / "demo-b" / "fixtures" / "hello-demo-b.txt")
                assert hash_file(root / "demo-a" / "fixtures" / "drag-root.txt") == hash_file(root / "demo-b" / "received" / "drag-root.txt")
                assert hash_file(root / "demo-a" / "fixtures" / "drag-folder.txt") == hash_file(root / "demo-b" / "received" / "archive" / "drag-folder.txt")
                assert hash_file(root / "demo-a" / "fixtures" / "drag-mouse.txt") == hash_file(root / "demo-b" / "received" / "drag-mouse.txt")
                assert hash_file(root / "demo-b" / "fixtures" / "drag-reverse.txt") == hash_file(root / "demo-a" / "received" / "drag-reverse.txt")
                assert hash_file(root / "demo-b" / "fixtures" / "drag-right.txt") == hash_file(root / "demo-a" / "received" / "drag-right.txt")
                for name in ("drag-multi-a.txt", "drag-multi-b.txt", "drag-mobile.txt"):
                    assert hash_file(root / "demo-b" / "fixtures" / name) == hash_file(root / "demo-a" / "received" / name)
                assert hash_file(root / "demo-b" / "fixtures" / "right-folder.txt") == hash_file(root / "demo-a" / "received" / "archive" / "right-folder.txt")
                assert (root / "demo-a" / "received" / "right-guard.txt").read_bytes() == b"preserve reverse destination"
                assert hash_file(root / "demo-a" / "fixtures" / "drag-tree" / "child.txt") == hash_file(root / "demo-b" / "received" / "drag-tree" / "child.txt")
                assert (root / "demo-b" / "received" / "drag-existing.txt").read_bytes() == b"preserve existing file"
            assert [hash_file(source) for source in sources]==hashes
            summary={"local_and_remote_download":True,"downloaded_sha256":hashes,"single_range_verified":True,
                     "weak_if_range_restarts_full_response":True,"head_and_conditional_verified":True,
                     "authentication_and_path_denial":True,"unicode_attachment_filename":True,
                     "source_unchanged":True,"browser_tested":bool(browser_node),
                     "drag_copy_hashes_verified":bool(browser_node),"existing_drag_target_preserved":bool(browser_node)}
        finally:
            for process in processes:
                stop(process)
    summary["temporary_fixture_cleaned"]=True
    print(json.dumps(summary),flush=True)


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ntm",type=Path,required=True)
    parser.add_argument("--demo",type=Path,required=True)
    parser.add_argument("--browser-node",type=Path)
    parser.add_argument("--chrome",type=Path)
    parser.add_argument("--screenshot",type=Path)
    args=parser.parse_args()
    if bool(args.browser_node)!=bool(args.chrome):
        parser.error("supply both browser-node and chrome")
    run(args.ntm.resolve(),args.demo.resolve(),args.browser_node,args.chrome,args.screenshot)
