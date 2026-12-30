"""Records known workloads on a real kernel and checks the result.

This process plays the runner's worker: each child it starts is a step.
Needs root, the host's PID namespace and network access.
"""
import http.server, json, os, signal, socket, subprocess, sys, tempfile, threading, time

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


class Files(http.server.BaseHTTPRequestHandler):  # GET /N sends N bytes at about 50 MB/s
    def do_GET(self):
        n = int(self.path[1:])
        self.send_response(200)
        self.send_header("Content-Length", str(n))
        self.end_headers()
        while n > 0:
            n -= self.wfile.write(bytes(min(n, 1 << 20)))
            time.sleep(0.02)

    def log_message(self, *a):
        pass


# On this machine's own address instead of localhost, so that it counts as a
# download. Public servers refuse to send this much for every test.
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as u:
    u.connect(("192.0.2.1", 9))  # sends nothing, only picks the address
    IP = u.getsockname()[0]
files = http.server.ThreadingHTTPServer((IP, 0), Files)
threading.Thread(target=files.serve_forever, daemon=True).start()

subprocess.run(["dd", "if=/dev/urandom", f"of={tmp}/big", "bs=1M", "count=600", "status=none"], check=True)
os.sync()
os.makedirs(f"{tmp}/app/dep")
json.dump({"name": "dep", "version": "1.0.0", "scripts": {"postinstall": "node install.js"}}, open(f"{tmp}/app/dep/package.json", "w"))
open(f"{tmp}/app/dep/install.js", "w").write(
    f"fetch('http://{IP}:{files.server_port}/20000000').then(r=>r.arrayBuffer())")
json.dump({"name": "app", "version": "1.0.0", "dependencies": {"dep": "file:./dep", "typescript": "5.9.3"}}, open(f"{tmp}/app/package.json", "w"))
subprocess.run(["npm", "install", "--package-lock-only", "--install-links", "--silent"], cwd=f"{tmp}/app", check=True, timeout=120)
print("setup done")

start = time.time()
agent = subprocess.Popen([AGENT, "record", "-out", out, "-ready", ready, "-worker-pid", str(os.getpid()), *sys.argv[2:]])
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
step("curl", f"curl -sSfo /dev/null -H 'X-Test: {SECRET}' http://{IP}:{files.server_port}/{SIZE}")
SHORT = 3000
step("short", f"for i in $(seq {SHORT}); do /bin/true; done")
step("npm", "cd app && npm ci --install-links --cache ../npm-cache --silent --foreground-scripts")
# The same package again without the install script, which would download each time.
step("npm-warm", "cd app && rm -rf node_modules && npm ci --install-links --cache ../npm-cache --silent --ignore-scripts")
step("server", "python3 -m http.server 18765 --bind 127.0.0.1 >/dev/null 2>&1 & sleep 1")
step("client", """for i in 1 2 3; do curl -sfo /dev/null http://127.0.0.1:18765/app/package-lock.json; done; sleep 1
python3 -c '
import os, socket
def get():
    s = socket.create_connection(("127.0.0.1", 18765))
    s.sendall(b"GET /app/package-lock.json HTTP/1.0\\r\\n\\r\\n")
    return s
s = get()
while s.recv(1000, socket.MSG_PEEK): s.recv(5000)
s, (r, w) = get(), os.pipe()
while n := os.splice(s.fileno(), w, 5000): os.read(r, n)'""")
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
# Needs 200 MB but may only keep 100 in memory, then reads all of it again.
swap = os.path.exists(f"{cg}/memory.swap.max") and int(next(l for l in open("/proc/meminfo") if l.startswith("SwapFree:")).split()[1]) >> 10 > 300
if swap:
    open(f"{cg}/memory.swap.max", "w").write("max")
    step("swap", f"echo $BASHPID > {cg}/cgroup.procs; exec python3 -c 'import time; b = b\"x\" * (200 << 20); time.sleep(1); b.count(b\"y\")'")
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

check("all steps found", list(s) == ["cpu", "sleep", "disk", "read", "write", "cached", "threads", "curl", "short", "npm", "npm-warm", "server", "client", "mem", "mem-short", "oom"] + ["swap"] * swap, list(s))
busy, cores = share("cpu", "cpu_ms"), s["cpu"]["avg_cores"]
check("cpu step is busy", busy > 0.9 and 0.85 < cores < 1.1, f"{busy:.0%} of the time, {cores:.2f} cores")
check("sleep step is idle", share("sleep", "idle_ms") > 0.95)
# Not its label: reading from a fast disk takes about as much CPU time as waiting for it.
cpu, runq, io = (s["disk"]["stat"][k] / 1e6 / wall("disk") for k in ("cpu_ns", "runq_ns", "disk_wait_ns"))
check("disk step waits on disk", io > 0.3 and 0.9 < cpu + runq + io < 1.1, f"{io:.0%} of the time, {cpu:.0%} on a CPU")
rx = s["curl"]["stat"]["rx"]
check("curl byte count within 3%", SIZE <= rx <= SIZE * 1.03, f"{100 * (rx / SIZE - 1):+.2f}%")
tag = rec["tags"][s["short"]["tags"][0]]["id"]
n = sum(p["tag"] == tag and p["label"] == "true" for p in rec["procs"])
check("every short process seen", n == SHORT, n)
npm = [c for c in s["npm"]["commands"] if c["label"] == "npm ci"]
check("npm ci detected, with its children's downloads", npm and npm[0]["stat"]["rx"] > 24e6, npm and npm[0]["stat"]["rx"])
check("npm ci downloaded its packages", npm and npm[0].get("cache") == "downloaded")
warm = [(c.get("cache"), c["stat"]["rx"]) for c in s["npm-warm"]["commands"] if c["label"] == "npm ci"]
check("the next one had a warm cache", [c for c, _ in warm] == ["warm"], warm)
hosts = {(d["process"], d["host"]) for d in rep["downloads"] if d["step"] == "npm"}
check("postinstall download is separate", ("node install.js", IP) in hosts, hosts)
check("registry host name", any(h == "registry.npmjs.org" for _, h in hosts))
check("local traffic is not a download", s["client"]["stat"]["rx"] == 0 and s["client"]["stat"]["rx_local"] > 0)
srv = rec["tags"][s["server"]["tags"][0]]["stat"]
check("background server stays with its step", srv["tx_local"] > 0)
got = s["client"]["stat"]["rx_local"]
check("bytes that are peeked at or spliced count once", got == srv["tx_local"], f"{got} received, {srv['tx_local']} sent")
mem = {k: s[k]["mem_peak"] / MB for k in s}
check("two processes' memory adds up", 500 <= mem["mem"] < 530, f"{mem['mem']:.0f} MB")
top = [c["mem_peak"] / MB for c in s["mem"]["commands"]]
check("one command's memory", top and 300 <= max(top) < 520, top)
check("peak of a short process", 150 <= mem["mem-short"] < 170, f"{mem['mem-short']:.0f} MB")
if swap:
    check("memory in swap counts", 200 <= mem["swap"] < 230, f"{mem['swap']:.0f} MB")
    check("reading from swap is reported", rec["memory"].get("swap_in", 0) >= 100e6 and "back from swap, which slows down a job" in md, {k: rec["memory"].get(k) for k in ("swap_in", "swap_out")})
else:
    print("skip  swap: this machine has too little of it")
check("sleep needs little memory", mem["sleep"] < 20, f"{mem['sleep']:.0f} MB")
dr, dw = ({k: s[k]["stat"][f] / MB for k in s} for f in ("disk_read", "disk_written"))
check("bytes read", 300 <= dr["read"] < 312, f"{dr['read']:.1f} MB")
check("bytes written", 200 <= dw["write"] < 206, f"{dw['write']:.1f} MB")
check("cached reads don't count", dr["cached"] < 5 and dw["cached"] < 1, f"{dr['cached']:.1f} MB")
check("writes from threads", 100 <= dw["threads"] < 103, f"{dw['threads']:.1f} MB")
own = sum(p["stat"]["disk_written"] for p in rec["procs"] if p["tag"] == rec["tags"][s["threads"]["tags"][0]]["id"]) / MB
check("writes from threads are the process's", 100 <= own < 103, f"{own:.1f} MB")
disk = rec["disk"]
ends = [t["start_ms"] + (len(t["slices"] or []) - 1) * rec["slice_ms"] for t in rec["tags"]]
check("samples stay in place", max(ends) <= rec["duration_ms"] + 1, f"every {rec['slice_ms']} ms, {len(disk['samples'])} samples")
last = rec["tags"][s["curl"]["tags"][0]]
got = [n for n, x in enumerate(last["slices"]) if x[3]]
load = [x[0] / 1000 / rec["slice_ms"] for x in rec["tags"][s["cpu"]["tags"][0]]["slices"][1:int(wall("cpu") / rec["slice_ms"]) - 1]]
off = sum(abs(x - 1) > 0.4 for x in load) / len(load)
check("samples are even", off < 0.1, f"{off:.0%} far off, {min(load):.2f} to {max(load):.2f} cores")
late = got[-1] * rec["slice_ms"] - (last["end_ms"] - last["start_ms"])  # curl exits right after its last data
check("the download ends when curl does", -300 < late <= rec["slice_ms"], f"{late:+.0f} ms")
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
