"""Lets a real GitLab Runner with the Docker executor run three jobs at once, from a
fake GitLab, and checks that the daemon recognises them. One of them also has the
agent as a service, as on GitLab.com. Needs root and Docker."""
import http.server, io, json, os, platform, re, shutil, signal, socket, subprocess, sys, tempfile, threading, time, zipfile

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


HASH = {501: "md5sum", 502: "sha1sum", 503: "sha256sum"}
HOSTED, IMAGE = 503, "ci-profiler:test"
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
template = open(f"{ROOT}/gitlab/ci-profiler.yml").read()
SERVICES = {501: [{"name": "alpine", "command": ["sleep", "100"]}], HOSTED: [{"name": IMAGE, "command": re.search(r"command: \[(.*)\]", template)[1].split(", ")}]}
DOWNLOAD = "wget -qO /dev/null 'https://speed.cloudflare.com/__down?bytes=1000000'"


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
        "steps": [{"name": "script", "script": [f"timeout 2 {HASH[n]} /dev/zero || true", "echo hi > result"] + [DOWNLOAD] * (n == HOSTED), "timeout": 300, "when": "on_success"},
                  {"name": "after_script", "script": ["sleep 0.3"] + re.findall(r"- (sh .*)", template) * (n == HOSTED), "timeout": 300, "when": "always"}],
        "image": {"name": "alpine"},
        "services": SERVICES.get(n, []),
        "artifacts": [{"name": "a", "paths": ["result", "ci-profile/"], "when": "always", "artifact_type": "archive", "artifact_format": "zip"}],
        "features": {"trace_sections": True},
    }


todo = [job(n) for n in HASH]
log, states, artifacts = {}, {}, {}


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
            artifacts[path.split("/")[2]] = body[body.index(b"PK"):]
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
arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
os.mkdir(f"{tmp}/image")
shutil.copy(AGENT, f"{tmp}/image/agent-linux-{arch}")
docker("build", "-t", IMAGE, "--build-arg", f"TARGETARCH={arch}", "-f", f"{ROOT}/kubernetes/Dockerfile", f"{tmp}/image", check=True)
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
    docker("run", "--rm", "-e", "CI_JOB_ID=504", "alpine", "true", check=True)  # not from a runner
    config = f"""concurrent = 3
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
    privileged = true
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
check("the runner finished all jobs", states == {str(n): "success" for n in HASH}, states)
if not os.path.isdir(out) or sorted(os.listdir(out)) != [str(n) for n in HASH]:
    print(runner, *(b.decode() for b in log.values()), sep="\n")
    sys.exit(f"FAIL  one report per job: {os.path.isdir(out) and os.listdir(out)}")


def verify(who, n, raw, want):
    r = json.loads(raw)
    rec = r["recording"]
    labels = {p["label"] for p in rec["procs"]}
    steps = {s["name"]: s for s in r["steps"]}
    check(f"{who}: stages", [s for s in steps if not s.startswith("service")] == want and len(steps) == len(r["steps"]), list(steps))
    check(f"{who}: service", ("service: sleep" in steps) == (n == 501))
    check(f"{who}: name and run", (r["job_name"], r["run"]["platform"], r["run"]["repository"], r["run"]["url"]) == (f"job {n}", "gitlab", "g/p", "https://gitlab.example.com/g/p/-/pipelines/7"), r["run"])
    check(f"{who}: only its own processes", HASH[n] in labels and not labels & {"sha512sum", *HASH.values()} - {HASH[n]}, labels)
    script = steps["step_script"]
    cpu, wait = (script["stat"][k] / 1e6 for k in ("cpu_ns", "runq_ns"))
    check(f"{who}: CPU time", 1900 < cpu + wait < 2500 and cpu > 600, f"{cpu:.0f} ms, waiting for {wait:.0f} ms")
    # The longest one comes first, which can also be the download.
    check(f"{who}: commands of the script", max(script["commands"], key=lambda c: c["stat"]["cpu_ns"])["label"] == HASH[n], [(c["label"], round(c["wall_ms"])) for c in script["commands"]])
    after = steps["after_script"]["end_ms"] - steps["after_script"]["start_ms"]
    check(f"{who}: after_script", 300 <= after < 2500 and rec["duration_ms"] < 40000, f"{after:.0f} ms, {rec['duration_ms']:.0f} ms in all")
    check(f"{who}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw, rec["lost"])
    if n == HOSTED:
        check(f"{who}: host name", any(c["host"] == "speed.cloudflare.com" and c["rx"] >= 1e6 for c in rec["conns"]), rec["conns"])
        # In a container, eBPF needs a newer kernel to list the machine's processes.
        if who.startswith("job") or tuple(map(int, platform.release().split(".")[:2])) >= (6, 7):
            check(f"{who}: memory", script["mem_peak"] > 0 and any(s[4] for t in rec["tags"] for s in t["slices"] or []), script["mem_peak"])


stages = ["prepare_script", "get_sources", "step_script", "after_script", "upload_artifacts", "cleanup_file_variables"]
for n in HASH:
    verify(f"job {n}", n, open(f"{out}/{n}/report.json").read(), stages)
z = zipfile.ZipFile(io.BytesIO(artifacts[str(HOSTED)]))
print(log[str(HOSTED)].decode())
check("service: files in the artifact", {"ci-profile/report.json", "ci-profile/summary.md"} <= set(z.namelist()), z.namelist())
if "ci-profile/report.json" in z.namelist():
    verify("service", HOSTED, z.read("ci-profile/report.json").decode(), stages[:4])
shutil.rmtree(tmp)
sys.exit(f"{len(failed)} failed" if failed else 0)
