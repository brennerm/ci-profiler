"""Runs two steps at once that each have a Docker service of their own, like the
runner pods of ARC's dind mode, and checks that their builds and pulls are told apart.

Like containers.py, this process plays the runner's worker. Needs root, the
host's PID namespace and Docker.
"""
import json, os, signal, subprocess, sys, tempfile, time

AGENT, NAME = os.path.abspath(sys.argv[1]), f"cip-dind-{os.getpid()}"
IMAGES = {1: "busybox:1.37", 2: "alpine:3.21"}  # small, and with different layers
tmp = tempfile.mkdtemp(dir=os.environ.get("TEST_DIR"))
out, ready = f"{tmp}/recording.json", f"{tmp}/ready"
failed = []
sys.stdout.reconfigure(line_buffering=True)


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def start_service(n):
    """Returns where its socket is, as seen from here."""
    subprocess.run(["docker", "run", "-d", "--privileged", "--name", f"{NAME}-{n}", "docker:dind", "dockerd", "--host=unix:///var/run/docker.sock"], check=True, stdout=subprocess.DEVNULL)
    pid = subprocess.run(["docker", "inspect", "-f", "{{.State.Pid}}", f"{NAME}-{n}"], check=True, capture_output=True, text=True).stdout.strip()
    return f"/proc/{pid}/root/run/docker.sock"


def stop_services():
    subprocess.run(["docker", "rm", "-fv", f"{NAME}-1", f"{NAME}-2"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def step(n, key, script):
    env = {**os.environ, "DOCKER_HOST": f"unix://{tmp}/{n}.sock", "GITHUB_ACTION": f"{key}{n}"}
    return subprocess.Popen(["bash", "-e", "-c", script], cwd=tmp, env=env, stdout=subprocess.DEVNULL, stderr=open(f"{tmp}/err", "a"))


def both(key, script):
    ps = [step(n, key, script(n)) for n in (1, 2)]
    check(f"{key}: both succeed", [p.wait(120) for p in ps] == [0, 0], open(f"{tmp}/err").read()[-500:] if any(p.returncode for p in ps) else "")


agent = None
try:
    for n in (1, 2):
        os.symlink(start_service(n), f"{tmp}/{n}.sock")
        open(f"{tmp}/burn-{n}.sh", "w").write("i=0; while [ $i -lt 700000 ]; do i=$((i+1)); done; sleep 2\n")
        open(f"{tmp}/{n}.df", "w").write(f"FROM alpine\nCOPY burn-{n}.sh /\nRUN sh /burn-{n}.sh\n")
    subprocess.run(["docker", "pull", "-q", "alpine"], check=True, stdout=subprocess.DEVNULL)
    for n in (1, 2):
        subprocess.run(f"for i in $(seq 60); do docker -H unix://{tmp}/{n}.sock info >/dev/null 2>&1 && break; sleep 0.5; done; docker save alpine | docker -H unix://{tmp}/{n}.sock load -q", shell=True, check=True, stdout=subprocess.DEVNULL)
    agent = subprocess.Popen([AGENT, "record", "-out", out, "-ready", ready, "-worker-pid", str(os.getpid())])
    while not os.path.exists(ready):
        if agent.poll() is not None:
            sys.exit("agent failed to start")
        time.sleep(0.05)
    both("build", lambda n: f"docker buildx build --no-cache --progress plain -f {n}.df .")
    both("pull", lambda n: f"docker pull {IMAGES[n]}")
finally:
    if agent:
        agent.send_signal(signal.SIGTERM)
        agent.wait(15)
    stop_services()
rec = json.load(open(out))
subprocess.run([AGENT, "report", "-in", out, "-json", f"{tmp}/report.json"], check=True, stdout=subprocess.DEVNULL)
rep = json.load(open(f"{tmp}/report.json"))
steps = {s["key"]: s for s in rep["steps"]}
step_of = {rec["tags"][t]["id"]: s["key"] for s in rep["steps"] for t in s["tags"]}
times = {}
for n in (1, 2):
    found = [p for p in rec["procs"] if p["label"] == f"sh burn-{n}.sh"]
    where, cpu = {step_of.get(p["tag"]) for p in found}, sum(p["stat"]["cpu_ns"] for p in found) / 1e9
    check(f"build {n}: in its own step", found and where == {f"build{n}"} and cpu > 0.1, f"in {where}, {cpu:.1f} s")
    times[n] = (min(p["start_ms"] for p in found), max(p["end_ms"] for p in found)) if found else (0, 0)
    pull = next((p for p in rec.get("pulls", []) if p["image"] == IMAGES[n]), None)
    rx = steps[f"pull{n}"]["stat"]["rx"]
    check(f"pull {n}: its layers count for its own step", pull and step_of.get(pull["tag"]) == f"pull{n}" and 1_000_000 < pull["size"] <= rx < pull["size"] + 200_000, f"{rx} of {pull and pull['size']} bytes")
check("the builds overlapped", max(t[0] for t in times.values()) < min(t[1] for t in times.values()), times)
check("nothing left out", not rec.get("shared_builds") and not rec.get("shared_bytes"), (rec.get("shared_builds", 0), rec.get("shared_bytes", 0)))
check("nothing lost", not any(rec["lost"].values()), rec["lost"])
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
