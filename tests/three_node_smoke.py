"""Exercise three disposable loopback nodes and their browser UI."""
import argparse
import json
from pathlib import Path
import subprocess
import tempfile
import time

from mvp_smoke import BrowserAPI, await_server, free_port, hash_file, start, stop, wait_for


def run(binary, demo, browser_node, chrome):
    with tempfile.TemporaryDirectory(prefix="ntm-three-node-") as local:
        root = Path(local)
        ports = []
        while len(ports) < 4:
            candidate = free_port()
            if candidate not in ports:
                ports.append(candidate)

        def prepare(folder, first, second):
            output = subprocess.check_output([
                str(demo), "-binary", str(binary), "-dir", str(folder),
                "-prepare-only", "-unpaired", "-port-a", str(first), "-port-b", str(second),
            ], timeout=30)
            return json.loads(output)

        first, second = root / "first", root / "second"
        pair_ab = prepare(first, ports[0], ports[1])
        pair_cd = prepare(second, ports[2], ports[3])
        configs = [Path(pair_ab["configs"][0]), Path(pair_ab["configs"][1]), Path(pair_cd["configs"][0])]
        third = json.loads(configs[2].read_text(encoding="utf-8"))
        third["node_id"] = "demo-c"
        configs[2].write_text(json.dumps(third), encoding="utf-8")
        third_file = second / "demo-a" / "fixtures" / "third-node.txt"
        third_file.write_bytes(b"NAS Transfer Manager: third local synthetic node\n")
        origins = [f"https://127.0.0.1:{port}" for port in ports[:3]]
        apis = [BrowserAPI(origins[0], first / "demo-ca.pem"),
                BrowserAPI(origins[1], first / "demo-ca.pem"),
                BrowserAPI(origins[2], second / "demo-ca.pem")]
        secrets = [pair_ab["password"], pair_ab["password"], pair_cd["password"]]
        processes = []
        try:
            for index, api in enumerate(apis):
                process = start(binary, configs[index], root / f"node-{index}.log")
                processes.append(process)
                await_server(api, process)
                api.login(secrets[index])
            identities = [api.request("/api/identity") for api in apis]
            assert [identity["id"] for identity in identities] == ["demo-a", "demo-b", "demo-c"]
            for index, api in enumerate(apis):
                for other, identity in enumerate(identities):
                    if index != other:
                        api.request("/api/peers", {"identity": identity, "confirmed_fingerprint": identity["fingerprint"]})
            for index, api in enumerate(apis):
                assert set(api.get("/api/nodes")["nodes"]) == {"demo-a", "demo-b", "demo-c"}
                for other, identity in enumerate(identities):
                    if index != other:
                        wait_for(lambda: api.get("/api/peers/status", node=identity["id"])["state"] == "connected", 15)
            assert any(entry["name"] == "third-node.txt" for entry in apis[0].get("/api/files", node="demo-c", share="fixtures")["entries"])
            # Browser login is rate limited separately from the already-open API session.
            time.sleep(1.1)
            payload = {"origin": origins[0], "password": secrets[0], "chrome": str(chrome),
                       "cert": str(first / "demo-a" / "demo.pem"), "profile": str(root / "browser"),
                       "threeNodeMode": True}
            subprocess.run([str(browser_node), str(Path(__file__).with_name("mvp_browser.mjs"))],
                           input=json.dumps(payload).encode(), check=True, timeout=90)
            assert hash_file(first / "demo-b" / "fixtures" / "hello-demo-b.txt") == hash_file(second / "demo-a" / "received" / "hello-demo-b.txt")
            assert hash_file(third_file) == hash_file(first / "demo-b" / "received" / "third-node.txt")
            print(json.dumps({"local_nodes": 3, "mutual_registrations": 6,
                              "browser_bidirectional_copy": True, "independent_sha256": True,
                              "nas_connection": False}), flush=True)
        finally:
            for process in processes:
                stop(process)
    print(json.dumps({"synthetic_processes_stopped": True, "temporary_fixture_cleaned": True}), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ntm", type=Path, required=True)
    parser.add_argument("--demo", type=Path, required=True)
    parser.add_argument("--browser-node", type=Path, required=True)
    parser.add_argument("--chrome", type=Path, required=True)
    args = parser.parse_args()
    run(args.ntm.resolve(), args.demo.resolve(), args.browser_node, args.chrome)
