"""Exercise explicit read-only shares on a disposable local Docker instance.

This uses only a synthetic temporary directory and a newly labelled volume.
It does not connect to a NAS or configure DSM discovery.
"""
import argparse
import hashlib
import http.cookiejar
import json
import os
import secrets
import ssl
import subprocess
import tempfile
import urllib.error
import urllib.request
from pathlib import Path

from mvp_smoke import BrowserAPI, free_port, wait_for


def run(image):
    run_id = secrets.token_hex(6)
    label = "org.ntm.mounted-only-smoke"
    name, volume = "ntm-mounted-" + run_id, "ntm-mounted-data-" + run_id
    node, origin = "node-" + run_id, "https://127.0.0.1:" + str(free_port())
    port, password = origin.rsplit(":", 1)[1], secrets.token_hex(20)

    def docker(*args, input=None):
        result = subprocess.run(["docker", *args], input=input, capture_output=True, timeout=45)
        if result.returncode:
            error = result.stderr.decode(errors="replace").replace(password, "[redacted]")
            raise RuntimeError("Docker command failed: " + str(args[:2]) + ": " + error[-800:])
        return result.stdout

    def inspect(kind, obj):
        return json.loads(docker(kind, "inspect", obj))[0]

    image_id = inspect("image", image)["Id"]
    assert volume not in docker("volume", "ls", "-q").decode().splitlines()
    assert not docker("container", "ls", "-aq", "--filter", "name=^/" + name + "$").strip()
    created, container_id = False, None
    with tempfile.TemporaryDirectory(prefix="ntm-mounted-only-") as temporary:
        if os.name != "nt":
            os.chmod(temporary, 0o755)  # Synthetic read-only input for UID 61042.
        fixture = Path(temporary) / "synthetic.txt"
        fixture.write_bytes(b"synthetic content")
        if os.name != "nt":
            os.chmod(fixture, 0o644)
        expected = hashlib.sha256(fixture.read_bytes()).hexdigest()
        common = ["--user", "61042:61042", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
                  "--read-only", "--memory", "256m", "--tmpfs",
                  "/tmp:rw,noexec,nosuid,nodev,size=16m,uid=61042,gid=61042,mode=0700",
                  "--mount", "type=volume,src=" + volume + ",dst=/data"]

        def remove_container():
            nonlocal container_id
            if container_id is None:
                return
            row = inspect("container", container_id)
            assert row["Id"] == container_id and row["Name"] == "/" + name
            assert row["Image"] == image_id and row["Config"]["Labels"].get(label) == run_id
            docker("rm", "-f", container_id)
            container_id = None

        try:
            assert docker("volume", "create", "--label", label + "=" + run_id, volume).decode().strip() == volume
            created = True
            setup = json.loads(docker("run", "--rm", "-i", "--network", "none", *common, image_id,
                                      "-init-managed", "/data", "-node-id", node, "-listen", "0.0.0.0:8443",
                                      "-origin", origin, input=(password + "\n").encode()))
            identity = setup["identity"]
            assert identity["origin"] == origin
            api = BrowserAPI.__new__(BrowserAPI)
            api.origin = origin
            context = ssl.create_default_context(cadata=identity["certificate"])
            api.session = urllib.request.build_opener(urllib.request.ProxyHandler({}),
                urllib.request.HTTPSHandler(context=context), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

            def launch(mapped):
                nonlocal container_id
                extra = (["--mount", "type=bind,src=" + temporary + ",dst=/shares/photos,readonly,bind-recursive=disabled"]
                         if mapped else [])
                flags = ["-extra-readonly-share", "photos|/shares/photos|/volume1/photos"] if mapped else []
                container_id = docker("run", "-d", "--name", name, "--label", label + "=" + run_id,
                    *common, "-p", "127.0.0.1:" + port + ":8443", *extra, image_id,
                    "-config", "/data/node/config/node.json", *flags).decode().strip()
                row = inspect("container", container_id)
                assert row["Id"] == container_id and row["Image"] == image_id and row["State"]["Running"]
                assert row["Config"]["Labels"].get(label) == run_id
                if mapped:
                    mounts = [m for m in row["Mounts"] if m["Destination"] == "/shares/photos"]
                    assert len(mounts) == 1 and not mounts[0]["RW"]
                def ready():
                    try:
                        return b"NAS Transfer Manager" in api.request("/", raw=True)
                    except (OSError, TimeoutError, urllib.error.URLError):
                        return False
                wait_for(ready, 15)
                api.login(password)

            launch(True)
            settings = api.request("/api/discovery")
            assert not settings["enabled"] and len(settings["mounted_shares"]) == 1
            api.request("/api/discovery/scan", {}, status=409)
            rows = api.request("/api/discovery/mounted")["shares"]
            assert len(rows) == 1 and rows[0]["state"] == "candidate"
            row = rows[0]
            approved = api.request("/api/discovery/approve", {"token": row["approval_token"],
                "dsm_path": row["dsm_path"], "confirmed": True})
            assert approved["state"] == "active"
            share_id = approved["id"]
            entries = api.get("/api/files", node=node, share=share_id, path=".")["entries"]
            assert [entry["name"] for entry in entries] == [fixture.name]
            pin = api.get("/api/uploads/target", node=node)["receiver_identity"]
            api.request("/api/folders", {"node": node, "share": share_id, "path": ".", "name": "forbidden"},
                        status=403, headers={"X-NTM-Target-Identity": pin})
            remove_container()
            launch(False)
            assert api.request("/api/discovery/approved")[0]["state"] == "unavailable"
            assert all(share["id"] != share_id for share in api.get("/api/shares", node=node))
            remove_container()
            launch(True)
            assert api.request("/api/discovery/approved")[0]["state"] == "active"
            assert [entry["name"] for entry in api.get("/api/files", node=node, share=share_id, path=".")["entries"]] == [fixture.name]
            assert hashlib.sha256(fixture.read_bytes()).hexdigest() == expected and list(fixture.parent.iterdir()) == [fixture]
        finally:
            remove_container()
            if created:
                row = inspect("volume", volume)
                assert row["Name"] == volume and row["Labels"].get(label) == run_id
                assert not docker("container", "ls", "-aq", "--filter", "volume=" + volume).strip()
                docker("volume", "rm", volume)
    print(json.dumps({"local_docker": True, "no_dsm_config": True, "read_only": True,
        "missing_mount_unavailable": True, "restart_restored": True, "fixture_preserved": True,
        "owned_resources_cleaned": True, "NAS_connections": 0}))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    run(parser.parse_args().image)
