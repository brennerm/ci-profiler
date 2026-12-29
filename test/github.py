"""Lets two real GitHub Actions runners run a job each at once, from a fake GitHub, and
checks that the daemon recognises them. Needs root. For a certain version of the
runner: github.py AGENT 2.339.1"""
import http.server, json, os, platform, shutil, signal, subprocess, sys, tempfile, threading, time, urllib.request, uuid

AGENT, HERE = os.path.abspath(sys.argv[1]), os.path.dirname(os.path.abspath(__file__))
SECRET = "hunter2-do-not-leak"
JWT = "eyJhbGciOiJub25lIn0.e30."  # {"alg":"none"} and {}: the runner parses it
RELEASES = "https://github.com/actions/runner/releases"
JOBS = (1, 2)
tmp = tempfile.mkdtemp()
out = f"{tmp}/reports"
failed = []


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


ids = {str(uuid.uuid4()): n for n in JOBS}  # GitHub's internal ones
started, done = {}, {}


def job(guid):
    """What GitHub sends to a runner, as far as it is needed."""
    n = ids[guid]
    text = lambda d: {"t": 2, "d": [{"k": k, "v": v} for k, v in d.items()]}
    mapping = lambda d: {"type": 2, "map": [{"Key": k, "Value": v} for k, v in d.items()]}
    step = lambda i, reference, inputs={}: {"type": "action", "id": str(uuid.uuid4()), "name": f"__step{i}", "contextName": f"__step{i}", "condition": "success()",
                                            "enabled": True, "reference": reference, "inputs": mapping(inputs)}
    run = lambda i, script: step(i, {"type": "script"}, {"script": script})
    local = lambda i, path: step(i, {"type": "repository", "repositoryType": "self", "path": path})
    return {
        "messageType": "RunnerJobRequest", "plan": {"scopeIdentifier": guid, "planType": "actions", "version": 12, "planId": guid}, "timeline": {"id": guid},
        "jobId": guid, "jobDisplayName": f"job {n}", "jobName": f"job{n}", "requestId": n,
        "variables": {"system.github.token": {"value": SECRET, "isSecret": True}, "system.github.job": {"value": f"job{n}"}},
        "resources": {"endpoints": [{"name": "SystemVssConnection", "url": f"{url}/run/", "authorization": {"scheme": "OAuth", "parameters": {"AccessToken": JWT}}}]},
        "contextData": {"github": text({"server_url": "https://github.com", "api_url": url, "repository": "o/r", "run_id": "7", "run_attempt": "1", "workflow": "CI",
                                        "event_name": "push", "ref_name": "main", "sha": "a" * 40})},
        "environmentVariables": [mapping({"TOKEN": SECRET})],
        "steps": [run(1, f"cp -r {HERE} ."), run(2, f"test/burn.sh job{n} 2"), local(3, "./test/composite"), local(4, "./test/js-action")],
    }


class GitHub(http.server.BaseHTTPRequestHandler):
    def answer(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or "{}")
        path, code, reply = self.path.split("?")[0], 200, {}
        if path.endswith("/session") and self.command == "POST":
            reply = {**body, "sessionId": str(uuid.uuid4())}
        elif path.endswith("/message"):  # each runner has its own path
            guid = {f"/{n}/message": guid for guid, n in ids.items()}[path]
            if guid in started:
                time.sleep(1)
                code = 202
            else:
                started[guid] = time.time()
                reply = {"messageId": 1, "messageType": "RunnerJobRequest", "body": json.dumps({"id": guid, "runner_request_id": guid, "run_service_url": f"{url}/run/"})}
        elif path == "/run/acquirejob":
            reply = job(body["jobMessageId"])
        elif path == "/run/renewjob":
            reply = {"lockedUntil": iso(time.time() + 600)}
        elif path == "/run/completejob":
            done[body["jobId"]] = body
        elif path == "/repos/o/r/actions/runs/7/attempts/1/jobs":  # with what the runners said, and as precise as GitHub
            second = lambda s: s[:19] + "Z"
            jobs = [{"id": 100 + n, "name": f"job {n}", "runner_name": f"runner-{n}", "started_at": iso(started.get(guid, 0)), "status": "completed" if guid in done else "in_progress",
                     "steps": [{"name": s["name"], "number": s["number"], "status": "completed", "conclusion": "success", "started_at": second(s["started_at"]), "completed_at": second(s["completed_at"])}
                               for s in done.get(guid, {}).get("stepResults", [])]} for guid, n in ids.items()]
            reply = {"total_count": len(jobs), "jobs": jobs}
        reply = json.dumps(reply).encode() if code == 200 else b""
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(reply)))
        self.end_headers()
        try:
            self.wfile.write(reply)
        except BrokenPipeError:  # the runner asks anew when its state changes
            pass

    do_GET = do_POST = do_DELETE = answer

    def log_message(self, *a):
        pass


iso = lambda t: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t))
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), GitHub)
threading.Thread(target=server.serve_forever, daemon=True).start()
url = f"http://127.0.0.1:{server.server_port}"

version = sys.argv[2] if len(sys.argv) > 2 else urllib.request.urlopen(f"{RELEASES}/latest").url.rpartition("/v")[2]
arch = {"x86_64": "x64", "aarch64": "arm64"}[platform.machine()]
print("GitHub Actions runner", version)
os.mkdir(f"{tmp}/1")
subprocess.run(["curl", "-sSfLo", f"{tmp}/runner.tgz", f"{RELEASES}/download/v{version}/actions-runner-linux-{arch}-{version}.tar.gz"], check=True)
subprocess.run(["tar", "xzf", f"{tmp}/runner.tgz", "-C", f"{tmp}/1"], check=True)
subprocess.run(["cp", "-al", f"{tmp}/1", f"{tmp}/2"], check=True)
for n in JOBS:  # as config.sh would, but with a token instead of a key
    files = {".runner": {"agentId": n, "agentName": f"runner-{n}", "poolId": 1, "poolName": "Default", "disableUpdate": True, "workFolder": "_work",
                         "gitHubUrl": "https://github.com/o/r", "serverUrl": f"{url}/{n}/", "serverUrlV2": f"{url}/{n}/", "useV2Flow": True},
             ".credentials": {"scheme": "OAuthAccessToken", "data": {"token": SECRET}}}
    for name, content in files.items():
        with open(f"{tmp}/{n}/{name}", "w") as f:
            json.dump(content, f)

# Without what this test's own CI job has in its environment.
env = {"PATH": os.environ["PATH"], "HOME": tmp, "RUNNER_ALLOW_RUNASROOT": "1", "DOTNET_SYSTEM_GLOBALIZATION_INVARIANT": "1"}
runners = []
with open(f"{tmp}/log", "w") as f:
    agent = subprocess.Popen([AGENT, "daemon", "-api", url, "-out", out], stderr=f)
try:
    while "waiting" not in open(f"{tmp}/log").read():
        if agent.poll() is not None:
            sys.exit("daemon failed: " + open(f"{tmp}/log").read())
        time.sleep(0.05)
    for n in JOBS:
        with open(f"{tmp}/{n}/log", "w") as f:
            runners.append(subprocess.Popen([f"{tmp}/{n}/bin/Runner.Listener", "run"], stdout=f, stderr=f, env=env))
    deadline = time.time() + 90
    while time.time() < deadline and not all(os.path.exists(f"{out}/{100 + n}/report.json") for n in JOBS):
        time.sleep(0.2)
    agent.send_signal(signal.SIGTERM)
    check("daemon exits cleanly", agent.wait(30) == 0)
finally:
    agent.kill()
    for r in runners:
        r.send_signal(signal.SIGINT)
    for r in runners:
        r.wait(30)
print(open(f"{tmp}/log").read(), *(open(f"{tmp}/{n}/log").read() for n in JOBS), sep="\n")
check("the runners finished their jobs", {ids[g]: b["conclusion"] for g, b in done.items()} == dict.fromkeys(JOBS, "succeeded"), {ids[g]: b["conclusion"] for g, b in done.items()})
if not os.path.isdir(out) or sorted(os.listdir(out)) != [str(100 + n) for n in JOBS]:
    sys.exit(f"FAIL  one report per job: {os.path.isdir(out) and os.listdir(out)}")

for n in JOBS:
    raw = open(f"{out}/{100 + n}/report.json").read()
    r = json.loads(raw)
    rec = r["recording"]
    step_of = {rec["tags"][t]["id"]: s["name"] for s in r["steps"] for t in s["tags"]}
    check(f"job {n}: name and run", (r["job_name"], r["run"]["url"]) == (f"job {n}", "https://github.com/o/r/actions/runs/7/attempts/1"), r["run"]["url"])
    for label, want in {f"job{n}": f"Run test/burn.sh job{n} 2", "composite-a": "Run ./test/composite", "composite-b": "Run ./test/composite",
                        "js-main": "Run ./test/js-action", "js-post": "Post Run ./test/js-action"}.items():
        burns = [p for p in rec["procs"] if p["label"] == f"burn-{label}"]
        check(f"job {n}: {label} in its step", [step_of.get(p["tag"]) for p in burns] == [want], [step_of.get(p["tag"]) for p in burns])
    check(f"job {n}: only its own processes", not any(p["label"] == f"burn-job{3 - n}" for p in rec["procs"]))
    burn = [p["stat"] for p in rec["procs"] if p["label"] == f"burn-job{n}"]
    used = sum(s["cpu_ns"] + s["runq_ns"] for s in burn) / 1e9
    check(f"job {n}: CPU time", 0.9 < used < 2.3, f"{used:.2f} s")
    check(f"job {n}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw, rec["lost"])
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
