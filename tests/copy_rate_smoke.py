"""Real local HTTPS/mTLS copies and Chrome UI, never NAS or Docker."""
import argparse
from contextlib import closing
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import time

from mvp_smoke import BrowserAPI,await_server,free_port,hash_file,start,stop,wait_for


def run(binary,demo,browser_node,chrome,screenshot=None,all_jobs=False,transfer_estimates=False,request_recovery=False,receipt_proofs=False,folder_readiness_proofs=False):
    with tempfile.TemporaryDirectory(prefix='ntm-rate-test-',dir=os.environ.get('LOCALAPPDATA')) as local:
        root=Path(local)/'demo'
        ports=[free_port(),free_port()]
        while ports[0]==ports[1]:ports[1]=free_port()
        info=json.loads(subprocess.check_output([str(demo),'-binary',str(binary),'-dir',str(root),'-prepare-only',
                         '-port-a',str(ports[0]),'-port-b',str(ports[1])],timeout=20))
        source=root/'demo-a'/'fixtures'/'rate-file.bin';target=root/'demo-b'/'received'/source.name
        source.write_bytes(bytes(range(256))*16384+b'synthetic bytes!!')
        os.utime(source,ns=(1700000000123456700,)*2)
        source_hash=hash_file(source)
        sentinel=root/'demo-b'/'received'/'preexisting.txt';sentinel.write_bytes(b'preserve existing destination')
        sentinel_hash=hash_file(sentinel)
        processes=[]
        replay_request=None
        env={**os.environ,'GOMAXPROCS':'1','GOMEMLIMIT':'128MiB'}
        def launch():
            for i in range(2):
                process=start(binary,Path(info['configs'][i]),Path(local)/f'node-{i}.log',env=env)
                processes.append(process)
                await_server(BrowserAPI(f'https://127.0.0.1:{ports[i]}',root/'demo-ca.pem'),process)
        def browser(stage):
            options={'origin':f'https://127.0.0.1:{ports[0]}','password':info['password'],'chrome':str(chrome),
                     'cert':str(root/'demo-a'/'demo.pem'),'profile':str(Path(local)/('browser-'+stage)),
                     'copyRateMode':True,'copyRateStage':stage,'jobTargetAllView':all_jobs,'screenshot':str(screenshot) if screenshot else None,
                     'transferEstimates':transfer_estimates,
                     'receiptProofs':receipt_proofs,
                     'folderReadinessProofs':folder_readiness_proofs,
                     'receiptScreenshot':str(screenshot.with_stem(screenshot.stem+'-receipt')) if screenshot and receipt_proofs else None,
                     'requestRecovery':request_recovery,'replayRequest':replay_request if stage=='resume' else None,
                     'recoveryScreenshot':str(screenshot.with_stem(screenshot.stem+'-recovery')) if screenshot and stage=='pause' and request_recovery else None,
                     'runningScreenshot':str(screenshot.with_stem(screenshot.stem+'-running')) if screenshot and stage=='pause' and transfer_estimates else None}
            result=subprocess.run([str(browser_node),str(Path(__file__).with_name('mvp_browser.mjs'))],
                                  input=json.dumps(options).encode(),capture_output=True,timeout=50)
            if result.returncode:raise AssertionError(result.stdout.decode(errors='replace')+result.stderr.decode(errors='replace'))
            return json.loads(result.stdout.decode().strip().splitlines()[-1])
        try:
            launch();paused=browser('pause')
            replay_request=paused.pop('replay_request',None)
            if request_recovery:assert replay_request and paused['lostReplyRecoveredWithoutDuplicate']
            assert not target.exists() and paused['rate']==1000000
            for process in processes:stop(process)
            processes.clear()
            with closing(sqlite3.connect(root/'demo-b'/'state'/'jobs.sqlite')) as db:
                assert db.execute('PRAGMA integrity_check').fetchone()==('ok',)
                saved=json.loads(db.execute('SELECT record FROM jobs WHERE id=?',(paused['id'],)).fetchone()[0])
                assert saved['spec']['max_bytes_per_second']==1000000 and saved['state']=='paused'
            launch();resumed=browser('resume')
            if request_recovery:assert resumed['sameRequestAfterRestartVerified']
            assert resumed['id']==paused['id'] and resumed['resumed_at']==paused['bytes']
            remaining=source.stat().st_size-paused['bytes']
            assert resumed['elapsed_seconds']>=remaining/1000000-.08
            assert hash_file(target)==source_hash==resumed['sha256'] and hash_file(source)==source_hash
            if receipt_proofs:assert resumed['received_sha256']==source_hash
            assert source.stat().st_mtime_ns==target.stat().st_mtime_ns
            # The reverse direction uses the same engine, with one pacer over
            # multiple small files. Existing destinations must remain intact.
            folder=root/'demo-b'/'fixtures'/'rate-folder';folder.mkdir()
            for i in range(32):(folder/f'{i}.bin').write_bytes(bytes([i])*131072)
            api=BrowserAPI(f'https://127.0.0.1:{ports[0]}',root/'demo-ca.pem');api.login(info['password'])
            started=time.monotonic()
            job=api.request('/api/jobs',{'source':{'node':'demo-b','share':'fixtures','path':'rate-folder'},
                            'target_node':'demo-a','target_share':'received','directory':True,'max_bytes_per_second':1<<20})
            folder_rates=[]
            def completed():
                item=next(row for row in api.get('/api/jobs',node='demo-a') if row['spec']['id']==job['spec']['id'])
                if item['state']=='failed':raise AssertionError(item)
                if item['state']=='running' and item['bytes_per_second']>0 and (not folder_rates or folder_rates[-1]!=item['bytes_per_second']):
                    folder_rates.append(item['bytes_per_second'])
                return item if item['state']=='complete' else None
            final=wait_for(completed,15);folder_seconds=time.monotonic()-started
            assert folder_seconds>=4.0 and final['tree']['verified']==32 and folder_rates
            folder_hashes={}
            for file in folder.iterdir():
                digest=hash_file(file)
                assert hash_file(root/'demo-a'/'received'/'rate-folder'/file.name)==digest
                folder_hashes[file.name]=digest
            assert hash_file(sentinel)==sentinel_hash
            api.request('/api/jobs',{'source':{'node':'demo-a','share':'fixtures','path':source.name},
                        'target_node':'demo-b','target_share':'received','max_bytes_per_second':1<<20},status=409)
            assert hash_file(target)==source_hash
            if receipt_proofs:
                # Restart completed jobs too, proving the checksum pair was
                # durably stored rather than supplied by a live worker only.
                for process in processes:stop(process)
                processes.clear();launch()
                proof_api=BrowserAPI(f'https://127.0.0.1:{ports[0]}',root/'demo-ca.pem');proof_api.login(info['password'])
                saved=next(row for row in proof_api.get('/api/jobs',node='demo-b') if row['spec']['id']==resumed['id'])
                assert saved['state']=='complete' and saved['received_sha256']==saved['source_meta']['sha256']==source_hash
                assert hash_file(target)==source_hash
                proof_api.request('/api/logout',{})
            summary={'native_nodes':2,'browser_pause':paused,'browser_resume':resumed,'file_bytes':source.stat().st_size,
                     'independent_sha256':source_hash,'remaining_bytes':remaining,'resume_minimum_seconds':remaining/1000000,
                     'folder_reverse_bytes':4<<20,'folder_reverse_seconds':folder_seconds,'folder_rates':folder_rates,'folder_hashes':folder_hashes,
                     'sqlite_integrity':'ok','both_nodes_restarted':True,'modification_time_preserved':True,
                     'existing_targets_preserved':True,'nas_connection':False}
            if receipt_proofs:summary.update(receiver_checksum_persisted_after_completed_restart=True,
                receiver_SHA256=source_hash,actual_Chrome_checksum_pair=True,legacy_and_mismatch_DOM_fixtures_rejected=True)
            if folder_readiness_proofs:summary.update(actual_ready_folder_enables_copy=True,
                legacy_listing_readable_without_write_controls=True,unready_states_DOM_fixtures_disable_actions=True)
        finally:
            for process in processes:stop(process)
    summary['temporary_fixture_cleaned']=True
    print(json.dumps(summary),flush=True)


if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    for name in ('ntm','demo','browser-node','chrome'):parser.add_argument('--'+name,type=Path,required=True)
    parser.add_argument('--screenshot',type=Path)
    parser.add_argument('--all-jobs',action='store_true')
    parser.add_argument('--transfer-estimates',action='store_true')
    parser.add_argument('--request-recovery',action='store_true')
    parser.add_argument('--receipt-proofs',action='store_true')
    parser.add_argument('--folder-readiness-proofs',action='store_true')
    args=parser.parse_args()
    run(args.ntm.resolve(),args.demo.resolve(),args.browser_node,args.chrome,args.screenshot,args.all_jobs,args.transfer_estimates,args.request_recovery,args.receipt_proofs,args.folder_readiness_proofs)
