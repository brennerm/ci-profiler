"""Runs two jobs at once in pods, as ARC's default mode would, then two with each
of the last real GitLab Runners and its Kubernetes executor, and checks what the DaemonSet's agent
reports. The arguments are a command that works like kubectl.

It runs commands through the agent's pod, so nothing has to be reachable from here.
GitHub's API is played by a pod, which the agent uses while the test runs.
"""
import json, pathlib, shlex, subprocess, sys, time
import fakegitlab, gitlab_versions

KUBECTL, ROOT = sys.argv[1:], pathlib.Path(__file__).resolve().parents[1]
NS, SECRET, IMAGE = "ci-profiler-test", fakegitlab.SECRET, "python:3.14-slim"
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
    """A pod whose listener starts a process called Runner.Worker, whose children are steps.
    A new cluster's DNS may take a moment, so it tries until the API answers."""
    steps = f"""
        GITHUB_ACTION=__run bash /tmp/burn.sh job{n} 2
        GITHUB_ACTION=__run_2 bash -c "{GET} http://api.{NS}.svc/{n}000000 && python3 -c 'b = bytes([1]) * ({n} * 100 << 20); import time; time.sleep(1)' && dd if=/dev/zero of=/tmp/w bs=1M count={n * 50} status=none; true"
        true"""
    env = {"GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": RUN, "GITHUB_RUN_ATTEMPT": "1", "GITHUB_SERVER_URL": "https://github.com",
           "GITHUB_WORKFLOW": "CI", "GITHUB_REF_NAME": "main", "RUNNER_NAME": f"runner-{n}", "TOKEN": SECRET, "BURN": BURN, "STEPS": steps}
    return pod(f"runner-{n}", f'printf %s "$BURN" >/tmp/burn.sh; cp /bin/bash /tmp/Runner.Worker; until {GET} http://api.{NS}.svc/started/{n}; do sleep 1; done; /tmp/Runner.Worker -c "$STEPS"; true',
               env=env, securityContext={"runAsUser": 1001})


def apply(*objects):
    kubectl("apply", "-f", "-", stdin=json.dumps({"apiVersion": "v1", "kind": "List", "items": list(objects)}))


CONFIG = f"""concurrent = 2
check_interval = 1
[[runners]]
  name = "test"
  url = "http://gitlab.{NS}.svc"
  token = "test"
  executor = "kubernetes"
  [runners.kubernetes]
    namespace = "{NS}"
    image = "alpine"
"""


def gitlab(version, first):
    """Lets a GitLab Runner run two jobs. The first one has a service, which also
    works after the last stage. The other one had a pod before that couldn't start."""
    print("GitLab Runner", version)
    hashes = {first: "md5sum", first + 1: "sha1sum"}
    kubectl("-n", NS, "delete", "pod", "first-try", "gitlab", "gitlab-runner", "--ignore-not-found", "--grace-period=1")  # of the version before
    apply(pod("first-try", "true", env={"CI_JOB_ID": f"{RUN}{first + 1}"}))
    deadline = time.time() + 60
    while f"job {RUN}{first + 1}: its containers ended" not in kubectl("-n", "ci-profiler", "logs", "ds/ci-profiler") and time.time() < deadline:
        time.sleep(1)
    download = f"wget -qO /dev/null http://api.{NS}.svc/3000000"
    # The last command must not pass for a stage of another job.
    jobs = [fakegitlab.job(int(f"{RUN}{n}"), [f"timeout 2 {cmd} /dev/zero || true", download, "(head -c 50m /dev/zero; sleep 1.5) | tail -c 50m >/dev/null", "echo hi >result", "mkdir -p /tmp/scripts-1-9 && echo true >/tmp/scripts-1-9/x && sh /tmp/scripts-1-9/x"],
                           ["sleep 0.3"], [{"name": "alpine", "command": ["sh", "-c", "while :; do sleep 0.2; done"]}] * (n == first)) for n, cmd in hashes.items()]
    apply({"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": {"name": "gitlab-runner", "namespace": NS},
           "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "admin"}, "subjects": [{"kind": "ServiceAccount", "name": "default", "namespace": NS}]},
          {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "gitlab", "namespace": NS}, "spec": {"selector": {"app": "gitlab"}, "ports": [{"port": 80}]}},
          pod("gitlab", command=["python3", "-c", (ROOT / "test/fakegitlab.py").read_text(), json.dumps(jobs)]),
          pod("gitlab-runner", 'echo "$CONFIG" >/etc/gitlab-runner/config.toml; exec gitlab-runner run', env={"CONFIG": CONFIG}, container={"image": f"gitlab/gitlab-runner:{version}"}, automountServiceAccountToken=True))
    want, deadline = {f"{RUN}{n}" for n in hashes}, time.time() + 240
    while not want <= set(agent("ls", OUT).split()) and time.time() < deadline:
        time.sleep(1)
    print(kubectl("-n", "ci-profiler", "logs", "ds/ci-profiler"))
    done, deadline = {"states": {}}, time.time() + 20
    while done["states"] != dict.fromkeys(want, "success") and time.time() < deadline:  # shortly after the report
        done = json.loads(kubectl("-n", NS, "exec", "gitlab", "--", "python3", "-c", "import urllib.request as u; print(u.urlopen('http://127.0.0.1').read().decode())"))
    check("GitLab: the runner finished both jobs", done["states"] == dict.fromkeys(want, "success"), done["states"])
    check("GitLab: one report per job", {d for d in agent("ls", OUT).split() if d.startswith(RUN) or d == "9"} == {f"{RUN}{n}" for n in range(1, first + 2)})
    if failed:
        print(kubectl("-n", NS, "logs", "gitlab-runner"), *done["log"].values(), sep="\n")
        return
    for n, cmd in hashes.items():
        raw = agent("cat", f"{OUT}/{RUN}{n}/report.json")
        rec, steps = fakegitlab.verify(check, f"job {n}", raw, f"{RUN}{n}", cmd, ["prepare_script", "get_sources", "step_script", "after_script", "upload_artifacts_on_success", "cleanup_file_variables"], "sh" if n == first else None)
        script = steps["step_script"]
        check(f"job {n}: ends with its last stage", rec["duration_ms"] - steps["cleanup_file_variables"]["end_ms"] < 1, rec["duration_ms"])
        check(f"job {n}: download through a service", any(c["host"].startswith(f"api.{NS}.svc") and 3e6 <= c["rx"] < 3.2e6 for c in rec["conns"]), rec["conns"])
        check(f"job {n}: memory", 48 <= script["mem_peak"] / (1 << 20) < 60, f"{script['mem_peak'] / (1 << 20):.0f} MB")


def rollout():
    kubectl("-n", "ci-profiler", "rollout", "status", "ds/ci-profiler", "--timeout=120s")


kubectl("delete", "namespace", NS, "--ignore-not-found")
ARGS = json.loads(kubectl("-n", "ci-profiler", "get", "ds/ci-profiler", "-o", "json"))["spec"]["template"]["spec"]["containers"][0]["args"]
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
    for i, version in enumerate(gitlab_versions.versions()):
        if not failed:
            gitlab(version, 3 + 2 * i)
finally:
    kubectl("delete", "namespace", NS, "--ignore-not-found", fail=False)
    # Back to GitHub's real API.
    kubectl("-n", "ci-profiler", "patch", "ds/ci-profiler", "-p", json.dumps({"spec": {"template": {"spec": {"containers": [{"name": "agent", "args": ARGS}]}}}}))
    rollout()
sys.exit(f"{len(failed)} failed" if failed else 0)
