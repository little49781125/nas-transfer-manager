"""Copy a synthetic >4GiB file and resume beyond the 32-bit boundary on local nodes."""
import argparse
from contextlib import closing
import ctypes
from ctypes import wintypes
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import tempfile
import time

from mvp_smoke import BrowserAPI,await_server,free_port,hash_file,start,stop

CHUNK=1<<20
BOUNDARY=1<<32
SIZE=BOUNDARY+256*CHUNK+17
STAMP=1700000000123456700


def process_metrics(process):
    if os.name!="nt":return {"cpu_seconds":None,"peak_working_set_bytes":None}
    class Counters(ctypes.Structure):
        _fields_=[("cb",wintypes.DWORD),("PageFaultCount",wintypes.DWORD)]+[(name,ctypes.c_size_t) for name in
            ("PeakWorkingSetSize","WorkingSetSize","QuotaPeakPagedPoolUsage","QuotaPagedPoolUsage",
             "QuotaPeakNonPagedPoolUsage","QuotaNonPagedPoolUsage","PagefileUsage","PeakPagefileUsage")]
    psapi=ctypes.WinDLL("psapi",use_last_error=True)
    kernel=ctypes.WinDLL("kernel32",use_last_error=True)
    psapi.GetProcessMemoryInfo.argtypes=[wintypes.HANDLE,ctypes.POINTER(Counters),wintypes.DWORD]
    psapi.GetProcessMemoryInfo.restype=wintypes.BOOL
    kernel.GetProcessTimes.argtypes=[wintypes.HANDLE,*([ctypes.POINTER(wintypes.FILETIME)]*4)]
    kernel.GetProcessTimes.restype=wintypes.BOOL
    memory=Counters();memory.cb=ctypes.sizeof(memory)
    times=[wintypes.FILETIME() for _ in range(4)]
    handle=wintypes.HANDLE(int(process._handle))
    if not psapi.GetProcessMemoryInfo(handle,ctypes.byref(memory),memory.cb):raise ctypes.WinError(ctypes.get_last_error())
    if not kernel.GetProcessTimes(handle,*[ctypes.byref(value) for value in times]):raise ctypes.WinError(ctypes.get_last_error())
    ticks=lambda value:(value.dwHighDateTime<<32)|value.dwLowDateTime
    return {"cpu_seconds":round((ticks(times[2])+ticks(times[3]))/10000000,6),
            "peak_working_set_bytes":memory.PeakWorkingSetSize}


def run(binary,demo,timeout,crash_receiver=False):
    started=time.monotonic();deadline=started+timeout
    base=Path(os.environ["LOCALAPPDATA"]) if os.name=="nt" else Path(tempfile.gettempdir())
    required=max(16<<30,2*SIZE+(2<<30))
    free=shutil.disk_usage(base).free
    if free<required:raise RuntimeError("Not enough free space for the bounded synthetic fixture")
    env={**os.environ,"GOMAXPROCS":"1","GOMEMLIMIT":"128MiB"}
    def check_deadline():
        if time.monotonic()>=deadline:raise TimeoutError("Local large-file test deadline")
    def emit(phase,**fields):
        print(json.dumps({"phase":phase,"elapsed_seconds":round(time.monotonic()-started,3),**fields}),flush=True)
    with tempfile.TemporaryDirectory(prefix="ntm-large-file-test-",dir=base) as local:
        root=Path(local)/"demo"
        ports=[free_port(),free_port()]
        while ports[0]==ports[1]:ports[1]=free_port()
        info=json.loads(subprocess.check_output([str(demo),"-binary",str(binary),"-dir",str(root),"-prepare-only",
            "-port-a",str(ports[0]),"-port-b",str(ports[1])],timeout=20))
        configs=list(map(Path,info["configs"]))
        original=root/"demo-a"/"fixtures"/"over-four-gib.bin"
        received=root/"demo-b"/"received"/original.name
        block=bytes(range(256))*4096
        expected=hashlib.sha256()
        emit("create_fixture",bytes=SIZE,minimum_free_bytes=required,observed_free_bytes=free)
        with original.open("xb") as output:
            for index in range(SIZE//CHUNK):
                check_deadline()
                data=index.to_bytes(4,"little")+block[4:]
                output.write(data);expected.update(data)
            tail=b"unaligned-tail-17"
            assert len(tail)==17
            output.write(tail);expected.update(tail)
            output.flush();os.fsync(output.fileno())
        digest=expected.hexdigest()
        os.utime(original,ns=(STAMP,STAMP))
        assert original.stat().st_size==SIZE and original.stat().st_mtime_ns==STAMP
        origins=[f"https://127.0.0.1:{port}" for port in ports]
        ca=root/"demo-ca.pem"
        processes=[];metrics=[]
        apis=[BrowserAPI(origin,ca) for origin in origins]
        try:
            for i in range(2):
                process=start(binary,configs[i],Path(local)/f"node-{i}.log",env=env)
                processes.append(process);await_server(apis[i],process);assert apis[i].login(info["password"])
            assert apis[0].get("/api/peers/status",node="demo-b")["state"]=="connected"
            spec={"source":{"node":"demo-a","share":"fixtures","path":original.name},
                  "target_node":"demo-b","target_share":"received"}
            if crash_receiver:
                spec["max_bytes_per_second"] = 128 << 20
            job_id=apis[0].request("/api/jobs",spec)["spec"]["id"]
            def current():
                check_deadline()
                row=next(row for row in apis[0].get("/api/jobs",node="demo-b") if row["spec"]["id"]==job_id)
                if row["state"]=="failed":raise AssertionError(row.get("reason","large-file transfer failed"))
                return row
            last=0
            while True:
                item=current()
                if time.monotonic()-last>=5:
                    emit("transferring",bytes=item["bytes"],total=SIZE);last=time.monotonic()
                if item["bytes"]>=BOUNDARY:break
                assert item["state"]!="complete","Transfer completed before the planned interruption"
                time.sleep(.1)
            stage=root/"demo-b"/"received"/".ntm-stage"/(job_id+".bin")
            checkpoint=root/"demo-b"/"state"/job_id/"chunks"
            restart_nodes = (1,) if crash_receiver else (0, 1)
            if crash_receiver:
                # Kill an active receiver without a Pause request. The SQLite
                # progress row can lag the fsynced chunk log after a crash.
                assert item["state"] == "running"
                metrics.append({"role":"receiver","incarnation":1,**process_metrics(processes[1])})
                stop(processes[1])
                paused = checkpoint.stat().st_size // 32 * CHUNK
            else:
                apis[0].job_action("demo-b",job_id,"pause")
                while current()["state"]!="paused":time.sleep(.05)
                paused=current()["bytes"]
            assert BOUNDARY<=paused<SIZE and not received.exists()
            stage_id=(stage.stat().st_dev,stage.stat().st_ino)
            assert stage.stat().st_size>=paused
            prefix=checkpoint.read_bytes()
            assert len(prefix)==(paused//CHUNK)*32
            database=root/"demo-b"/"state"/"jobs.sqlite"
            with closing(sqlite3.connect(database.as_uri()+"?mode=ro",uri=True)) as db:
                saved=json.loads(db.execute("SELECT record FROM jobs WHERE id=?",(job_id,)).fetchone()[0])
                if crash_receiver:
                    assert saved["state"] == "running" and 0 < saved["bytes"] <= paused
                else:
                    assert saved["state"] == "paused" and saved["bytes"] == paused
                assert db.execute("PRAGMA integrity_check").fetchall()==[("ok",)]
            emit("crashed_beyond_4gib" if crash_receiver else "paused_beyond_4gib",bytes=paused,checkpoint_bytes=len(prefix))
            if not crash_receiver:
                for i,process in enumerate(processes):
                    metrics.append({"role":"source" if i==0 else "receiver","incarnation":1,**process_metrics(process)})
                    stop(process)
            for i in restart_nodes:
                processes[i]=start(binary,configs[i],Path(local)/f"node-{i}.log",env=env)
                apis[i]=BrowserAPI(origins[i],ca);await_server(apis[i],processes[i]);assert apis[i].login(info["password"])
            assert current()["state"]=="paused" and current()["bytes"]==saved["bytes"]
            assert (stage.stat().st_dev,stage.stat().st_ino)==stage_id and checkpoint.read_bytes()==prefix
            apis[0].job_action("demo-b",job_id,"resume")
            while True:
                item=current()
                if time.monotonic()-last>=5:
                    emit("resuming",bytes=item["bytes"],resumed_at=item["resumed_at"],total=SIZE);last=time.monotonic()
                if item["state"]=="complete":break
                time.sleep(.1)
            assert item["resumed_at"]==paused and item["bytes"]==SIZE
            assert item["source_meta"]["sha256"]==item["received_sha256"]==digest
            final_checkpoint=checkpoint.read_bytes()
            assert final_checkpoint.startswith(prefix) and len(final_checkpoint)==((SIZE+CHUNK-1)//CHUNK)*32
            assert received.stat().st_ino==stage_id[1] and received.stat().st_dev==stage_id[0]
            apis[0].request("/api/jobs",spec,status=409)
            emit("independent_hash_verification",bytes=SIZE)
            assert hash_file(original)==hash_file(received)==digest
            assert original.stat().st_mtime_ns==received.stat().st_mtime_ns==STAMP
            assert original.stat().st_size==received.stat().st_size==SIZE
            for i,process in enumerate(processes):
                metrics.append({"role":"source" if i==0 else "receiver","incarnation":2 if i in restart_nodes else 1,
                                **process_metrics(process)})
            summary={"bytes":SIZE,"sha256":digest,"paused_bytes":paused,"resumed_at":item["resumed_at"],
                     "same_staged_inode":True,"checkpoint_prefix_preserved":True,"both_processes_restarted":not crash_receiver,
                     "receiver_killed_during_copy":crash_receiver,"sqlite_record_state":saved["state"],
                     "sqlite_progress_bytes":saved["bytes"],
                     "sqlite_paused_record_verified":not crash_receiver,"modification_time_ns":STAMP,"modification_time_preserved":True,
                     "existing_destination_preserved":True,"source_preserved":True,"configured_gomaxprocs":1,
                     "configured_gomemlimit":"128MiB","windows_process_metrics":metrics,
                     "native_binary_sha256":hash_file(binary),"nas_connection":False}
        except BaseException:
            for logfile in Path(local).glob("node-*.log"):
                print(logfile.read_text(encoding="utf-8",errors="replace")[-4000:])
            raise
        finally:
            for process in processes:stop(process)
    summary["temporary_fixture_cleaned"]=True
    summary["wall_seconds"]=round(time.monotonic()-started,3)
    print(json.dumps({"result":summary}),flush=True)


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ntm",type=Path,required=True)
    parser.add_argument("--demo",type=Path,required=True)
    parser.add_argument("--timeout",type=int,default=600)
    parser.add_argument("--crash-receiver",action="store_true",help="kill the active receiver without requesting Pause")
    args=parser.parse_args()
    if not 60<=args.timeout<=900:parser.error("timeout must be 60–900 seconds")
    run(args.ntm.resolve(),args.demo.resolve(),args.timeout,args.crash_receiver)
