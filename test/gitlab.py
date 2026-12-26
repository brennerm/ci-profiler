"""Lets a real GitLab Runner with the Docker executor run two jobs at once, from a
fake GitLab, and checks that the daemon recognises them. Needs root and Docker."""
import http.server, json, os, shutil, signal, socket, subprocess, sys, tempfile, threading, time

AGENT = os.path.abspath(sys.argv[1])
SECRET = "hunter2-do-not-leak"
tmp = tempfile.mkdtemp()
out = f"{tmp}/reports"
failed = []


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def docker(*args, **kw):
    return subprocess.run(["docker", *args], capture_output=True, text=True, **kw)


HASH = {501: "md5sum", 502: "sha1sum"}


def job(n):
    var = lambda key, value, public=True: {"key": key, "value": value, "public": public, "masked": not public}
    return {
        "id": n, "token": f"token-{n}", "allow_git_fetch": True,
        "job_info": {"id": n, "name": f"job {n}", "stage": "test", "project_id": 1, "project_name": "p"},
        "git_info": {"repo_url": "http://127.0.0.1/g/p.git", "ref": "main", "sha": "a" * 40, "before_sha": "0" * 40, "ref_type": "branch"},
        "runner_info": {"timeout": 300},
        # The message is longer than what the kernel part reads at once.
        "variables": [var("CI_COMMIT_MESSAGE", "long " * 1000), var("CI_JOB_ID", str(n)), var("CI_JOB_TOKEN", SECRET, False), var("PASSWORD", SECRET, False),
                      var("CI_JOB_NAME", f"job {n}"), var("CI_PROJECT_PATH", "g/p"), var("CI_CONFIG_PATH", ".gitlab-ci.yml"), var("CI_PIPELINE_ID", "7"),
                      var("CI_PIPELINE_SOURCE", "push"), var("CI_PIPELINE_URL", "https://gitlab.example.com/g/p/-/pipelines/7"),
                      var("CI_COMMIT_REF_NAME", "main"), var("CI_COMMIT_SHA", "a" * 40), var("GIT_STRATEGY", "none")],
        "steps": [{"name": "script", "script": [f"timeout 2 {HASH[n]} /dev/zero || true", "echo hi > result"], "timeout": 300, "when": "on_success"},
                  {"name": "after_script", "script": ["sleep 0.3"], "timeout": 300, "when": "always"}],
        "image": {"name": "alpine"},
        "services": [{"name": "alpine", "command": ["sleep", "100"]}] if n == 501 else [],
        "artifacts": [{"name": "a", "paths": ["result"], "when": "always", "artifact_type": "archive", "artifact_format": "zip"}],
        "features": {"trace_sections": True},
    }


todo = [job(501), job(502)]
log, states = {}, {}


class GitLab(http.server.BaseHTTPRequestHandler):
    def body(self):
        if self.headers.get("Transfer-Encoding") != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length") or 0))
        b = b""
        while size := int(self.rfile.readline(), 16):
            b += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return b

    def answer(self):
        body, code, reply, headers = self.body(), 200, {}, {}
        path = self.path.split("?")[0].removeprefix("/api/v4")
        if path == "/jobs/request":
            code, reply = (201, todo.pop()) if todo else (204, None)
        elif path.endswith("/trace"):
            n = path.split("/")[2]
            log[n] = log.get(n, b"") + body
            code, headers = 202, {"Range": f"0-{len(log[n])}", "Job-Status": "running"}
        elif path.endswith("/artifacts"):
            code = 201
        elif self.command == "PUT":
            states[path.split("/")[2]] = json.loads(body).get("state")
        reply = json.dumps(reply).encode() if reply is not None else b""
        self.send_response(code)
        for k, v in {**headers, "Content-Type": "application/json", "Content-Length": str(len(reply))}.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(reply)

    do_POST = do_PUT = do_PATCH = do_GET = answer

    def log_message(self, *a):
        pass


api = http.server.ThreadingHTTPServer(("0.0.0.0", 0), GitLab)
threading.Thread(target=api.serve_forever, daemon=True).start()
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:  # an address that containers reach too
    s.connect(("192.0.2.1", 9))
    url = f"http://{s.getsockname()[0]}:{api.server_port}"

NAME = "ci-profiler-test"
others = [f"{NAME}-runner", f"{NAME}-old", f"{NAME}-unrelated"]
docker("rm", "-f", *others)
for image in "alpine", "gitlab/gitlab-runner":
    docker("pull", "-q", image, check=True)
docker("run", "-d", "--rm", "--name", others[1], "-e", "CI_JOB_ID=500", "alpine", "sleep", "100", check=True)

with open(f"{tmp}/log", "w") as f:
    agent = subprocess.Popen([AGENT, "daemon", "-out", out], stderr=f)
try:
    while "waiting" not in open(f"{tmp}/log").read():
        if agent.poll() is not None:
            sys.exit("daemon failed: " + open(f"{tmp}/log").read())
        time.sleep(0.05)
    docker("run", "-d", "--rm", "--name", others[2], "-e", "NOT_CI_JOB_ID=9", "alpine", "timeout", "20", "sha512sum", "/dev/zero", check=True)
    docker("run", "--rm", "-e", "CI_JOB_ID=500", "alpine", "true", check=True)
    docker("run", "--rm", "-e", "CI_JOB_ID=../../x", "alpine", "true", check=True)
    docker("run", "--rm", "-e", "CI_JOB_ID=503", "alpine", "true", check=True)  # not from a runner
    config = f"""concurrent = 2
check_interval = 1
[[runners]]
  name = "test"
  url = "{url}"
  token = "test"
  executor = "docker"
  [runners.docker]
    image = "alpine"
    pull_policy = "if-not-present"
    disable_cache = true
"""
    docker("run", "-d", "--name", others[0], "-e", f"CONFIG={config}", "-v", "/var/run/docker.sock:/var/run/docker.sock", "--entrypoint", "sh",
           "gitlab/gitlab-runner", "-c", 'echo "$CONFIG" >/etc/gitlab-runner/config.toml; exec gitlab-runner run', check=True)
    deadline = time.time() + 100
    while time.time() < deadline and not all(os.path.exists(f"{out}/{n}/report.json") for n in HASH):
        time.sleep(0.2)
    agent.send_signal(signal.SIGTERM)
    check("daemon exits cleanly", agent.wait(10) == 0)
finally:
    agent.kill()
    runner = docker("logs", others[0]).stderr
    docker("rm", "-f", *others)
print(open(f"{tmp}/log").read())
check("the runner finished both jobs", states == {"501": "success", "502": "success"}, states)
if not os.path.isdir(out) or sorted(os.listdir(out)) != ["501", "502"]:
    print(runner, *(b.decode() for b in log.values()), sep="\n")
    sys.exit(f"FAIL  one report per job: {os.path.isdir(out) and os.listdir(out)}")
for n in HASH:
    raw = open(f"{out}/{n}/report.json").read()
    r = json.loads(raw)
    rec = r["recording"]
    labels = {p["label"] for p in rec["procs"]}
    steps = {s["name"]: s for s in r["steps"]}
    want = ["prepare_script", "get_sources", "step_script", "after_script", "upload_artifacts", "cleanup_file_variables"]
    check(f"job {n}: stages", [s for s in steps if not s.startswith("service")] == want and len(steps) == len(r["steps"]), list(steps))
    check(f"job {n}: service", ("service: sleep" in steps) == (n == 501))
    check(f"job {n}: name and run", (r["job_name"], r["run"]["platform"], r["run"]["repository"], r["run"]["url"]) == (f"job {n}", "gitlab", "g/p", "https://gitlab.example.com/g/p/-/pipelines/7"), r["run"])
    check(f"job {n}: only its own processes", HASH[n] in labels and not labels & {HASH[1003 - n], "sha512sum"}, labels)
    script = steps["step_script"]
    cpu, wait = (script["stat"][k] / 1e6 for k in ("cpu_ns", "runq_ns"))
    check(f"job {n}: CPU time", 1900 < cpu + wait < 2300 and cpu > 600, f"{cpu:.0f} ms, waiting for {wait:.0f} ms")
    check(f"job {n}: commands of the script", script["commands"][0]["label"] == HASH[n], [c["label"] for c in script["commands"]])
    check(f"job {n}: after_script", 300 <= steps["after_script"]["end_ms"] - steps["after_script"]["start_ms"] < 1500 and rec["duration_ms"] < 30000, f"{rec['duration_ms']:.0f} ms in all")
    check(f"job {n}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw, rec["lost"])
shutil.rmtree(tmp)
sys.exit(f"{len(failed)} failed" if failed else 0)
