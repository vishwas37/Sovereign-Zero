#!/usr/bin/env python3
"""Run four BFT validators in isolated homes, then check a proof offline."""
import base64
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

from network import endpoints, ROOT


def exercise(base, binary):
    client = base / "wallet"
    reader = base / "reader"
    offline = base / "offline"
    secret = base / "test.pass"
    secret.touch(mode=0o600)
    secret.write_text(secrets.token_hex(32))
    env = dict(os.environ, GORACE="atexit_sleep_ms=0 halt_on_error=1")
    active = {}

    def args(home):
        return [binary, "-home", home, "-pass-file", secret]

    def cli(*tokens, home=client, data=None, reject=False):
        p = subprocess.run([*args(home), *tokens], capture_output=True, text=True,
                           input=data, timeout=35, env=env)
        if (p.returncode != 0) != reject or "DATA RACE" in p.stderr:
            raise RuntimeError(f"{tokens} exit={p.returncode} {p.stderr}")
        return p.stderr if reject else p.stdout

    def start(i):
        with (base / f"{i}.log").open("a") as log:
            active[i] = subprocess.Popen([*args(base / str(i)), "run", str(i)],
                                         stdout=log, stderr=log, env=env)

    def stop(i, crash=False):
        p = active.pop(i)
        p.kill() if crash else p.terminate()
        if p.wait(timeout=8) != (-9 if crash else 0):
            raise RuntimeError(f"process {i} failed")

    def ready(n):
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            if any(p.poll() is not None for p in active.values()):
                raise RuntimeError("voter exited")
            try:
                if cli("-observer", "status", home=reader).count("mode=bft") == n:
                    return
            except RuntimeError as exc:
                if "no reachable voters" not in str(exc):
                    raise
            time.sleep(.15)
        raise RuntimeError("voters did not start")

    hosts = endpoints()
    cli("init-bft", *hosts)
    for home in [reader, offline]:
        home.mkdir()
        shutil.copy(client / "network.json", home)
    shutil.move(client / "observer", reader)
    for i in range(1, 5):
        home = base / str(i)
        home.mkdir()
        shutil.copy(client / "network.json", home)
        shutil.move(client / f"node-{i}", home)
    try:
        for i in range(1, 5):
            start(i)
        ready(4)
        first = cli("sign", "alice", "bob", "250")
        print(cli("submit", data=first).strip(), flush=True)
        cli("submit", data=first, reject=True)
        cli("-observer", "verify", home=reader)
        stop(1, crash=True)
        cli("preflight", home=reader, reject=True)
        print(cli("pay", "bob", "alice", "40").strip(), flush=True)
        stop(2, crash=True)
        error = cli("pay", "alice", "bob", "1", reject=True)
        if "three verified" not in error:
            raise RuntimeError(error)
        print("Two voters cannot authorize a transfer.", flush=True)
        start(1)
        ready(3)
        # Voter 1 must import the missed certificate before it can vote.
        result = cli("pay", "alice", "bob", "1")
        print(result.strip(), flush=True)
        tip = re.search(r"height=3 tip=([0-9a-f]{96})", result)[1]
        start(2)
        ready(4)
        cli("sync")
        cli("-observer", "verify", home=reader)
        if "bob 211 SVRZ nonce 1 at height 3" not in cli("balance", "bob"):
            raise RuntimeError("wrong post-recovery balance")
        print(cli("preflight", home=reader).strip())
        proof = cli("-observer", "proof", home=reader)
        cli("-observer", "sync", home=reader, reject=True)
        endpoint = endpoints()[0]
        with (base / "explorer.log").open("w") as log:
            active[5] = subprocess.Popen([*args(reader), "explore", endpoint.split(":")[1]],
                                         env=env, stdout=log, stderr=log)
        deadline = time.monotonic() + 16
        while time.monotonic() < deadline:
            try:
                with urllib.request.urlopen(f"http://{endpoint}/snapshot.json", timeout=2) as response:
                    view = json.load(response)
                if view["consensus"] == "bft" and view["history"]["tip"] == tip:
                    break
            except OSError:
                time.sleep(.2)
        else:
            raise RuntimeError("missing certified explorer view")
        for i in list(active):
            stop(i)
        print(cli("check-proof", tip, home=offline, data=proof).strip())
        altered = json.loads(proof)
        cert = json.loads(base64.b64decode(altered["Records"][0]))
        cert["Votes"][2] = cert["Votes"][0]
        raw = json.dumps(cert, separators=(",", ":")).encode()
        altered["Records"][0] = base64.b64encode(raw).decode()
        err = cli("check-proof", tip, home=offline, data=json.dumps(altered), reject=True)
        if "repeated voter" not in err:
            raise RuntimeError(err)
        cli("check-proof", "0"*96, home=offline, data=proof, reject=True)
        print("PASS  BFT payments, quorum loss, catch-up, explorer and offline proof checks")
    except BaseException:
        for path in sorted(base.glob("*.log")):
            print(path.name, path.read_text()[-900:], file=sys.stderr)
        raise
    finally:
        for p in active.values():
            p.kill()
            p.wait()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        if len(sys.argv) == 2:
            exe = Path(sys.argv[1]).resolve()
        else:
            exe = root / "sznet"
            subprocess.run(["go", "build", "-o", exe, "./cmd/sznet"], cwd=ROOT, check=True)
        exercise(root, exe)
