"""Runs two jobs at once in pods, as ARC's default mode would, and checks what the
DaemonSet's agent reports. The arguments are a command that works like kubectl.

It runs commands through the agent's pod, so nothing has to be reachable from here.
GitHub's API is played by a pod, which the agent uses while the test runs.
"""
import json, pathlib, shlex, subprocess, sys, time

KUBECTL, ROOT = sys.argv[1:], pathlib.Path(__file__).resolve().parents[1]
NS, SECRET, IMAGE = "ci-profiler-test", "hunter2-do-not-leak", "python:3.14-slim"
OUT = "/var/lib/ci-profiler"
RUN = str(int(time.time()))  # reports stay on the node, so tell them apart
failed = []
sys.stdout.reconfigure(line_buffering=True)


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def kubectl(*args, stdin=None, fail=True):
    # ssh passes one string to a shell, so quote what isn't plain.
    args = [shlex.quote(a) for a in args] if "ssh" in KUBECTL[0] else args
    p = subprocess.run([*KUBECTL, *args], input=stdin, capture_output=True, text=True, timeout=300)
    if p.returncode and fail:
        raise RuntimeError(f"kubectl {' '.join(args)[:200]}: {p.stderr}")
    return p.stdout


def agent(*cmd):
    return kubectl("-n", "ci-profiler", "exec", "ds/ci-profiler", "--", *cmd)


# GET /N sends N bytes. Everything else is GitHub's list of a run's jobs, whose
# start times come from the runner pods: GET /started/JOB.
API = """
import http.server, json, time
started = {}
iso = lambda t: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t))
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        path = self.path.split("?")[0].strip("/")
        if path.startswith("started/"):
            started[int(path[8:])] = time.time()
            body = b""
        elif path.isdigit():
            body = bytes(int(path))
        elif path.startswith("repos/"):
            step = lambda name, n, a, b: {"name": name, "number": n, "status": "completed", "conclusion": "success", "started_at": iso(a), "completed_at": iso(b)}
            body = json.dumps({"total_count": len(started), "jobs": [
                {"id": RUN * 10 + n, "name": f"job {n}", "runner_name": f"runner-{n}", "status": "completed", "started_at": iso(t),
                 "steps": [step("Burn", 2, t, t + 2), step("Fetch", 3, t + 2, t + 4)]} for n, t in started.items()]}).encode()
        else:
            body = b"ok"
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("", 80), H).serve_forever()
""".replace("RUN", RUN)

GET = "python3 -c 'import sys, urllib.request; urllib.request.urlopen(sys.argv[1]).read()' "
BURN = (ROOT / "test/burn.sh").read_text()


def pod(name, script=None, command=None, env={}, **spec):
    c = {"name": "runner", "image": IMAGE, "command": command or ["bash", "-c", script], "env": [{"name": k, "value": v} for k, v in env.items()]}
    c.update(spec.pop("container", {}))
    return {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "namespace": NS, "labels": {"app": name}},
            "spec": {"restartPolicy": "Never", "automountServiceAccountToken": False, "containers": [c], **spec}}


def runner(n):
    """A pod whose listener starts a process called Runner.Worker, whose children are steps."""
    steps = f"""
        GITHUB_ACTION=__run bash /tmp/burn.sh job{n} 2
        GITHUB_ACTION=__run_2 bash -c "{GET} http://api.{NS}.svc/{n}000000 && python3 -c 'b = bytes([1]) * ({n} * 100 << 20); import time; time.sleep(1)' && dd if=/dev/zero of=/tmp/w bs=1M count={n * 50} status=none; true"
        true"""
    env = {"GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": RUN, "GITHUB_RUN_ATTEMPT": "1", "GITHUB_SERVER_URL": "https://github.com",
           "GITHUB_WORKFLOW": "CI", "GITHUB_REF_NAME": "main", "RUNNER_NAME": f"runner-{n}", "TOKEN": SECRET, "BURN": BURN, "STEPS": steps}
    return pod(f"runner-{n}", f'printf %s "$BURN" >/tmp/burn.sh; cp /bin/bash /tmp/Runner.Worker; {GET} http://api.{NS}.svc/started/{n}; /tmp/Runner.Worker -c "$STEPS"; true',
               env=env, securityContext={"runAsUser": 1001})


def apply(*objects):
    kubectl("apply", "-f", "-", stdin=json.dumps({"apiVersion": "v1", "kind": "List", "items": list(objects)}))


def rollout():
    kubectl("-n", "ci-profiler", "rollout", "status", "ds/ci-profiler", "--timeout=120s")


kubectl("delete", "namespace", NS, "--ignore-not-found")
try:
    apply({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS}},
          {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "api", "namespace": NS}, "spec": {"selector": {"app": "api"}, "ports": [{"port": 80}]}},
          pod("api", command=["python3", "-c", API], container={"readinessProbe": {"httpGet": {"path": "/", "port": 80}, "periodSeconds": 1}}))
    kubectl("-n", NS, "wait", "--for=condition=Ready", "pod/api", "--timeout=180s")
    kubectl("-n", "ci-profiler", "patch", "ds/ci-profiler", "--type=json", "-p", json.dumps(
        [{"op": "add", "path": "/spec/template/spec/containers/0/args/-", "value": v} for v in ("-api", f"http://api.{NS}.svc", "-out", OUT)]))
    rollout()

    unrelated = pod("unrelated", 'printf %s "$BURN" >/tmp/burn.sh; bash /tmp/burn.sh unrelated 5', env={"BURN": BURN})
    apply(unrelated, runner(1), runner(2))
    for name in ("runner-1", "runner-2", "unrelated"):
        kubectl("-n", NS, "wait", "--for=jsonpath={.status.phase}=Succeeded", f"pod/{name}", "--timeout=120s")
    want, deadline = {f"{RUN}1", f"{RUN}2"}, time.time() + 40
    while not want <= set(agent("ls", OUT).split()) and time.time() < deadline:
        time.sleep(1)
    print(kubectl("-n", "ci-profiler", "logs", "ds/ci-profiler"))
    check("one report per job", want <= set(agent("ls", OUT).split()))
    pods = json.loads(kubectl("-n", "ci-profiler", "get", "pods", "-l", "app=ci-profiler", "-o", "json"))["items"]
    check("agent never restarted", all(c["restartCount"] == 0 for p in pods for c in p["status"]["containerStatuses"]))

    for n in () if failed else (1, 2):
        raw = agent("cat", f"{OUT}/{RUN}{n}/report.json")
        r = json.loads(raw)
        rec = r["recording"]
        labels = {p["label"] for p in rec["procs"]}
        check(f"job {n}: name and steps from the API", (r["job_name"], [s["name"] for s in r["steps"]]) == (f"job {n}", ["Burn", "Fetch"]), [s["name"] for s in r["steps"]])
        check(f"job {n}: only its own processes", f"burn-job{n}" in labels and f"burn-job{3 - n}" not in labels and "burn-unrelated" not in labels, labels)
        burn, fetch = r["steps"][0], r["steps"][-1]
        check(f"job {n}: CPU time", 0.8 < burn["avg_cores"] < 1.1, burn["avg_cores"])
        rx = fetch["stat"]["rx"]
        check(f"job {n}: download through a service", n * 1e6 <= rx <= n * 1e6 * 1.03 + 20000, rx)
        hosts = {d["host"] for d in r["downloads"]}
        check(f"job {n}: host name from the cluster's DNS", any(h.startswith(f"api.{NS}.svc") for h in hosts), hosts)
        mem = fetch["mem_peak"] / (1 << 20)
        check(f"job {n}: memory", n * 100 <= mem < n * 100 + 30, f"{mem:.0f} MB")
        written = fetch["stat"]["disk_written"] / (1 << 20)
        check(f"job {n}: disk writes", n * 50 <= written < n * 50 + 3, f"{written:.1f} MB")
        check(f"job {n}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw, rec["lost"])
finally:
    kubectl("delete", "namespace", NS, "--ignore-not-found", fail=False)
    # Back to GitHub's real API.
    kubectl("apply", "-f", "-", stdin=(ROOT / "kubernetes/ci-profiler.yaml").read_text())
    rollout()
sys.exit(f"{len(failed)} failed" if failed else 0)
