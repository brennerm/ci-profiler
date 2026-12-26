#!/usr/bin/env python3
"""Loads report.json files into the local Tempo and Prometheus, with the agent from `make build`.

Usage: load.py FILE_OR_DIRECTORY...
Loading a report again is harmless: trace IDs and timestamps stay the same.
"""
import datetime, json, os, pathlib, platform, subprocess, sys, time, urllib.parse, urllib.request

TEMPO, PROM, GRAFANA = "http://localhost:4318/v1/traces", "http://localhost:9090/api/v1/otlp/v1/metrics", "http://localhost:3000"
ARCH = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine(), platform.machine())
AGENT = pathlib.Path(__file__).resolve().parents[1] / f"bin/agent-linux-{ARCH}"
# Without the caller's own settings, such as headers with a token for another backend.
ENV = {**{k: v for k, v in os.environ.items() if not k.startswith("OTEL_EXPORTER_OTLP_")},
       "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": TEMPO, "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": PROM}


def load(path):
    if subprocess.run([AGENT, "export", "-in", path], env=ENV).returncode:
        sys.exit(f"{path} wasn't loaded completely")
    rep = json.loads(path.read_text())
    rec = rep["recording"]
    started = datetime.datetime.fromisoformat(rec["started_at"])
    job_id = rep["job_id"] or started.astimezone().strftime("local-%Y%m%d-%H%M%S")  # as in internal/otlp
    start = started.timestamp() * 1000
    q = urllib.parse.urlencode({"var-job": job_id, "from": int(start) - 1000, "to": int(start + rec["duration_ms"]) + 1000})
    print(f"{rep['job_name'] or job_id}\n  {GRAFANA}/d/ci-job?{q}")


def wait_ready(url):
    for _ in range(60):
        try:
            return urllib.request.urlopen(url, timeout=2).close()
        except OSError:  # also HTTP errors: Tempo answers 503 while starting
            time.sleep(1)
    sys.exit(f"{url} isn't ready. Is the stack running? (make viz)")


files = []
for a in map(pathlib.Path, sys.argv[1:]):
    files += sorted(a.rglob("report.json")) if a.is_dir() else [a]
if not files:
    sys.exit("usage: load.py FILE_OR_DIRECTORY... (no report.json found)")
if not AGENT.exists():
    sys.exit(f"{AGENT} is missing. Build it with: make build")
wait_ready("http://localhost:3200/ready")
wait_ready("http://localhost:9090/-/ready")
for f in files:
    load(f)
