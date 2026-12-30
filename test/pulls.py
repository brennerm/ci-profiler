"""Checks that image pulls and pushes land in the step that asked for them, with what they
transferred, and that nothing is matched when that isn't certain.

Like integration.py, this process plays the runner's worker. Needs root, the
host's PID namespace and Docker. DOCKER_HOST may name another local socket.
"""
import json, os, signal, subprocess, sys, tempfile, time

AGENT = os.path.abspath(sys.argv[1])
HUB = "mirror.gcr.io/library/"  # Docker Hub's images, without its limit on pulls
IMAGES = {k: HUB + v for k, v in {"pull": "python:3.13-alpine", "run": "busybox:1.36", "compose": "eclipse-mosquitto:2", "par1": "nats:2-alpine", "par2": "registry:3", "other": "nginx:1.29-alpine-slim", "multi1": "httpd:2.4-alpine", "multi2": "memcached:1.6-alpine", "same": "haproxy:3.0-alpine"}.items()}
tmp = tempfile.mkdtemp()
out, ready = f"{tmp}/recording.json", f"{tmp}/ready"
failed = []
sys.stdout.reconfigure(line_buffering=True)


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def docker(*args):
    return subprocess.run(["docker", *args], capture_output=True, text=True)


def sh(script, **env):
    return subprocess.Popen(["bash", "-c", script], cwd=tmp, env={**os.environ, **env}, stdout=subprocess.DEVNULL, stderr=open(f"{tmp}/err", "a"))


def step(key, script, code=0):
    began = time.time()
    p = sh(script, GITHUB_ACTION=key)
    try:
        got = p.wait(60)
    except subprocess.TimeoutExpired:
        got = "stuck"
    if got != code:
        sys.exit(f"step {key} failed: {got} " + open(f"{tmp}/err").read()[-2000:])
    print(f"step {key} done after {time.time() - began:.1f} s")


present = [i for i in IMAGES.values() if docker("image", "inspect", i).returncode == 0]
if present:
    sys.exit(f"these images must not be there yet: {present}")
print("storage:", docker("info", "-f", "{{.Driver}} {{.DriverStatus}}").stdout.strip()[:100])
# Started before the recording, so it belongs to no step.
other = subprocess.Popen(["bash", "-c", f"read; docker pull -q {IMAGES['other']}"], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL)
agent = subprocess.Popen([AGENT, "record", "-out", out, "-ready", ready, "-worker-pid", str(os.getpid())])
while not os.path.exists(ready):
    if agent.poll() is not None:
        sys.exit("agent failed to start")
    time.sleep(0.05)
compose = docker("compose", "version").returncode == 0
registry = None
try:
    other.stdin.write(b"\n"), other.stdin.close()
    other.wait(60)
    step("pull", f"docker pull -q {IMAGES['pull']}")
    step("again", f"docker pull -q {IMAGES['pull']}")
    step("run", f"docker run --rm {IMAGES['run']} true")
    step("missing", f"docker pull {HUB}no-such-image:x", 1)
    if compose:
        step("compose", f"printf 'services:\\n  a:\\n    image: {IMAGES['compose']}\\n' > c.yml; docker compose -f c.yml pull")
    step("multi", f"docker pull -q {IMAGES['multi1']} & docker pull -q {IMAGES['multi2']}; wait")
    step("same", f"docker pull -q {IMAGES['same']} & docker pull -q {IMAGES['same']}; wait")
    pair = [sh(f"docker pull -q {IMAGES[k]}", GITHUB_ACTION=k) for k in ("par1", "par2")]
    check("parallel pulls succeed", [p.wait(60) for p in pair] == [0, 0])
    registry = docker("run", "-d", "-p", "127.0.0.1::5000", IMAGES["par2"]).stdout.strip()
    pushed = docker("port", registry, "5000").stdout.strip() + "/pushed"
    docker("tag", IMAGES["pull"], pushed)
    step("push", f"for i in 1 2 3 4 5; do docker push -q {pushed} && exit; sleep 1; done; exit 1")
finally:
    agent.send_signal(signal.SIGTERM)
    code = agent.wait(15)
    if registry:
        docker("rm", "-fv", registry)
        docker("image", "rm", pushed)
    docker("image", "rm", *IMAGES.values())
check("agent exits cleanly", code == 0)
rec = json.load(open(out))
md = subprocess.run([AGENT, "report", "-in", out, "-json", f"{tmp}/report.json"], check=True, capture_output=True, text=True).stdout
print(md)
rep = json.load(open(f"{tmp}/report.json"))
step_of = {rec["tags"][t]["id"]: s["key"] for s in rep["steps"] for t in s["tags"]}
steps = {s["key"]: s for s in rep["steps"]}
pulls = {}
for p in rec.get("pulls", []):
    pulls.setdefault((step_of.get(p["tag"]), p["image"]), []).append(p)
want = {(k if k[:5] != "multi" else "multi", v) for k, v in IMAGES.items() if k != "other" and (k != "compose" or compose)}
want |= {("again", IMAGES["pull"]), ("missing", HUB + "no-such-image:x")}
check("each pull is in its step, and no others", set(pulls) == want and all(len(l) == 1 + (s == "same") for (s, _), l in pulls.items()), sorted(set(pulls) ^ want, key=str))
one = {s: l[0] for (s, _), l in pulls.items()}


def rx(key):
    return steps[key]["stat"]["rx"]


def cmp(key, *ps):
    size, sized = sum(p["size"] for p in ps), all(p["sized"] == p["layers"] for p in ps)
    # Manifests and TLS come on top. Docker's newer storage gives no size for layers that
    # arrive within 100 ms, so then only a lower limit is known.
    ok = rx(key) > 1.5e6 and size <= rx(key) and (not sized or rx(key) < 1.1 * size + 1e6)
    check(f"{key}: downloaded bytes match the layers", ok, f"{rx(key) / 1e6:.2f} MB received, layers {size / 1e6:.2f} MB, {'all' if sized else 'some'} sizes known")


for k in ["pull", "run"] + ["compose"] * compose:
    cmp(k, one[k])
cmp("multi", *(l[0] for (s, _), l in pulls.items() if s == "multi"))
same = pulls["same", IMAGES["same"]]
cmp("same", *same)
check("a layer counts for one of two pulls at once", any(p["layers"] and not p.get("shared") for p in same) and any(p.get("shared") and not p["layers"] for p in same) and "downloaded by another pull" in md, same)
p = one["pull"]
check("times are in order", p["start_ms"] < p["found_ms"] <= p["downloaded_ms"] <= p["end_ms"], [p[k] for k in ("start_ms", "found_ms", "downloaded_ms", "end_ms")])
s = steps["pull"]
check("the pull takes up most of its step", p["end_ms"] - p["start_ms"] > 0.8 * (s["end_ms"] - s["start_ms"]))
check("a second pull has nothing to do", one["again"].get("up_to_date") and rx("again") < 1e5, rx("again"))
check("a new image is cold, one pulled before is warm", all(any(l.startswith(f"| {IMAGES[i]} | {s} |") and l.endswith(f"| {c} |") for l in md.splitlines()) for i, s, c in (("run", "run", "cold"), ("pull", "again", "warm"))))
check("a failed pull is marked", one["missing"].get("failed"))
check("the others aren't", not any(p.get("failed") or p.get("partial") for k, p in one.items() if k != "missing"))
push = [p["stat"]["tx_local"] for p in rec["procs"] if p["label"] == "docker push"]
check("a push counts as sent by its command", push and sum(push) > 0.9 * rx("pull"), f"{sum(push) / 1e6:.2f} MB sent to a local registry, {rx('pull') / 1e6:.2f} MB pulled before")
shared = rec.get("shared_bytes", 0)
sizes = {k: one[k]["size"] for k in ("par1", "par2")}
limit = {k: 1.1 * n + 1e6 if one[k]["sized"] == one[k]["layers"] else {"par1": 12e6, "par2": 19e6}[k] for k, n in sizes.items()}
check("parallel pulls: never more than its own", all(rx(k) < limit[k] for k in sizes), {k: (rx(k), n) for k, n in sizes.items()})
check("parallel pulls: the rest is reported", shared > 1e6 and "for several steps or jobs" in md and shared + rx("par1") + rx("par2") >= sum(sizes.values()), f"{shared / 1e6:.2f} MB shared, {rx('par1') / 1e6:.2f} + {rx('par2') / 1e6:.2f} MB matched, layers {sum(sizes.values()) / 1e6:.2f} MB")
label = [c for c in rep["downloads"] if c["step"] == steps["pull"]["name"] and c["process"] == "dockerd"]
check("downloads name the command and the host", label and all(d["command"] == "docker pull" and "." in d["host"] for d in label), label)
check("no false alarm about sizes", "Uncertain" not in md)
rest = sum(p["stat"]["rx"] for p in rec["procs"] if not p["tag"] and p["label"] == "dockerd")
check("another program's pull belongs to no step", rest > 1e6, rest)
check("nothing lost", not any(rec["lost"].values()), rec["lost"])
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
