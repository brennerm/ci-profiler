"""Records known workloads on a real kernel and checks the result.

This process plays the runner's worker: each child it starts is a step.
Needs root, the host's PID namespace and network access.
"""
import json, os, signal, subprocess, sys, tempfile, time

AGENT = os.path.abspath(sys.argv[1])
SECRET = "hunter2-do-not-leak"
SIZE = 50_000_000
tmp = tempfile.mkdtemp(dir=os.environ.get("TEST_DIR"))
out, ready = f"{tmp}/recording.json", f"{tmp}/ready"
failed = []
sys.stdout.reconfigure(line_buffering=True)


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


def step(key, script):
    env = {**os.environ, "GITHUB_ACTION": key, "MY_TOKEN": SECRET}
    start = time.time()
    p = subprocess.Popen(["bash", "-e", "-c", script], env=env, cwd=tmp, stdout=subprocess.DEVNULL)
    try:
        code = p.wait(90)
    except subprocess.TimeoutExpired:
        subprocess.run(["ps", "-eo", "pid,ppid,stat,wchan:30,etimes,time,comm", "--forest"])
        agent.kill()
        sys.exit(f"step {key} is stuck")
    if code:
        sys.exit(f"step {key} failed: {code}")
    print(f"step {key}: {time.time() - start:.1f}s")


subprocess.run(["dd", "if=/dev/urandom", f"of={tmp}/big", "bs=1M", "count=600", "status=none"], check=True)
os.sync()
os.makedirs(f"{tmp}/app/dep")
json.dump({"name": "dep", "version": "1.0.0", "scripts": {"postinstall": "node install.js"}}, open(f"{tmp}/app/dep/package.json", "w"))
open(f"{tmp}/app/dep/install.js", "w").write(
    "fetch('https://speed.cloudflare.com/__down?bytes=20000000').then(r=>r.arrayBuffer()).then(b=>console.log(b.byteLength))")
json.dump({"name": "app", "version": "1.0.0", "dependencies": {"dep": "file:./dep", "typescript": "5.9.3"}}, open(f"{tmp}/app/package.json", "w"))
subprocess.run(["npm", "install", "--package-lock-only", "--install-links", "--silent"], cwd=f"{tmp}/app", check=True, timeout=120)
print("setup done")

start = time.time()
agent = subprocess.Popen([AGENT, "record", "-out", out, "-ready", ready, "-worker-pid", str(os.getpid())])
while not os.path.exists(ready):
    if agent.poll() is not None:
        sys.exit("agent failed to start")
    if time.time() - start > 30:
        agent.send_signal(signal.SIGQUIT)  # prints the goroutines
        agent.wait(5)
        sys.exit("agent is stuck while starting")
    time.sleep(0.05)

step("cpu", "timeout 3 sh -c 'while :; do :; done' || true")
step("sleep", "sleep 3")
# O_DIRECT needs an aligned buffer, which mmap gives and not every dd has.
step("disk", """python3 -c '
import mmap, os, time
f, buf, end = os.open("big", os.O_RDONLY | os.O_DIRECT), mmap.mmap(-1, 1 << 20), time.time() + 1
while time.time() < end:
    if not os.readv(f, [buf]): os.lseek(f, 0, 0)'""")
step("read", """python3 -c '
import mmap, os
f, buf = os.open("big", os.O_RDONLY | os.O_DIRECT), mmap.mmap(-1, 1 << 20)
for _ in range(300): os.readv(f, [buf])'""")
step("write", "dd if=/dev/zero of=w bs=1M count=200 status=none")
step("cached", "cat w | wc -c")
# Several threads, and a process that is gone before the next sample.
step("threads", """python3 -c '
import threading
def f(n):
    with open(f"t{n}", "wb") as o: o.write(bytes(25 << 20))
ts = [threading.Thread(target=f, args=(n,)) for n in range(4)]
for t in ts: t.start()
for t in ts: t.join()'""")
step("curl", f"curl -sfo /dev/null -H 'X-Test: {SECRET}' 'https://speed.cloudflare.com/__down?bytes={SIZE}'")
SHORT = 3000
step("short", f"for i in $(seq {SHORT}); do /bin/true; done")
step("npm", "cd app && npm ci --install-links --cache ../npm-cache --silent --foreground-scripts")
step("server", "python3 -m http.server 18765 --bind 127.0.0.1 >/dev/null 2>&1 & sleep 1")
step("client", "for i in 1 2 3; do curl -sfo /dev/null http://127.0.0.1:18765/app/package-lock.json; done; sleep 1")
MB = 1 << 20
hold = lambda mb, s=0: f"python3 -c 'import time; b = b\"x\" * ({mb} << 20); time.sleep({s})'"
step("mem", f"{hold(300, 1)} & {hold(200, 1)}; wait")
step("mem-short", hold(150))
# Runs out of memory in a cgroup of its own, so the machine isn't affected.
cg = f"/sys/fs/cgroup/ci-profiler-test-{os.getpid()}"
os.mkdir(cg)
open(f"{cg}/memory.max", "w").write(str(100 * MB))
if os.path.exists(f"{cg}/memory.swap.max"):
    open(f"{cg}/memory.swap.max", "w").write("0")
step("oom", f"(echo $BASHPID > {cg}/cgroup.procs; exec {hold(300)}) || true")
os.rmdir(cg)

agent.send_signal(signal.SIGTERM)
t = time.time()
try:
    agent.wait(10)
except subprocess.TimeoutExpired:
    agent.send_signal(signal.SIGQUIT)  # prints the goroutines
    agent.wait(5)
check("agent exits cleanly", agent.returncode == 0, f"{time.time() - t:.1f}s")
raw = open(out).read()
rec = json.loads(raw)
rep_file = f"{tmp}/report.json"
md = subprocess.run([AGENT, "report", "-in", out, "-json", rep_file], check=True, capture_output=True, text=True).stdout
print(md)
rep = json.load(open(rep_file))
if d := os.environ.get("KEEP"):
    open(f"{d}/report.json", "w").write(json.dumps(rep))
s = {x["key"]: x for x in rep["steps"]}
wall = lambda k: s[k]["end_ms"] - s[k]["start_ms"]
share = lambda k, f: s[k]["time"][f] / wall(k)

check("all steps found", list(s) == ["cpu", "sleep", "disk", "read", "write", "cached", "threads", "curl", "short", "npm", "server", "client", "mem", "mem-short", "oom"], list(s))
check("cpu step is busy", share("cpu", "cpu_ms") > 0.9 and 0.85 < s["cpu"]["avg_cores"] < 1.1, s["cpu"]["avg_cores"])
check("sleep step is idle", share("sleep", "idle_ms") > 0.95)
check("disk step waits on disk", share("disk", "disk_ms") > 0.5, s["disk"]["time"])
rx = s["curl"]["stat"]["rx"]
check("curl byte count within 3%", SIZE <= rx <= SIZE * 1.03, f"{100 * (rx / SIZE - 1):+.2f}%")
tag = rec["tags"][s["short"]["tags"][0]]["id"]
n = sum(p["tag"] == tag and p["label"] == "true" for p in rec["procs"])
check("every short process seen", n == SHORT, n)
npm = [c for c in s["npm"]["commands"] if c["label"] == "npm ci"]
check("npm ci detected, with its children's downloads", npm and npm[0]["stat"]["rx"] > 24e6, npm and npm[0]["stat"]["rx"])
hosts = {(d["process"], d["host"]) for d in rep["downloads"] if d["step"] == "npm"}
check("postinstall download is separate", ("node install.js", "speed.cloudflare.com") in hosts, hosts)
check("registry host name", any(h == "registry.npmjs.org" for _, h in hosts))
check("local traffic is not a download", s["client"]["stat"]["rx"] == 0 and s["client"]["stat"]["rx_local"] > 0)
srv = rec["tags"][s["server"]["tags"][0]]["stat"]
check("background server stays with its step", srv["tx_local"] > 0)
mem = {k: s[k]["mem_peak"] / MB for k in s}
check("two processes' memory adds up", 500 <= mem["mem"] < 530, f"{mem['mem']:.0f} MB")
top = [c["mem_peak"] / MB for c in s["mem"]["commands"]]
check("one command's memory", top and 300 <= max(top) < 520, top)
check("peak of a short process", 150 <= mem["mem-short"] < 170, f"{mem['mem-short']:.0f} MB")
check("sleep needs little memory", mem["sleep"] < 20, f"{mem['sleep']:.0f} MB")
dr, dw = ({k: s[k]["stat"][f] / MB for k in s} for f in ("disk_read", "disk_written"))
check("bytes read", 300 <= dr["read"] < 312, f"{dr['read']:.1f} MB")
check("bytes written", 200 <= dw["write"] < 206, f"{dw['write']:.1f} MB")
check("cached reads don't count", dr["cached"] < 5 and dw["cached"] < 1, f"{dr['cached']:.1f} MB")
check("writes from threads", 100 <= dw["threads"] < 103, f"{dw['threads']:.1f} MB")
own = sum(p["stat"]["disk_written"] for p in rec["procs"] if p["tag"] == rec["tags"][s["threads"]["tags"][0]]["id"]) / MB
check("writes from threads are the process's", 100 <= own < 103, f"{own:.1f} MB")
disk = rec["disk"]
check("machine's disks", disk["read"] > 300 * MB and disk["ops"] > 300 and sum(x[1] for x in disk["samples"]) == disk["read"], {k: disk[k] for k in ("read", "written", "ops", "busy_ms")})
machine, kills = rec["memory"], rec.get("oom_kills", [])
phys = os.sysconf("SC_PHYS_PAGES") * os.sysconf("SC_PAGE_SIZE")
check("machine's memory", machine["total"] == phys and 500 * MB < machine["peak"] < phys, f"{machine['peak'] / MB:.0f} of {phys / MB:.0f} MB")
oom_tag = rec["tags"][s["oom"]["tags"][0]]["id"]
check("out-of-memory kill is reported", sum(k["proc"] >= 0 and rec["procs"][k["proc"]]["tag"] == oom_tag for k in kills) == 1 and "The kernel killed `python3` in oom" in md, kills)
check("nothing lost", not any(rec["lost"].values()), rec["lost"])
check("no secret in any output", SECRET not in raw + md + json.dumps(rep))

# A process's own CPU counter is an independent reference.
cpu_procs = sum(p["stat"]["cpu_ns"] for p in rec["procs"] if p["tag"])
cpu_tags = sum(t["stat"]["cpu_ns"] for t in rec["tags"])
check("process and step CPU agree within 5%", abs(cpu_procs / cpu_tags - 1) < 0.05, f"{cpu_procs / 1e9:.2f}s / {cpu_tags / 1e9:.2f}s")
used = os.times()
real = used.children_user + used.children_system - rec["agent_cpu_ns"] / 1e9
print(f"kernel says children used {real:.2f}s in total, including setup before recording")
subprocess.run(["pkill", "-f", "http.server 18765"])
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
