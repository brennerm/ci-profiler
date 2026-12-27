"""Lets a real GitLab Runner with the Docker executor run three jobs at once, from a
fake GitLab, and checks that the daemon recognises them. One of them also has the
agent as a service, as on GitLab.com. Needs root and Docker."""
import io, json, os, platform, re, shutil, signal, socket, subprocess, sys, tempfile, time, zipfile
import fakegitlab
from fakegitlab import SECRET, artifacts, log, states

AGENT = os.path.abspath(sys.argv[1])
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
    script = [f"timeout 2 {HASH[n]} /dev/zero || true", "echo hi > result"] + [DOWNLOAD] * (n == HOSTED)
    return fakegitlab.job(n, script, ["sleep 0.3"] + re.findall(r"- (sh .*)", template) * (n == HOSTED), SERVICES.get(n, []))


fakegitlab.todo = [job(n) for n in HASH]
port = fakegitlab.serve(0)
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:  # an address that containers reach too
    s.connect(("192.0.2.1", 9))
    url = f"http://{s.getsockname()[0]}:{port}"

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


def verify(who, n, raw, want, service=None):
    rec, steps = fakegitlab.verify(check, who, raw, n, HASH[n], want, service)
    script = steps["step_script"]
    if n == HOSTED:
        check(f"{who}: host name", any(c["host"] == "speed.cloudflare.com" and c["rx"] >= 1e6 for c in rec["conns"]), rec["conns"])
        # In a container, eBPF needs a newer kernel to list the machine's processes.
        if who.startswith("job") or tuple(map(int, platform.release().split(".")[:2])) >= (6, 7):
            check(f"{who}: memory", script["mem_peak"] > 0 and any(s[4] for t in rec["tags"] for s in t["slices"] or []), script["mem_peak"])


stages = ["prepare_script", "get_sources", "step_script", "after_script", "upload_artifacts", "cleanup_file_variables"]
for n in HASH:
    verify(f"job {n}", n, open(f"{out}/{n}/report.json").read(), stages, {501: "sleep", HOSTED: "ci-profiler"}.get(n))
z = zipfile.ZipFile(io.BytesIO(artifacts[str(HOSTED)]))
print(log[str(HOSTED)].decode())
check("service: files in the artifact", {"ci-profile/report.json", "ci-profile/summary.md"} <= set(z.namelist()), z.namelist())
if "ci-profile/report.json" in z.namelist():
    verify("service", HOSTED, z.read("ci-profile/report.json").decode(), stages[:4])
shutil.rmtree(tmp)
sys.exit(f"{len(failed)} failed" if failed else 0)
