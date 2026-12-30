#!/usr/bin/env python3
"""Build both versions, migrate test balances and compare the committed tips."""

from contextlib import contextmanager
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import time

from network import endpoints, ROOT


def run(cmd, *args, fail=False):
    p = subprocess.run([*cmd, *args], text=True, capture_output=True, timeout=30)
    if bool(p.returncode) != fail:
        raise RuntimeError(f"{args} exit {p.returncode}: {p.stderr}")
    return p.stdout


def wait_for_tip(cmd, height):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        time.sleep(.3)
        result = subprocess.run([*cmd, "verify"], text=True, capture_output=True, timeout=15)
        tips = re.findall(r"leader=[1-4] term=\d+ height=(\d+) tip=(\w+)", result.stdout)
        if not result.returncode and len(tips) == 4 and len(set(tips)) == 1 and int(tips[0][0]) == height:
            return tips[0][1]
    raise RuntimeError(f"voters failed to agree at {height}: {result.stderr}")


@contextmanager
def network(cmd):
    processes = []
    try:
        for i in range(1, 5):
            processes.append(subprocess.Popen([*cmd, "run", str(i)], stderr=subprocess.DEVNULL))
        yield
    finally:
        for p in processes:
            p.terminate()
        for p in processes:
            p.wait(timeout=10)


def test(base, source):
    secret = base / "first.pass"
    next_secret = base / "second.pass"
    for path in (secret, next_secret):
        path.touch(mode=0o600)
        path.write_text(secrets.token_hex(32))
    for tool in ("sz", "sznet"):
        for name, directory in [("old", source), ("new", ROOT)]:
            subprocess.run(["go", "build", "-buildvcs=false", "-o", base / name, f"./cmd/{tool}"],
                           cwd=directory, check=True)
        home = base / tool
        dest = base / f"{tool}-encrypted"
        old = [base / "old", "-home", home]
        current = [base / "new", "-pass-file", secret]
        new = [*current, "-home", dest]
        migrate = [*current, "-home", home, "migrate", dest]
        if tool == "sznet":
            run(old, "init", *endpoints())
            with network(old):
                wait_for_tip(old, 0)
                run(old, "pay", "alice", "bob", "71")
                tip = wait_for_tip(old, 1)
                run(migrate, fail=True)
        else:
            run(old, "init")
            run(old, "pay", "alice", "bob", "71")
            tip = run(old, "status").split()[-1]
        address = run(old, "address", "alice")
        run(migrate)
        run(migrate, fail=True)
        if run(new, "address", "alice") != address:
            raise RuntimeError("wallet changed")
        for path in home.rglob("*.seed"):
            if path.read_bytes() in (dest / path.relative_to(home)).read_bytes():
                raise RuntimeError("plaintext seed in destination")
        if tool == "sznet":
            with network(new):
                if wait_for_tip(new, 1) != tip:
                    raise RuntimeError("changed network tip")
                run(new, "pay", "bob", "alice", "1")
                wait_for_tip(new, 2)
        else:
            run(new, "verify", tip)
            run(new, "pay", "bob", "alice", "1")
        role = ["client"] if tool == "sznet" else []
        run(new, "-new-pass-file", next_secret, "passwd", *role)
        run(new, "address", "alice", fail=True)
        if run([base / "new", "-pass-file", next_secret, "-home", dest], "address", "alice") != address:
            raise RuntimeError("rewrap changed wallet")
        print(f"PASS  {tool} migration, tip {tip[:16]}…, next transfer and passphrase change")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        test(Path(temp), Path(sys.argv[1]).resolve())
