"""Lets a real GitLab Runner with the Docker executor run three jobs at once, from a
fake GitLab, and checks that the daemon recognises them. Two of them also have the
agent as a service, as on GitLab.com. Needs root and Docker. For a certain version
of the runner: gitlab.py AGENT v19.7.0"""
import io, json, os, platform, re, shutil, signal, socket, subprocess, sys, tempfile, time, zipfile
import fakegitlab
from fakegitlab import SECRET, annotations, artifacts, log, sent, states

AGENT = os.path.abspath(sys.argv[1])
RUNNER = "gitlab/gitlab-runner:" + (sys.argv[2] if len(sys.argv) > 2 else "latest")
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
ENV_ONLY = 502  # has the agent too, but no artifact, and OpenTelemetry's variables instead of inputs
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
template = open(f"{ROOT}/gitlab/ci-profiler.yml").read()
fill = lambda text, inputs: re.sub(r"\$\[\[ inputs\.([\w-]+) \]\]", lambda m: inputs.get(m[1], ""), text)


def service(**inputs):  # as GitLab does it with the template
    text = fill(template, {k.replace("_", "-"): v for k, v in inputs.items()})
    return [{"name": IMAGE, "command": [a.strip('"') for a in re.search(r"command: \[(.*)\]", text)[1].split(", ")],
             "variables": [{"key": k, "value": v} for k, v in re.findall(r'(CI_PROFILER_\w+): "(.*)"', text)]}]


DOWNLOAD = "wget -qO /dev/null 'https://speed.cloudflare.com/__down?bytes=1000000'"


def job(n):
    script = [f"timeout 2 {HASH[n]} /dev/zero || true", "echo hi > result"] + [DOWNLOAD] * (n == HOSTED)
    services = {501: [{"name": "alpine", "command": ["sleep", "100"]}], ENV_ONLY: service(html="false", artifact="false"),
                HOSTED: service(html="true", artifact="true", otlp_endpoint=f"{url}/otlp/inputs", otlp_headers="$OTLP_HEADERS")}
    # The inputs must win over the variables of the job, which may be for its own programs.
    variables = {ENV_ONLY: [("OTEL_EXPORTER_OTLP_ENDPOINT", f"{url}/otlp/env"), ("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=public")],
                 HOSTED: [("OTEL_EXPORTER_OTLP_ENDPOINT", f"{url}/otlp/wrong"), ("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc"), ("OTLP_HEADERS", f"Authorization=Bearer%20{SECRET}", False)]}
    return fakegitlab.job(n, script, ["sleep 0.3"] + re.findall(r"- (sh .*)", template) * (n in variables), services[n], variables.get(n, []))


port = fakegitlab.serve(0)
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:  # an address that containers reach too
    s.connect(("192.0.2.1", 9))
    url = f"http://{s.getsockname()[0]}:{port}"
fakegitlab.todo = [job(n) for n in HASH]

NAME = "ci-profiler-test"
others = [f"{NAME}-runner", f"{NAME}-old", f"{NAME}-unrelated"]
docker("rm", "-f", *others)
print(RUNNER)
for image in "alpine", RUNNER:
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
           RUNNER, "-c", 'echo "$CONFIG" >/etc/gitlab-runner/config.toml; exec gitlab-runner run', check=True)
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


def verify(who, n, raw, want, service=None):
    rec, steps = fakegitlab.verify(check, who, raw, n, HASH[n], want, service)
    script = steps["step_script"]
    if n == HOSTED:
        # Sometimes a few kB are missing, probably from a read during which the other job's agent stopped.
        check(f"{who}: host name", any(c["host"] == "speed.cloudflare.com" and c["rx"] >= 0.98e6 for c in rec["conns"]), rec["conns"])
        # In a container, eBPF needs a newer kernel to list the machine's processes.
        if who.startswith("job") or tuple(map(int, platform.release().split(".")[:2])) >= (6, 7):
            check(f"{who}: memory", script["mem_peak"] > 0 and any(s[4] for t in rec["tags"] for s in t["slices"] or []), script["mem_peak"])


stages = ["prepare_script", "get_sources", "step_script", "after_script", "upload_artifacts", "cleanup_file_variables"]
for n in HASH:
    verify(f"job {n}", n, open(f"{out}/{n}/report.json").read(), stages, {501: "sleep"}.get(n, "ci-profiler"))
z = zipfile.ZipFile(io.BytesIO(artifacts[str(HOSTED)]))
print(log[str(HOSTED)].decode())
check("service: files in the artifact", {"ci-profile/report.json", "ci-profile/summary.md", "ci-profile/summary.html"} <= set(z.namelist()), z.namelist())
if "ci-profile/report.json" in z.namelist():
    verify("service", HOSTED, z.read("ci-profile/report.json").decode(), stages[:4])
check("service: link on the job's page", json.loads(annotations.get(str(HOSTED), "{}")) == {"CI profiler": [{"external_link": {
    "label": "CI profile", "url": f"https://gitlab.example.com/g/p/-/jobs/{HOSTED}/artifacts/file/ci-profile/summary.html"}}]}, annotations)
for n, path, auth in (HOSTED, "/otlp/inputs", f"Bearer {SECRET}"), (ENV_ONLY, "/otlp/env", "public"):
    mine = [(p, a) for p, a, body in sent if f"job {n}".encode() in body]
    check(f"service {n}: sent to OpenTelemetry", sorted(mine) == [(f"{path}/v1/metrics", auth), (f"{path}/v1/traces", auth)], mine)
    check(f"service {n}: the log says so", b"ci-profiler: sent the profile to" in log[str(n)] and SECRET.encode() not in log[str(n)])
check("nothing sent elsewhere", len(sent) == 4, [p for p, _, _ in sent])
names = zipfile.ZipFile(io.BytesIO(artifacts[str(ENV_ONLY)])).namelist()
check("service without artifact: no report in it", not any("ci-profile" in name for name in names) and str(ENV_ONLY) not in annotations, names)
shutil.rmtree(tmp)
sys.exit(f"{len(failed)} failed" if failed else 0)
