"""Upload synthetic PC files through actual local nodes and the Chrome GUI."""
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

CHUNK=1048576


def send_chunk(api,node,job_id,offset,data,digest=None,status=200,origin=None):
    url=api.origin+"/api/uploads/chunk?"+urllib.parse.urlencode({"node":node,"id":job_id,"offset":offset,
                         "sha256":digest or hashlib.sha256(data).hexdigest(),"receiver":getattr(api,"upload_receivers",{}).get(node,"f"*64)})
    request=urllib.request.Request(url,data,headers={"Origin":origin or api.origin,"Content-Type":"application/octet-stream"})
    try:
        response=api.session.open(request,timeout=20)
    except urllib.error.HTTPError as error:
        response=error
    with response:
        body=response.read()
        assert response.code==status,(response.code,status,body[:200])
        return json.loads(body)


def run(binary,demo,browser_node=None,chrome=None,screenshot=None):
    with tempfile.TemporaryDirectory(prefix="ntm-upload-test-") as local:
        root=Path(local)/"demo"
        ports=[free_port(),free_port()]
        while ports[0]==ports[1]: ports[1]=free_port()
        prepared=json.loads(subprocess.check_output([str(demo),"-binary",str(binary),"-dir",str(root),"-prepare-only",
                "-port-a",str(ports[0]),"-port-b",str(ports[1])],timeout=20))
        configs=list(map(Path,prepared["configs"]))
        pc=Path(local)/"pc-large.bin"
        browser_file=Path(local)/"pc-browser.bin"
        logout_file=Path(local)/"pc-logout.bin"
        logout_file.write_bytes(b"temporary logout fixture" * 90000)
        for file,blocks in [(pc,128),(browser_file,32)]:
            with file.open("xb") as output:
                block=bytes(range(256))*4096
                for _ in range(blocks): output.write(block)
                output.write(b"PC upload tail\r\n!")
            os.utime(file,ns=(1700000000123000000,1700000000123000000))
        digest=hash_file(pc)
        apis=[BrowserAPI(f"https://127.0.0.1:{port}",root/"demo-ca.pem") for port in ports]
        processes=[]
        try:
            for i in range(2):
                processes.append(start(binary,configs[i],Path(local)/f"node-{i}.log"))
                await_server(apis[i],processes[i])
            api=apis[0]
            begin={"target_node":"demo-b","target_share":"received","target_path":"archive","name":"PC 재개 & source.bin",
                   "size":pc.stat().st_size,"sha256":digest,"modified_at":"2023-11-14T22:13:20.123Z"}
            api.request("/api/uploads/begin",begin,status=401)
            send_chunk(api,"demo-b","a"*64,0,b"x",status=401)
            api.login(prepared["password"])
            api.upload_receivers={node:api.get("/api/uploads/target",node=node)["receiver_identity"] for node in ["demo-a","demo-b"]}
            begin["receiver_identity"]=api.upload_receivers["demo-b"]
            api.request("/api/uploads/begin",begin,status=403,origin="https://wrong.invalid")
            item=api.request("/api/uploads/begin",begin)
            job_id=item["spec"]["id"]
            send_chunk(api,"demo-b",job_id,0,b"x",status=403,origin="https://wrong.invalid")
            send_chunk(api,"demo-b",job_id,0,b"x"*(CHUNK+1),status=413)
            # The displayed rate must include time spent receiving the next
            # chunk, rather than measuring the local disk write alone.
            time.sleep(1.1)
            with pc.open("rb") as source:
                for offset in range(0,5*CHUNK,CHUNK):
                    data=source.read(CHUNK)
                    item=send_chunk(api,"demo-b",job_id,offset,data)
                    assert item["bytes"]==offset+len(data)
                    if offset==0: assert 0 < item["bytes_per_second"] <= CHUNK / 1.0
            paused=item["bytes"]
            assert paused==5*CHUNK
            destination=root/"demo-b"/"received"/"archive"/begin["name"]
            assert not destination.exists()
            stop(processes[1])
            processes[1]=start(binary,configs[1],Path(local)/"node-1.log")
            await_server(apis[1],processes[1])
            restored=next(job for job in api.get("/api/jobs",node="demo-b") if job["spec"]["id"]==job_id)
            assert restored["state"]=="paused" and restored["bytes"]==paused
            resumed=api.request("/api/uploads/begin",begin)
            assert resumed["spec"]["id"]==job_id and resumed["bytes"]==resumed["resumed_at"]==paused
            with pc.open("rb") as source:
                source.seek(paused)
                offset=paused
                while data:=source.read(CHUNK):
                    if offset==paused:
                        send_chunk(api,"demo-b",job_id,offset,data,digest="0"*64,status=409)
                    item=send_chunk(api,"demo-b",job_id,offset,data)
                    assert item["bytes"]==offset+len(data)
                    offset=item["bytes"]
            assert not destination.exists()
            completed=api.request("/api/uploads/finish",{"target_node":"demo-b","id":job_id,"receiver_identity":begin["receiver_identity"]})
            assert completed["state"]=="complete" and completed["bytes"]==pc.stat().st_size
            assert completed["source_meta"]["sha256"]==completed["received_sha256"]==digest==hash_file(destination)
            assert destination.stat().st_mtime_ns==pc.stat().st_mtime_ns==1700000000123000000
            assert completed["source_meta"]["modified_at"]==begin["modified_at"]
            api.request("/api/uploads/begin",begin,status=409)
            wrong={"target_node":"demo-a","target_share":"received","target_path":".","name":"wrong-full-hash.bin",
                   "size":3,"sha256":hashlib.sha256(b"xyz").hexdigest(),"receiver_identity":api.upload_receivers["demo-a"]}
            bad=api.request("/api/uploads/begin",wrong)
            send_chunk(api,"demo-a",bad["spec"]["id"],0,b"abc")
            api.request("/api/uploads/finish",{"target_node":"demo-a","id":bad["spec"]["id"],"receiver_identity":wrong["receiver_identity"]},status=409)
            assert not (root/"demo-a"/"received"/wrong["name"]).exists()
            api.job_action("demo-a",bad["spec"]["id"],"pause")
            gui_resume=0
            if browser_node:
                time.sleep(1.05)
                cfg=json.loads(configs[0].read_text(encoding="utf-8"))
                payload={"origin":api.origin,"password":prepared["password"],"cert":cfg["tls_cert"],"chrome":str(chrome),
                         "profile":str(Path(local)/"browser"),"uploadMode":True,"uploadFile":str(browser_file),
                         "uploadName":browser_file.name,"logoutFile":str(logout_file),"uploadModifiedMs":1700000000123,"screenshot":str(screenshot) if screenshot else None}
                subprocess.run([str(browser_node),str(Path(__file__).with_name("mvp_browser.mjs"))],
                               input=json.dumps(payload).encode(),check=True,timeout=90)
                uploaded=root/"demo-b"/"received"/browser_file.name
                assert hash_file(uploaded)==hash_file(browser_file)
                assert uploaded.stat().st_mtime_ns==browser_file.stat().st_mtime_ns==1700000000123000000
                left_upload=root/"demo-a"/"received"/browser_file.name
                assert hash_file(left_upload)==hash_file(browser_file)
                assert left_upload.stat().st_mtime_ns==browser_file.stat().st_mtime_ns
                left_job=next(job for job in api.get("/api/jobs",node="demo-a") if job["spec"].get("upload") and job["spec"]["name"]==browser_file.name)
                assert left_job["state"]=="complete" and left_job["received_sha256"]==hash_file(browser_file)
                assert not (root/"demo-a"/"received"/logout_file.name).exists()
                gui_job=next(job for job in api.get("/api/jobs",node="demo-b") if job["spec"].get("upload") and job["spec"]["name"]==browser_file.name)
                assert gui_job["state"]=="complete" and 0<gui_job["resumed_at"]<browser_file.stat().st_size
                gui_resume=gui_job["resumed_at"]
            stop(processes[1])
            processes[1]=start(binary,configs[1],Path(local)/"node-1.log")
            await_server(apis[1],processes[1])
            saved=next(job for job in api.get("/api/jobs",node="demo-b") if job["spec"]["id"]==job_id)
            assert saved["state"]=="complete" and saved["received_sha256"]==digest and hash_file(destination)==digest
            assert saved["source_meta"]["modified_at"]==begin["modified_at"] and destination.stat().st_mtime_ns==1700000000123000000
            assert hash_file(pc)==digest
            summary={"upload_bytes":pc.stat().st_size,"independent_sha256":digest,"receiver_restart_verified":True,
                     "paused_bytes":paused,"resumed_at":resumed["resumed_at"],"corrupt_chunk_blocked":True,
                     "whole_hash_mismatch_blocked":True,"existing_file_preserved":True,"source_unchanged":True,
                     "browser_tested":bool(browser_node),"browser_resumed_at":gui_resume,
                     "source_and_receiver_mtime_ns":destination.stat().st_mtime_ns,"browser_mtime_preserved":bool(browser_node)}
            summary["complete_upload_restored"]=True
        finally:
            import sys
            if sys.exc_info()[0] is not None:
                for log in Path(local).glob("node-*.log"):
                    print(log.read_text(encoding="utf-8",errors="replace")[-5000:],file=sys.stderr)
            for process in processes: stop(process)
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
    if bool(args.browser_node)!=bool(args.chrome): parser.error("supply both browser-node and chrome")
    run(args.ntm.resolve(),args.demo.resolve(),args.browser_node,args.chrome,args.screenshot)
