#!/usr/bin/env python3
"""Fetches new reports from the VM and loads them into the local Grafana setup.

It pulls, so the VM needs no access to this machine. Ctrl+C stops it.
"""
import json, pathlib, re, subprocess, sys, time

HERE = pathlib.Path(__file__).resolve().parent
REPORTS, LOAD = HERE / ".state/reports", HERE.parents[1] / "viz/load.py"


def vm(cmd):
    return subprocess.run([HERE / "ssh.sh", cmd], capture_output=True, text=True, timeout=30)


REPORTS.mkdir(parents=True, exist_ok=True)
print("watching for new reports", flush=True)
while True:
    for name in vm("ls /var/lib/ci-profiler").stdout.split():
        target = REPORTS / name / "report.json"
        # Names and contents come from the VM, so don't trust them.
        if not re.fullmatch(r"(unknown-)?[0-9][0-9.-]{0,40}", name) or target.exists():
            continue
        got = vm(f"head -c 50000000 /var/lib/ci-profiler/{name}/report.json")
        try:
            json.loads(got.stdout)
        except ValueError:
            continue  # try again next time
        target.parent.mkdir(exist_ok=True)
        target.write_text(got.stdout)
        subprocess.run([sys.executable, LOAD, target])
        sys.stdout.flush()
    if "--once" in sys.argv:
        break
    time.sleep(3)
