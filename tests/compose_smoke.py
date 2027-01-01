"""Public Compose clean-install/restart test; disposable PC resources only.

No NAS mode, host-data bind mounts, registry push, existing service changes,
privileged/root service or unlabelled cleanup. Keep the built image afterwards.
"""
import argparse
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import shutil
import ssl
import subprocess
import time
import urllib.request
import urllib.parse

from mvp_smoke import BrowserAPI,free_port,wait_for
from upload_smoke import send_chunk

ROOT=Path(__file__).resolve().parents[1]
CHUNK=1<<20
STAMP='2023-11-14T22:13:20.123Z'


def run(image):
    docker=shutil.which('docker') or str(Path(os.environ.get('LOCALAPPDATA',''))/'Programs/DockerDesktop/resources/bin/docker.exe')
    assert Path(docker).is_file(),'Docker CLI required'
    endpoint=['--host','npipe:////./pipe/dockerDesktopLinuxEngine'] if os.name=='nt' else []
    run=secrets.token_hex(6);project='ntm-smoke-'+run;volume='ntm-smoke-data-'+run;port=free_port()
    secret=secrets.token_hex(24);origin='https://127.0.0.1:'+str(port);node='local-'+run
    env=dict(os.environ,NTM_IMAGE=image,NTM_DATA_VOLUME=volume,NTM_NODE_ID=node,NTM_ORIGIN=origin,NTM_BIND_ADDRESS='127.0.0.1',NTM_PORT=str(port),
             NTM_NETWORK_NAME=project+'-net',NTM_NETWORK_SUBNET='172.30.0.0/28')
    def cmd(*args,input=None,timeout=30):
        result=subprocess.run([docker,*endpoint,*args],input=input,capture_output=True,env=env,timeout=timeout)
        error=result.stderr.decode(errors='replace')[-2000:]
        if secret:error=error.replace(secret,'[redacted]')
        assert result.returncode==0,'Docker command failed: '+str(args[:2])+'; '+error
        return result.stdout
    def inspect(kind,name):return json.loads(cmd(kind,'inspect',name))[0]
    image_id=inspect('image',image)['Id'];env['NTM_IMAGE']=image_id
    compose=['compose','--project-name',project,'--env-file',str(ROOT/'examples/node.env.example'),'-f',str(ROOT/'examples/compose.yaml')]
    def composed(*args,**kw):return cmd(*compose,*args,**kw)
    def owned():
        ids=cmd('container','ls','-aq','--no-trunc','--filter','label=com.docker.compose.project='+project).decode().splitlines()
        rows=[inspect('container',cid) for cid in ids]
        for row in rows:
            assert row['Id'] in ids and row['Image']==image_id and row['Config']['Labels']['com.docker.compose.project']==project
            assert row['Config']['User']=='61042:61042' and row['HostConfig']['ReadonlyRootfs'] and row['HostConfig']['CapDrop']==['ALL']
            assert row['HostConfig']['SecurityOpt']==['no-new-privileges:true'] and row['HostConfig']['Memory']==256<<20
            assert len(row['Mounts'])==1 and row['Mounts'][0]['Name']==volume and row['Mounts'][0]['Destination']=='/data'
        return rows
    # Random new name plus a complete list, not a failed inspect-as-absence.
    assert volume not in cmd('volume','ls','-q').decode().splitlines()
    result=None;created=False
    print(json.dumps(dict(event='disposable_compose_start',run=run,NAS_connections=0)),flush=True)
    try:
        assert cmd('volume','create','--label','org.ntm.compose-smoke='+run,volume).decode().strip()==volume;created=True
        prepared=json.loads(composed('--profile','setup','run','--rm','--no-deps','-T','setup',input=(secret+'\n').encode()))
        identity=prepared['identity'];assert identity['id']==node and identity['origin']==origin
        context=ssl.create_default_context(cadata=identity['certificate'])
        api=BrowserAPI.__new__(BrowserAPI);api.origin=origin
        api.session=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPSHandler(context=context),urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        def launch():
            composed('up','-d','--no-build','app');rows=owned();assert len(rows)==1 and rows[0]['State']['Running']
            def ready():
                try:return b'NAS Transfer Manager' in api.request('/',raw=True)
                except (OSError,TimeoutError):return False
            wait_for(ready,15);api.login(secret);assert api.request('/api/identity')==identity
        launch();pin=api.get('/api/uploads/target',node=node)['receiver_identity'];api.upload_receivers={node:pin}
        data=bytes(range(256))*16384+b'unaligned-tail-17';assert len(data)==4*CHUNK+17
        digest=hashlib.sha256(data).hexdigest()
        upload=api.request('/api/uploads/begin',dict(target_node=node,target_share='received',target_path='.',name='source.bin',size=len(data),sha256=digest,modified_at=STAMP,receiver_identity=pin))
        for offset in range(0,len(data),CHUNK):send_chunk(api,node,upload['spec']['id'],offset,data[offset:offset+CHUNK])
        done=api.request('/api/uploads/finish',dict(target_node=node,id=upload['spec']['id'],receiver_identity=pin))
        assert done['state']=='complete' and done['received_sha256']==digest
        api.request('/api/folders',dict(node=node,share='received',path='.',name='copies'),headers={'X-NTM-Target-Identity':pin})
        spec=dict(source=dict(node=node,share='received',path='source.bin'),target_node=node,target_share='received',target_path='copies',max_bytes_per_second=CHUNK,expected_source_identity=pin,request_key=secrets.token_hex(32))
        copy=api.request('/api/jobs',spec,headers={'X-NTM-Target-Identity':pin});cid=copy['spec']['id']
        def current():
            item=next(j for j in api.get('/api/jobs',node=node) if j['spec']['id']==cid)
            assert item['state']!='failed',item.get('reason');return item
        def in_state(state):
            value=current();return value if value['state']==state else None
        wait_for(lambda:current()['bytes']>=CHUNK,15);api.job_action(node,cid,'pause',identity=pin)
        paused=wait_for(lambda:in_state('paused'),10)
        assert CHUNK<=paused['bytes']<len(data)
        composed('stop','--timeout','5','app');launch()
        assert current()['state']=='paused' and current()['bytes']==paused['bytes']
        api.job_action(node,cid,'resume',identity=pin)
        done=wait_for(lambda:in_state('complete'),15)
        assert done['resumed_at']==paused['bytes'] and done['received_sha256']==done['source_meta']['sha256']==digest
        original=api.get('/api/files',node=node,share='received',path='.')['entries']
        target=api.get('/api/files',node=node,share='received',path='copies')['entries']
        assert next(e for e in original if e['name']=='source.bin')['modified_at']==target[0]['modified_at']==STAMP
        for path in ('source.bin','copies/source.bin'):
            query=urllib.parse.urlencode(dict(node=node,share='received',path=path,source_identity=pin))
            assert hashlib.sha256(api.request('/api/download?'+query,raw=True)).hexdigest()==digest
        api.request('/api/jobs',dict(spec,request_key=secrets.token_hex(32)),status=409,headers={'X-NTM-Target-Identity':pin})
        composed('stop','--timeout','5','app');launch()
        assert current()['state']=='complete' and current()['received_sha256']==digest
        api.request('/api/logout',{})
        result=dict(success=True,run=run,real_Linux_Docker=True,public_compose_install=True,image_id=image_id,bytes=len(data),job_id=cid,
            paused_bytes=paused['bytes'],resumed_at=done['resumed_at'],source_sha256=digest,receiver_sha256=done['received_sha256'],
            completed_receipt_survives_restart=True,mtime_preserved=True,existing_target_409=True,NAS_connections=0)
    finally:
        owned()
        composed('down','--timeout','5')
        assert not cmd('container','ls','-aq','--filter','label=com.docker.compose.project='+project).strip()
        assert not cmd('network','ls','-q','--filter','label=com.docker.compose.project='+project).strip()
        if created:
            row=inspect('volume',volume);assert row['Name']==volume and row['Labels']=={'org.ntm.compose-smoke':run}
            assert not cmd('container','ls','-aq','--filter','volume='+volume).strip()
            cmd('volume','rm',volume)
            assert volume not in cmd('volume','ls','-q').decode().splitlines()
        secret=None
        print(json.dumps(dict(event='disposable_compose_cleaned',run=run)),flush=True)
    assert result is not None
    result['owned_resources_cleaned']=True;print(json.dumps(result),flush=True)


if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('--image',required=True);args=parser.parse_args();run(args.image)
