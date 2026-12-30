#!/usr/bin/env python3
"""Exercise four independent sznet processes on ephemeral loopback ports."""

from concurrent.futures import ThreadPoolExecutor
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def endpoints():
    sockets = [socket.socket() for _ in range(4)]
    try:
        for sock in sockets:
            sock.bind(("127.0.0.1", 0))
        return [f"127.0.0.1:{s.getsockname()[1]}" for s in sockets]
    finally:
        for sock in sockets:
            sock.close()


def exercise(base, binary):
    active = {}
    env = dict(os.environ, GORACE="atexit_sleep_ms=0 halt_on_error=1")
    client = base / "wallet"
    voters = range(1, 5)
    secret = base / "test.pass"
    secret.touch(mode=0o600)
    secret.write_text(secrets.token_hex(32))
    command = [binary, "-pass-file", secret]

    def cli(*args, data=None, reject=False):
        p = subprocess.run([*command, "-home", client, *args], env=env, input=data,
                           text=True, capture_output=True, timeout=18)
        if (p.returncode != 0) != reject or "DATA RACE" in p.stderr:
            raise RuntimeError(f"{args} exit {p.returncode}: {p.stdout} {p.stderr}")
        return p.stderr if reject else p.stdout

    def start(i):
        with (base / f"{i}.log").open("a") as log:
            active[i] = subprocess.Popen([*command, "-home", base / str(i), "run", str(i)],
                                         env=env, stdout=log, stderr=log)

    def stop(i, crash=False):
        p = active.pop(i)
        if crash:
            p.kill()
        else:
            p.terminate()
        code = p.wait(timeout=8)
        if code != (-9 if crash else 0):
            raise RuntimeError(f"node {i} exited {code}")

    def status():
        for i, p in active.items():
            if p.poll() is not None:
                raise RuntimeError(f"node {i} exited {p.returncode}")
        try:
            out = cli("status")
        except RuntimeError as err:
            if "no reachable voters" in str(err):
                return {}
            raise
        rows = re.findall(r"node=(\d+) leader=(\d+) term=(\d+) height=(\d+) tip=(\w+)", out)
        return {int(i): (int(leader), int(term), int(h), tip)
                for i, leader, term, h, tip in rows}

    def agree(height):
        deadline = time.monotonic() + 18
        while time.monotonic() < deadline:
            time.sleep(.2)
            rows = status()
            if set(rows) == set(active) and len(set(rows.values())) == 1:
                lead, term, h, tip = next(iter(rows.values()))
                if lead in active and h == height:
                    print(f"{len(rows)} voters agree  leader={lead} term={term} "
                          f"height={h} tip={tip[:16]}…", flush=True)
                    return lead
        raise RuntimeError(f"timeout waiting for height {height}: {rows}")

    cli("init", *endpoints())
    for i in voters:
        home = base / str(i)
        home.mkdir()
        shutil.copy(client / "network.json", home)
        shutil.move(client / f"node-{i}", home)
    try:
        for i in voters:
            start(i)
        agree(0)
        first = cli("sign", "alice", "bob", "250")
        cli("submit", data=first)
        leader = agree(1)
        if "nonce" not in cli("submit", data=first, reject=True):
            raise RuntimeError("unexpected replay result")
        print(f"Replay rejected. Killing leader {leader}.", flush=True)
        stop(leader, crash=True)
        agree(1)
        cli("pay", "bob", "alice", "40")
        agree(2)
        start(leader)
        new = agree(2)
        cli("-observer", "verify")
        print("Former leader caught up. Removing two followers.", flush=True)
        payment = cli("sign", "alice", "bob", "1")
        offline = [i for i in voters if i != new][:2]
        for i in offline:
            stop(i, crash=True)
        error = cli("submit", data=payment, reject=True)
        if not any(reason in error for reason in ("leadership changed", "outcome unknown", "no leader")):
            raise RuntimeError(error)
        time.sleep(2.7)
        rows = status()
        if set(rows) != set(active) or rows[new][0] == new or any(v[2] != 2 for v in rows.values()):
            raise RuntimeError(f"minority retained leadership or committed: {rows}")
        print("Two voters could not commit. Restarting all four from disk.", flush=True)
        for i in list(active):
            stop(i)
        for i in voters:
            start(i)
        # The minority may have persisted the unacknowledged transaction.
        time.sleep(3.5)
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            rows = status()
            if len(rows) == 4 and len(set(rows.values())) == 1 and rows[1][0]:
                break
            time.sleep(.2)
        else:
            raise RuntimeError("nodes failed to converge after restart")
        h = rows[1][2]
        if h == 2:
            cli("submit", data=payment)
        agree(3)
        cli("verify")
        for name, value in [("alice", 999789), ("bob", 211)]:
            line = cli("balance", name)
            if not line.startswith(f"{name} {value} SVRZ "):
                raise RuntimeError(line)
            print(line.strip())
        # Two individually valid transactions spend the same nonce.
        signed = [cli("sign", "alice", "bob", str(n)) for n in (10, 11)]

        def submit_once(raw):
            return subprocess.run([*command, "-home", client, "submit"], env=env,
                                  input=raw, text=True, capture_output=True, timeout=15)

        with ThreadPoolExecutor(max_workers=2) as workers:
            attempts = list(workers.map(submit_once, signed))
        if sorted(p.returncode for p in attempts) != [0, 1]:
            raise RuntimeError("expected exactly one competing transaction to commit")
        current = agree(4)
        lagging = next(i for i in voters if i != current)
        stop(lagging, crash=True)
        for _ in range(8):
            cli("pay", "bob", "alice", "1")
        agree(12)
        start(lagging)
        agree(12)
        cli("verify")
        for i in list(active):
            stop(i)
        print("PASS  Election, transfer, replay rejection, failover, catch-up, "
              "quorum loss, restart, competing transfers and full verification")
    except BaseException:
        for path in sorted(base.glob("*.log")):
            print(path.name, path.read_text()[-1800:], file=sys.stderr)
        raise
    finally:
        for proc in active.values():
            proc.kill()
            proc.wait()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        if len(sys.argv) == 2:
            exe = Path(sys.argv[1]).resolve()
        else:
            exe = root / "sznet"
            subprocess.run(["go", "build", "-o", exe, "./cmd/sznet"], cwd=ROOT, check=True)
        exercise(root, exe)
