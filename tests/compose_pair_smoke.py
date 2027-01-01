"""Two fresh public Compose nodes: real mTLS, bidirectional resume and receipts.

PC only. Uses synthetic data, new labelled volumes, a dedicated bridge and
loopback ports. No NAS, host data mounts, existing services or image downloads.
"""
import argparse
import hashlib
import http.client
import http.cookiejar
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import ssl
import subprocess
import tempfile
import urllib.parse
import urllib.request

from mvp_smoke import BrowserAPI, free_port, wait_for
from upload_smoke import send_chunk

ROOT = Path(__file__).resolve().parents[1]
CHUNK = 1 << 20
STAMP = '2023-11-14T22:13:20.123Z'


class LoopbackHTTPS(urllib.request.HTTPSHandler):
    """Route one test DNS name to its published loopback port, retaining TLS.

    HTTPSConnection still checks the original DNS hostname and trusted leaf.
    No hosts-file modification, certificate bypass or global socket patch.
    The two app containers use normal internal Docker DNS, not this handler.
    """
    def __init__(self, origin, port, certificate):
        super().__init__(context=ssl.create_default_context(cadata=certificate))
        self.host = origin.removeprefix('https://')
        self.port = port

    def https_open(self, request):
        assert request.host == self.host, 'Unexpected test HTTP destination'

        def connection(host, **kwargs):
            assert host == self.host
            conn = http.client.HTTPSConnection(host, context=self._context, **kwargs)

            def dial(address, timeout=socket._GLOBAL_DEFAULT_TIMEOUT, source_address=None):
                assert address == (self.host.split(':')[0], 8443)
                assert source_address is None
                return socket.create_connection(('127.0.0.1', self.port), timeout)

            conn._create_connection = dial
            return conn

        return self.do_open(connection, request)


def run(image, disconnect_network=False):
    docker = shutil.which('docker') or str(Path(os.environ.get('LOCALAPPDATA', '')) / 'Programs/DockerDesktop/resources/bin/docker.exe')
    assert Path(docker).is_file(), 'Docker CLI required'
    endpoint = ['--host', 'npipe:////./pipe/dockerDesktopLinuxEngine'] if os.name == 'nt' else []
    run_id = secrets.token_hex(6)
    label = 'org.ntm.compose-pair'
    network = 'ntm-pair-' + run_id
    password = secrets.token_hex(24)

    def command(*args, env=None, input=None):
        result = subprocess.run([docker, *endpoint, *args], input=input, capture_output=True, env=env, timeout=30)
        assert result.returncode == 0, str(args[:2]) + ': ' + result.stderr.decode(errors='replace')[-2000:].replace(password, '[redacted]')
        return result.stdout

    def inspect(kind, name):
        return json.loads(command(kind, 'inspect', name))[0]

    image_id = inspect('image', image)['Id']
    nodes = []
    created_network = False
    detachable_id = None
    result = None
    print(json.dumps(dict(event='disposable_pair_start', run=run_id, NAS_connections=0)), flush=True)
    with tempfile.TemporaryDirectory(prefix='ntm-compose-pair-') as temporary:
        try:
            assert network not in command('network', 'ls', '--format', '{{.Name}}').decode().splitlines()
            # Match the public Compose installation's ordinary bridge routing.
            # An internal-only bridge can suppress Desktop's host-port path.
            # Publish only loopback; no LAN endpoints are used by this test.
            command('network', 'create', '--opt', 'com.docker.network.bridge.host_binding_ipv4=127.0.0.1',
                    '--label', label + '=' + run_id, network)
            created_network = True
            for index in range(2):
                node_id = 'nas-' + ('a-' if index == 0 else 'b-') + run_id
                project = 'ntm-pair-' + str(index) + '-' + run_id
                volume = project + '-data'
                port = free_port()
                while any(n['port'] == port for n in nodes):
                    port = free_port()
                origin = 'https://' + node_id + ':8443'
                override = Path(temporary) / ('network-' + str(index) + '.yaml')
                override.write_text('services:\n  app:\n    networks:\n      default:\n        aliases: [' + node_id + ']\nnetworks:\n  default:\n    external: true\n    name: ' + network + '\n', encoding='utf-8')
                env = dict(os.environ, NTM_IMAGE=image_id, NTM_DATA_VOLUME=volume, NTM_NODE_ID=node_id,
                           NTM_ORIGIN=origin, NTM_BIND_ADDRESS='127.0.0.1', NTM_PORT=str(port))
                args = ['compose', '--project-name', project, '--env-file', str(ROOT / 'examples/node.env.example'),
                        '-f', str(ROOT / 'examples/compose.yaml'), '-f', str(override)]
                node = dict(id=node_id, project=project, volume=volume, port=port, origin=origin, env=env, args=args, created=False)
                nodes.append(node)
                assert volume not in command('volume', 'ls', '-q').decode().splitlines()
                command('volume', 'create', '--label', label + '=' + run_id, volume)
                node['created'] = True
                prepared = json.loads(command(*args, '--profile', 'setup', 'run', '--rm', '--no-deps', '-T', 'setup', env=env, input=(password + '\n').encode()))
                node['identity'] = prepared['identity']
                assert node['identity']['id'] == node_id and node['identity']['origin'] == origin
                api = BrowserAPI.__new__(BrowserAPI)
                api.origin = origin
                api.session = urllib.request.build_opener(urllib.request.ProxyHandler({}),
                    LoopbackHTTPS(origin, port, node['identity']['certificate']),
                    urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
                node['api'] = api

            def owned(node, *, allow_detached=False):
                ids = command('container', 'ls', '-aq', '--no-trunc', '--filter', 'label=com.docker.compose.project=' + node['project']).decode().splitlines()
                rows = [inspect('container', cid) for cid in ids]
                for row in rows:
                    assert row['Id'] in ids and row['Image'] == image_id
                    assert row['Config']['Labels']['com.docker.compose.project'] == node['project']
                    assert row['Config']['User'] == '61042:61042'
                    hc = row['HostConfig']
                    assert hc['ReadonlyRootfs'] and hc['CapDrop'] == ['ALL'] and hc['SecurityOpt'] == ['no-new-privileges:true']
                    assert hc['Memory'] == hc['MemorySwap'] == 256 << 20 and not hc['Privileged']
                    assert len(row['Mounts']) == 1 and row['Mounts'][0]['Type'] == 'volume'
                    assert row['Mounts'][0]['Name'] == node['volume'] and row['Mounts'][0]['Destination'] == '/data'
                    networks = set(row['NetworkSettings']['Networks'])
                    assert networks == {network} or (allow_detached and row['Id'] == detachable_id and not networks)
                    assert hc['PortBindings'] == {'8443/tcp': [{'HostIp': '127.0.0.1', 'HostPort': str(node['port'])}]}
                return rows

            def launch():
                for node in nodes:
                    command(*node['args'], 'up', '-d', '--no-build', 'app', env=node['env'])
                    rows = owned(node)
                    assert len(rows) == 1 and rows[0]['State']['Running']
                    api = node['api']
                    readiness_error = None

                    def ready():
                        nonlocal readiness_error
                        try:
                            return b'NAS Transfer Manager' in api.request('/', raw=True)
                        except (OSError, TimeoutError) as error:
                            readiness_error = type(error).__name__ + ': ' + str(error)
                            return False

                    try:
                        wait_for(ready, 15)
                    except AssertionError as error:
                        raise AssertionError('Loopback HTTPS readiness failed: ' + str(readiness_error)) from error
                    api.login(password)
                    assert api.request('/api/identity') == node['identity']
                network_row = inspect('network', network)
                assert not network_row['Internal'] and set(network_row['Containers']) == {owned(n)[0]['Id'] for n in nodes}

            def restart():
                for node in nodes:
                    owned(node)
                    command(*node['args'], 'stop', '--timeout', '5', 'app', env=node['env'])
                launch()

            launch()
            for index, node in enumerate(nodes):
                remote = nodes[1 - index]['identity']
                node['api'].request('/api/peers', dict(identity=remote, confirmed_fingerprint=remote['fingerprint']))
            for node in nodes:
                other = next(n for n in nodes if n is not node)
                assert node['api'].get('/api/peers/status', node=other['id'])['state'] == 'connected'
                remote_entries = node['api'].get('/api/files', node=other['id'], share='received', path='.')['entries']
                assert remote_entries == other['api'].get('/api/files', node=other['id'], share='received', path='.')['entries']
                node['pin'] = node['api'].get('/api/uploads/target', node=node['id'])['receiver_identity']
                node['api'].upload_receivers = {node['id']: node['pin']}
                data = bytes([(i + (37 if node is nodes[1] else 0)) % 256 for i in range(256)]) * 16384 + b'synthetic-tail-17'
                assert len(data) == 4 * CHUNK + 17
                node['data'] = data
                node['sha256'] = hashlib.sha256(data).hexdigest()
                upload = node['api'].request('/api/uploads/begin', dict(target_node=node['id'], target_share='received', target_path='.',
                    name='source.bin', size=len(data), sha256=node['sha256'], modified_at=STAMP, receiver_identity=node['pin']))
                for offset in range(0, len(data), CHUNK):
                    send_chunk(node['api'], node['id'], upload['spec']['id'], offset, data[offset:offset + CHUNK])
                node['api'].request('/api/uploads/finish', dict(target_node=node['id'], id=upload['spec']['id'], receiver_identity=node['pin']))
                node['api'].request('/api/folders', dict(node=node['id'], share='received', path='.', name='copies'),
                                     headers={'X-NTM-Target-Identity': node['pin']})

            for node in nodes:
                api = node['api']
                other = next(n for n in nodes if n is not node)
                local = api.get('/api/files', node=node['id'], share='received', path='copies', page='1', readiness='1')
                remote = api.get('/api/files', node=other['id'], share='received', path='copies', page='1', readiness='1')
                readonly = api.get('/api/files', node=node['id'], share='fixtures', path='.', page='1', readiness='1')
                assert local['destination']['state'] == remote['destination']['state'] == 'ready'
                assert readonly['destination']['state'] == 'read_only'
            proofs = []
            for source, target in (nodes, nodes[::-1]):
                api = target['api']
                spec = dict(source=dict(node=source['id'], share='received', path='source.bin'), target_node=target['id'],
                    target_share='received', target_path='copies', max_bytes_per_second=CHUNK,
                    expected_source_identity=source['pin'], request_key=secrets.token_hex(32))
                job = api.request('/api/jobs', spec, headers={'X-NTM-Target-Identity': target['pin']})
                jid = job['spec']['id']

                def current():
                    item = next(j for j in api.get('/api/jobs', node=target['id']) if j['spec']['id'] == jid)
                    assert item['state'] != 'failed', item.get('reason')
                    return item

                def state(name):
                    value = current()
                    return value if value['state'] == name else None

                wait_for(lambda: current()['bytes'] >= CHUNK, 15)
                api.job_action(target['id'], jid, 'pause', identity=target['pin'])
                paused = wait_for(lambda: state('paused'), 10)
                assert CHUNK <= paused['bytes'] < len(source['data'])
                assert api.get('/api/files', node=target['id'], share='received', path='copies')['entries'] == []
                restart()
                assert current()['state'] == 'paused' and current()['bytes'] == paused['bytes']
                api.job_action(target['id'], jid, 'resume', identity=target['pin'])
                done = wait_for(lambda: state('complete'), 15)
                assert done['resumed_at'] == paused['bytes'] and done['received_sha256'] == done['source_meta']['sha256'] == source['sha256']
                # Read independently through each node's authenticated endpoint.
                for node, path in ((source, 'source.bin'), (target, 'copies/source.bin')):
                    query = urllib.parse.urlencode(dict(node=node['id'], share='received', path=path, source_identity=node['pin']))
                    assert hashlib.sha256(node['api'].request('/api/download?' + query, raw=True)).hexdigest() == source['sha256']
                listing = api.get('/api/files', node=target['id'], share='received', path='copies')['entries']
                assert len(listing) == 1 and listing[0]['modified_at'] == STAMP
                api.request('/api/jobs', dict(spec, request_key=secrets.token_hex(32)), status=409,
                            headers={'X-NTM-Target-Identity': target['pin']})
                query = urllib.parse.urlencode(dict(node=target['id'], share='received', path='copies/source.bin', source_identity=target['pin']))
                assert hashlib.sha256(api.request('/api/download?' + query, raw=True)).hexdigest() == source['sha256']
                # Control the destination from the opposite server, including trash listing.
                front = source['api']
                headers = {'X-NTM-Target-Identity': source['api'].get('/api/uploads/target', node=target['id'])['receiver_identity']}
                location = dict(node=target['id'], share='received')
                def change(action, **fields):
                    return front.request('/api/files/' + action, dict(location, **fields), headers=headers)
                def trash():
                    return front.request('/api/trash?' + urllib.parse.urlencode(location), headers=headers)
                assert not trash()
                assert change('rename', path='copies', new_name='보관')['path'] == '보관'
                removed = change('remove', path='보관')
                rows = trash()
                assert len(rows) == 1 and rows[0]['id'] == removed['trash_id'] and rows[0]['original_path'] == '보관'
                assert change('restore', trash_id=removed['trash_id']) == removed
                assert not trash()
                assert change('rename', path='보관', new_name='copies')['path'] == 'copies'
                assert hashlib.sha256(api.request('/api/download?' + query, raw=True)).hexdigest() == source['sha256']
                proofs.append(dict(source=source['id'], target=target['id'], job_id=jid, bytes=len(source['data']),
                    remote_folder_rename_trash_restore=True,
                    paused_bytes=paused['bytes'], resumed_at=done['resumed_at'], independent_sha256=source['sha256'],
                    receiver_sha256=done['received_sha256'], modification_time=STAMP, existing_target_409=True))
            restart()
            for proof in proofs:
                target = next(n for n in nodes if n['id'] == proof['target'])
                saved = next(j for j in target['api'].get('/api/jobs', node=target['id']) if j['spec']['id'] == proof['job_id'])
                assert saved['state'] == 'complete' and saved['received_sha256'] == proof['independent_sha256']

            # Keep the receiver running and interrupt the source after a durable
            # chunk. No pause or resume request is sent for this job.
            source, target = nodes
            api = target['api']
            api.request('/api/folders', dict(node=target['id'], share='received', path='.', name='recovery'),
                        headers={'X-NTM-Target-Identity': target['pin']})
            spec = dict(source=dict(node=source['id'], share='received', path='source.bin'), target_node=target['id'],
                        target_share='received', target_path='recovery', max_bytes_per_second=CHUNK // 4,
                        expected_source_identity=source['pin'], request_key=secrets.token_hex(32))
            recovery_id = api.request('/api/jobs', spec, headers={'X-NTM-Target-Identity': target['pin']})['spec']['id']
            source_container, = owned(source)
            target_container, = owned(target)

            def recovery_job():
                item = next(j for j in api.get('/api/jobs', node=target['id']) if j['spec']['id'] == recovery_id)
                assert item['state'] != 'failed', item.get('reason')
                return item

            def recovery_state(state):
                item = recovery_job()
                return item if item['state'] == state else None

            wait_for(lambda: recovery_job()['bytes'] >= CHUNK, 15)
            source_id = source_container['Id']
            if disconnect_network:
                bridge = inspect('network', network)
                assert bridge['Labels'] == {label: run_id}
                assert set(bridge['Containers']) == {source_id, target_container['Id']}
                detachable_id = source_id
                command('network', 'disconnect', network, source_id)
                detached, = owned(source, allow_detached=True)
                assert detached['State']['Running'] and not detached['NetworkSettings']['Networks']
                assert set(inspect('network', network)['Containers']) == {target_container['Id']}
            else:
                command('container', 'stop', '--time', '5', source_id)
                assert not inspect('container', source_id)['State']['Running']
            interrupted = wait_for(lambda: recovery_state('reconnecting'), 30)
            assert CHUNK <= interrupted['bytes'] < len(source['data'])
            assert interrupted['bytes'] % CHUNK == 0 and interrupted['retry_count'] > 0
            assert api.get('/api/files', node=target['id'], share='received', path='recovery')['entries'] == []
            if disconnect_network:
                bridge = inspect('network', network)
                assert bridge['Labels'] == {label: run_id} and set(bridge['Containers']) == {target_container['Id']}
                command('network', 'connect', '--alias', source['id'], network, source_id)
                restored, = owned(source)
                assert restored['Id'] == source_id and restored['State']['Running']
                assert restored['State']['StartedAt'] == source_container['State']['StartedAt']
                assert set(inspect('network', network)['Containers']) == {source_id, target_container['Id']}
            else:
                command('container', 'start', source_id)
            recovered = wait_for(lambda: recovery_state('complete'), 50)
            assert recovered['resumed_at'] == interrupted['bytes']
            assert recovered['received_sha256'] == recovered['source_meta']['sha256'] == source['sha256']
            query = urllib.parse.urlencode(dict(node=target['id'], share='received', path='recovery/source.bin',
                                                source_identity=target['pin']))
            assert hashlib.sha256(api.request('/api/download?' + query, raw=True)).hexdigest() == source['sha256']
            current_target, = owned(target)
            assert current_target['Id'] == target_container['Id']
            assert current_target['State']['StartedAt'] == target_container['State']['StartedAt']
            if not disconnect_network:
                source['api'].login(password)
            reconnect_proof = dict(job_id=recovery_id, bytes=len(source['data']),
                                   interrupted_at=interrupted['bytes'], resumed_at=recovered['resumed_at'],
                                   independent_sha256=source['sha256'], receiver_restarted=False,
                                   source_restarted=not disconnect_network, network_detached=disconnect_network)
            for node in nodes:
                other = next(n for n in nodes if n is not node)
                assert node['api'].get('/api/peers/status', node=other['id'])['state'] == 'connected'
                node['api'].request('/api/logout', {})
                node['api'].request('/api/identity', status=401)
            result = dict(success=True, run=run_id, real_Linux_Docker_nodes=2, image_id=image_id,
                          mTLS_pairing=True, bidirectional_proofs=proofs, both_nodes_restarted=True,
                          completed_receipts_preserved=True, identities_peers_preserved=True,
                          destination_readiness_verified=True, automatic_reconnect=reconnect_proof,
                          NAS_connections=0)
        finally:
            for node in reversed(nodes):
                if 'owned' in locals():
                    owned(node, allow_detached=True)
                else:
                    assert not command('container', 'ls', '-aq', '--filter', 'label=com.docker.compose.project=' + node['project']).strip()
                command(*node['args'], 'down', '--timeout', '5', env=node['env'])
                assert not command('container', 'ls', '-aq', '--filter', 'label=com.docker.compose.project=' + node['project']).strip()
                if node['created']:
                    row = inspect('volume', node['volume'])
                    assert row['Name'] == node['volume'] and row['Labels'] == {label: run_id}
                    assert not command('container', 'ls', '-aq', '--filter', 'volume=' + node['volume']).strip()
                    command('volume', 'rm', node['volume'])
            if created_network:
                row = inspect('network', network)
                assert row['Name'] == network and row['Labels'] == {label: run_id} and not row['Containers'] and not row['Internal']
                command('network', 'rm', network)
            password = ''
    assert result is not None
    result['owned_resources_cleaned'] = True
    print(json.dumps(result), flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', required=True)
    parser.add_argument('--disconnect-network', action='store_true',
                        help='detach and reconnect the source test network without stopping either app')
    args = parser.parse_args()
    run(args.image, args.disconnect_network)
