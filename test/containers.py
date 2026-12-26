"""Checks that work in containers and image builds lands in the step that asked
for it, and that nothing is matched when that isn't certain.

Like integration.py, this process plays the runner's worker. Needs root, the
host's PID namespace and Docker.
"""
import json, os, signal, subprocess, sys, tempfile, time

AGENT, IMAGE, BUILDER = os.path.abspath(sys.argv[1]), f"cip-test-{os.getpid()}", f"cip-test-{os.getpid()}"
tmp = tempfile.mkdtemp()
out, ready = f"{tmp}/recording.json", f"{tmp}/ready"
failed = []
sys.stdout.reconfigure(line_buffering=True)


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def sh(script, **env):
    return subprocess.Popen(["bash", "-e", "-c", script], cwd=tmp, env={**os.environ, **env}, stdout=subprocess.DEVNULL, stderr=open(f"{tmp}/err", "a"))


def step(key, script):
    p = sh(script, GITHUB_ACTION=key)
    try:
        code = p.wait(60)
    except subprocess.TimeoutExpired:
        subprocess.run(["ps", "-eo", "pid,ppid,stat,wchan:30,etimes,time,comm", "--forest"])
        code = "stuck"
    if code:
        sys.exit(f"step {key} failed: {code} " + open(f"{tmp}/err").read()[-2000:])
    print(f"step {key} done")


BURNS = ["run", "bg", "exec", "health", "build", "bx", "par1", "par2", "compose", "other"]
for b in BURNS:
    open(f"{tmp}/burn-{b}.sh", "w").write("i=0; while [ $i -lt 700000 ]; do i=$((i+1)); done\n")
open(f"{tmp}/Dockerfile", "w").write("FROM alpine\nCOPY *.sh /\n")
build = lambda b, extra="": f"printf 'FROM {IMAGE}\\nRUN sh /burn-{b}.sh\\n' > {b}.df; docker buildx build --no-cache --progress plain -f {b}.df {extra} ."
subprocess.run(["docker", "build", "-q", "-t", IMAGE, tmp], check=True, stdout=subprocess.DEVNULL)
# What the builder below runs in. Over 100 MB, which can take longer than a step may.
subprocess.run(["docker", "pull", "-q", "moby/buildkit:buildx-stable-1"], check=True, stdout=subprocess.DEVNULL)
# Started before the recording, so it belongs to no step.
other = subprocess.Popen(["bash", "-c", f"read; docker run --rm {IMAGE} sh /burn-other.sh"], stdin=subprocess.PIPE)

agent = subprocess.Popen([AGENT, "record", "-out", out, "-ready", ready, "-worker-pid", str(os.getpid())])
while not os.path.exists(ready):
    if agent.poll() is not None:
        sys.exit("agent failed to start")
    time.sleep(0.05)
try:
    other.stdin.write(b"\n"), other.stdin.close()
    step("run", f"docker run --rm {IMAGE} sh /burn-run.sh")
    step("detached", f"docker run -d --name {IMAGE}-bg --health-cmd 'sh /burn-health.sh' --health-interval 2s {IMAGE} sh -c 'sh /burn-bg.sh; sleep 100'")
    step("exec", f"docker exec {IMAGE}-bg sh /burn-exec.sh")
    step("build", build("build"))
    step("bx-setup", f"docker buildx create --name {BUILDER} --driver docker-container; docker buildx inspect --bootstrap {BUILDER}")
    step("bx-build", f"printf 'FROM alpine\\nCOPY burn-bx.sh /\\nRUN sh /burn-bx.sh\\n' > bx.df; docker buildx build --builder {BUILDER} --no-cache --progress plain -f bx.df .")
    if subprocess.run(["docker", "compose", "version"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
        step("compose", f"printf 'services:\\n  a:\\n    image: {IMAGE}\\n    command: sh /burn-compose.sh\\n' > c.yml; docker compose -p {IMAGE} -f c.yml up; docker compose -p {IMAGE} -f c.yml down")
    else:
        BURNS.remove("compose")
    step("net", f"docker run -d --name {IMAGE}-srv {IMAGE} sh -c 'head -c 20000000 /dev/zero | nc -l -p 9000; sleep 30'; sleep 1; "
         f"docker run --rm {IMAGE} timeout 20 nc $(docker inspect -f '{{{{range .NetworkSettings.Networks}}}}{{{{.IPAddress}}}}{{{{end}}}}' {IMAGE}-srv) 9000 | wc -c")
    pair = [sh(build(f"par{n}"), GITHUB_ACTION=f"par{n}") for n in (1, 2)]
    check("parallel builds succeed", [p.wait(60) for p in pair] == [0, 0])
finally:
    agent.send_signal(signal.SIGTERM)
    code = agent.wait(15)
    other.wait(20)
    for c in (f"docker rm -f {IMAGE}-bg {IMAGE}-srv", f"docker buildx rm -f {BUILDER}", f"docker rmi -f {IMAGE}"):
        subprocess.run(c.split(), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
check("agent exits cleanly", code == 0)
rec = json.load(open(out))
md = subprocess.run([AGENT, "report", "-in", out, "-json", f"{tmp}/report.json"], check=True, capture_output=True, text=True).stdout
print(md)
rep = json.load(open(f"{tmp}/report.json"))
step_of = {rec["tags"][t]["id"]: s["key"] for s in rep["steps"] for t in s["tags"]}
want = {"run": "run", "bg": "detached", "exec": "exec", "health": "detached", "build": "build", "bx": "bx-build", "compose": "compose", "other": None, "par1": None, "par2": None}
for b in BURNS:
    found = [p for p in rec["procs"] if p["label"] == f"sh burn-{b}.sh"]
    where, cpu = {step_of.get(p["tag"]) for p in found}, sum(p["stat"]["cpu_ns"] for p in found) / 1e9
    if b.startswith("par"):  # their RUN commands may not overlap, but must never be in the other's step
        check(f"{b}: never in the wrong step", found and where <= {None, b}, f"in {where}, {cpu:.1f} s")
    else:
        check(f"{b}: in the right step", found and where == {want[b]} and cpu > 0.1, f"in {where}, {cpu:.1f} s")
check("simultaneous builds are reported", rec.get("shared_builds", 0) > 0 and "building at the same time" in md, rec.get("shared_builds"))
s = {x["key"]: x for x in rep["steps"]}
cmds = {c["label"]: c["stat"]["cpu_ns"] / 1e9 for c in s["run"]["commands"]}
check("docker run includes its container", cmds.get("docker run", 0) > 0.1, cmds)
check("traffic between containers is not a download", s["net"]["stat"]["rx"] < 1e5 and s["net"]["stat"]["rx_local"] >= 20e6, s["net"]["stat"])
base = sum(d["rx"] for d in rep["downloads"] if d["step"] == s["bx-build"]["name"] and d["process"] == "buildkitd")
check("a build's base image counts for its step", base > 3e6, base)
kit = [p["tag"] for p in rec["procs"] if p["label"] == "buildkitd"]
check("BuildKit's own service belongs to no step", kit and not any(kit), kit)
cpu_procs, cpu_tags = sum(p["stat"]["cpu_ns"] for p in rec["procs"] if p["tag"]), sum(t["stat"]["cpu_ns"] for t in rec["tags"])
for t in rec["tags"]:
    own = [p for p in rec["procs"] if p["tag"] == t["id"]]
    a, b = t["stat"]["cpu_ns"] / 1e9, sum(p["stat"]["cpu_ns"] for p in own) / 1e9
    if abs(a - b) > 0.02:
        print(f"  {step_of.get(t['id'])}: {a:.2f}s in the step, {b:.2f}s in {len(own)} processes")
check("process and step CPU agree within 5%", abs(cpu_procs / cpu_tags - 1) < 0.05, f"{cpu_procs / 1e9:.2f}s / {cpu_tags / 1e9:.2f}s")
check("nothing lost", not any(rec["lost"].values()), rec["lost"])
if d := os.environ.get("KEEP"):
    json.dump(rep, open(f"{d}/report.json", "w"))
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
