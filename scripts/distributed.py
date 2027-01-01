#!/usr/bin/env python3
"""Private four-validator rehearsal, either local processes or isolated Docker hosts."""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time

from network import ROOT, endpoints

VOTERS = range(1, 5)
ROLES = ["client", "observer"] + [f"node-{i}" for i in VOTERS]


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


class Rehearsal:
    def __init__(self, base, binary, docker):
        self.base, self.binary, self.docker = base, binary, docker
        self.name = "sz6-" + secrets.token_hex(6)
        self.active = {}
        self.hosts = endpoints()
        self.public = base / "public"
        self.public.mkdir()

    def container(self, *args, check=True):
        return subprocess.run(["docker", *args], check=check, capture_output=True,
                              text=True, timeout=60).stdout.strip()

    def setup(self):
        if self.docker:
            subnet = f"172.29.{secrets.randbelow(254)}"
            self.hosts = [f"{subnet}.{10+i}:18701" for i in VOTERS]
            self.container("network", "create", "--internal", "--subnet", subnet + ".0/24",
                           "--ip-range", subnet + ".128/25", self.name)
            build = self.base / "image"
            build.mkdir()
            shutil.copy(self.binary, build / "sznet")
            (build / "Dockerfile").write_text("FROM scratch\nCOPY sznet /sznet\nENTRYPOINT [\"/sznet\"]\n")
            self.container("build", "--network", "none", "-t", self.name, str(build))
        for role in ROLES:
            root = self.base / role
            root.mkdir()
            pw = root / "secret"
            pw.touch(mode=0o600)
            pw.write_text(secrets.token_hex(32))

    def command(self, role, *args, server=False):
        root = self.base / role
        if not self.docker:
            return [self.binary, "-home", root / "home", "-pass-file", root / "secret", *args]
        options = ["docker", "run", "--rm", "--network", self.name, "--read-only",
                   "--cap-drop=ALL", "--security-opt=no-new-privileges",
                   "--user", f"{os.getuid()}:{os.getgid()}", "-v", f"{root}:/role"]
        if not server:
            options.append("-i")  # Forward stdin for offline proof verification.
        if server:
            ip = self.hosts[int(role[-1])-1].split(":")[0]
            options += ["--ip", ip, "--name", self.name + "-" + role]
        return [*options, self.name, "-home", "/role/home", "-pass-file", "/role/secret", *args]

    def cli(self, role, *args, reject=False, data=None):
        p = subprocess.run(self.command(role, *args), capture_output=True, text=True, input=data,
                           timeout=45, env=dict(os.environ, GORACE="atexit_sleep_ms=0 halt_on_error=1"))
        require((p.returncode != 0) == reject and "DATA RACE" not in p.stderr,
                f"{role} {args[0]} exit {p.returncode}: {p.stderr}")
        return p.stderr if reject else p.stdout

    def enroll(self):
        for role in ROLES:
            fields = [role]
            if role.startswith("node-"):
                fields = [role[-1], self.hosts[int(role[-1])-1]]
            self.cli(role, "enroll", *fields)
            shutil.copy(self.base / role / "home/public.json", self.public / (role + ".json"))
        p = subprocess.run([self.binary, "assemble", self.public], text=True, check=True,
                           capture_output=True, timeout=20)
        pin = re.search(r"Roster fingerprint: ([a-f0-9]{64})", p.stderr)[1]
        self.pin = pin
        for role in ROLES:
            root = self.base / role
            roster = root / "roster.json"
            roster.write_text(p.stdout)
            path = "/role/roster.json" if self.docker else str(roster)
            if role == "node-1":
                err = self.cli(role, "join", path, "0" * 64, reject=True)
                require("fingerprint" in err, "wrong roster was not rejected")
            self.cli(role, "join", path, pin)
            dirs = [x.name for x in (root / "home").iterdir() if x.is_dir()]
            require(dirs == [role], "cross-role key material")
        print("Six separate homes pinned the same roster.", flush=True)

    def start(self, i):
        role = f"node-{i}"
        cmd = self.command(role, "run", str(i), server=True)
        with (self.base / f"{i}.log").open("a") as log:
            self.active[i] = subprocess.Popen(cmd, stdout=log, stderr=log,
                                              env=dict(os.environ, GORACE="atexit_sleep_ms=0 halt_on_error=1"))

    def stop(self, i, crash=False):
        p = self.active[i]
        if self.docker:
            self.container("kill" if crash else "stop", f"{self.name}-node-{i}")
        elif crash:
            p.kill()
        else:
            p.terminate()
        code = p.wait(timeout=15)
        del self.active[i]
        expected = (137 if self.docker else -9) if crash else 0
        require(code == expected, f"node {i} exit {code}")

    def wait_height(self, height):
        deadline = time.monotonic() + 35
        while time.monotonic() < deadline:
            require(all(p.poll() is None for p in self.active.values()), "voter exited")
            try:
                s = self.cli("observer", "-observer", "status")
            except RuntimeError as exc:
                if "no reachable voters" not in str(exc):
                    raise
                continue
            rows = re.findall(r"node=(\d) mode=distributed .*?height=(\d+) tip=(\w+)", s)
            if ({int(row[0]) for row in rows} == set(self.active)
                    and all(int(row[1]) == height for row in rows)
                    and len({row[2] for row in rows}) == 1):
                print(f"{len(rows)} matching voters at height {height}", flush=True)
                return rows[0][2]
            time.sleep(.25)
        raise RuntimeError(f"no agreement at height {height}")

    def run(self):
        self.setup()
        self.enroll()
        for i in VOTERS:
            self.start(i)
        self.wait_height(0)
        self.cli("observer", "preflight")
        # Miss the next coordinator slot. Queue after the current start window
        # so the wallet can exit before another validator takes over.
        while not 1.15 < time.time() % 4 < 1.35:
            time.sleep(.04)
        missed = int(time.time() // 4) + 1
        offline = missed % 4 + 1
        self.stop(offline, crash=True)
        receipt = self.cli("client", "queue", "alice", "bob", "250")
        require("Queued height=1" in receipt, receipt)
        print(f"Validator {offline} stopped, wallet exited, awaiting automatic replacement.", flush=True)
        self.wait_height(1)
        proof = json.loads(self.cli("observer", "proof"))
        cert = json.loads(base64.b64decode(proof["Records"][0]))
        require(cert["Round"] > missed and cert["Round"] % 4 + 1 != offline, "wrong takeover slot")
        print(f"Validator {cert['Round'] % 4 + 1} completed the payment.", flush=True)
        self.stop(next(iter(self.active)), crash=True)
        err = self.cli("client", "pay", "bob", "alice", "40", reject=True)
        require("three verified" in err, err)
        for i in VOTERS:
            if i not in self.active:
                self.start(i)
        self.wait_height(1)  # No wallet sync.
        self.cli("client", "pay", "bob", "alice", "40")
        tip = self.wait_height(2)
        self.cli("observer", "preflight")
        require("bob 210 SVRZ nonce 1" in self.cli("client", "balance", "bob"), "unexpected balance")
        history = self.cli("observer", "proof")
        for i in list(self.active):
            self.stop(i)
        self.cli("observer", "check-proof", tip, data=history)
        # A separate reader only needs a public manifest and independently held pins.
        reader = self.base / "offline"
        reader.mkdir()
        shutil.copy(self.base / "observer/roster.json", reader / "network.json")
        for pin in [self.pin, "0" * 64]:
            check = subprocess.run([self.binary, "-home", reader, "check-proof", tip, pin],
                                   input=history, text=True, capture_output=True, timeout=15,
                                   env=dict(os.environ, GORACE="atexit_sleep_ms=0 halt_on_error=1"))
            if pin == self.pin:
                require(check.returncode == 0 and "height=2" in check.stdout, check.stderr)
            else:
                require(check.returncode != 0 and "fingerprint mismatch" in check.stderr, check.stderr)
        print("PASS  Independent enrollment, automatic takeover, catch-up, quorum loss and offline replay")

    def close(self):
        for i, proc in self.active.items():
            if self.docker:
                self.container("rm", "-f", f"{self.name}-node-{i}", check=False)
            if proc.poll() is None:
                proc.kill()
            proc.wait()
        if self.docker:
            self.container("network", "rm", self.name, check=False)
            self.container("image", "rm", self.name, check=False)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--docker", action="store_true")
    parser.add_argument("binary", nargs="?", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        exe = args.binary.resolve() if args.binary else root / "sznet"
        if not args.binary:
            subprocess.run(["go", "build", "-o", exe, "./cmd/sznet"], cwd=ROOT, check=True,
                           env=dict(os.environ, CGO_ENABLED="0"))
        lab = Rehearsal(root, exe, args.docker)
        try:
            lab.run()
        except BaseException:
            for path in sorted(root.glob("*.log")):
                print(path.name, path.read_text()[-1200:])
            raise
        finally:
            lab.close()
