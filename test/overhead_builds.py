"""Builds GCC with and without the agent, alternating on one machine.

Usage: overhead_builds.py run AGENT CACHE_DIR RESULT [ROUNDS] [SHIFT] [MAKE_TARGET]. Needs root.
       overhead_builds.py compare RESULT...
overhead.py is quick and looks for the worst case. This one takes long, and
shows what a long job costs: the agent keeps every process until the job ends,
so its memory and report grow with the build. A MAKE_TARGET builds less, to try
out this script. Results of several machines can be compared together, because
each round only compares builds of the same machine. An odd SHIFT starts with
the agent, so give each machine another number.
"""
import glob, hashlib, json, os, shutil, signal, statistics, subprocess, sys, tarfile, tempfile, time, urllib.request

NAME = "gcc-16.2.0"
URL = f"https://ftp.gnu.org/gnu/gcc/{NAME}/{NAME}.tar.xz"
SHA256 = "e6738e29597f733270731aa90600f37ffdc045079dfc27ec7e8192cc81085c3e"
# Only the C compiler, built once: about 10 minutes with 4 CPUs. Needs libgmp-dev, libmpfr-dev and libmpc-dev.
CONFIGURE = "../configure --disable-bootstrap --disable-multilib --enable-languages=c MAKEINFO=true"
BPF_STATS = "/proc/sys/kernel/bpf_stats_enabled"


def fetch():
    if os.path.exists(SRC):
        return
    os.makedirs(CACHE, exist_ok=True)
    with urllib.request.urlopen(URL) as r:
        data = r.read()
    assert hashlib.sha256(data).hexdigest() == SHA256, "wrong checksum"
    with open(f"{tmp}/src", "wb") as f:
        f.write(data)
    with tarfile.open(f"{tmp}/src") as t:
        t.extractall(f"{SRC}.part", filter="data")
    os.rename(f"{SRC}.part/{NAME}", SRC)
    os.rmdir(f"{SRC}.part")


def bpf_time(pid):
    """Seconds spent in the agent's eBPF programs, while BPF_STATS is on."""
    total = 0
    for f in glob.glob(f"/proc/{pid}/fdinfo/*"):
        try:
            fields = dict(line.split(":", 1) for line in open(f).read().splitlines() if ":" in line)
        except FileNotFoundError:
            continue
        total += int(fields.get("run_time_ns", 0))
    return total / 1e9


def timed(cmd, **kw):
    """Wall time, and the resources of the command with all its children."""
    t = time.perf_counter()
    p = subprocess.Popen(cmd, **kw)
    _, status, use = os.wait4(p.pid, 0)
    p.returncode = os.waitstatus_to_exitcode(status)
    return time.perf_counter() - t, use, p.returncode


def finish(p):
    """CPU seconds and peak MB of a process until it ends. ru_maxrss would be at
    least this script's own peak, because Linux keeps that when a child starts."""
    peak = 0
    while hwm := [line for line in open(f"/proc/{p.pid}/status") if line.startswith("VmHWM")]:
        peak = int(hwm[0].split()[1]) / 1e3
        time.sleep(0.001)
    _, status, use = os.wait4(p.pid, 0)
    p.returncode = os.waitstatus_to_exitcode(status)
    return use.ru_utime + use.ru_stime, peak


def build(with_agent, stats=False):
    shutil.rmtree(f"{SRC}/build", ignore_errors=True)
    os.mkdir(f"{SRC}/build")
    os.sync()  # not in the next build's time
    agent, r = None, {}
    if with_agent:
        ready = f"{tmp}/ready"
        if os.path.exists(ready):
            os.remove(ready)
        agent = subprocess.Popen([AGENT, "record", "-out", f"{tmp}/rec.json", "-ready", ready, "-worker-pid", str(os.getpid())])
        while not os.path.exists(ready):
            assert agent.poll() is None, "agent failed"
            time.sleep(0.02)
    try:
        with open(f"{tmp}/log", "w") as log:
            r["wall"], use, code = timed(["bash", "-c", BUILD], cwd=f"{SRC}/build", stdout=log, stderr=log)
        assert code == 0, "build failed:\n" + "".join(open(f"{tmp}/log").readlines()[-20:])
        # Has the eBPF programs in it: they run as part of the build's processes.
        r["cpu"] = use.ru_utime + use.ru_stime
        if stats:
            r["bpf"] = bpf_time(agent.pid)
    finally:
        if agent:
            agent.send_signal(signal.SIGTERM)
            r["agent_cpu"], r["agent_mb"] = finish(agent)
    if agent:
        assert agent.returncode == 0, "agent failed"
        rec = json.load(open(f"{tmp}/rec.json"))
        r["procs"], r["lost"] = len(rec["procs"]), rec["lost"]
        t = time.perf_counter()
        report = subprocess.Popen([AGENT, "report", "-in", f"{tmp}/rec.json", "-md", f"{tmp}/summary.md", "-json", f"{tmp}/report.json"], stdout=subprocess.DEVNULL)
        _, r["report_mb"] = finish(report)
        r["report_s"] = time.perf_counter() - t
        assert report.returncode == 0, "report failed"
        r["report_size"] = os.path.getsize(f"{tmp}/report.json") / 1e6
    print(("with agent:    " if with_agent else "without agent: ") + ", ".join(f"{k} {v:.1f}" if isinstance(v, float) else f"{k} {v}" for k, v in r.items()), flush=True)
    return r


def run():
    global AGENT, CACHE, SRC, BUILD, tmp
    AGENT, CACHE, result = map(os.path.abspath, sys.argv[2:5])
    rounds = int(sys.argv[5]) if len(sys.argv) > 5 else 5
    shift = int(sys.argv[6]) if len(sys.argv) > 6 else 0
    target = sys.argv[7] if len(sys.argv) > 7 else ""
    SRC, BUILD, tmp = f"{CACHE}/{NAME}", f"{CONFIGURE} && make -j{os.cpu_count()} {target}", tempfile.mkdtemp()
    fetch()
    print("warming up", flush=True)
    build(False)  # fills the file cache, and brings the CPU to its lasting temperature
    without, with_ = [], []
    for i in range(rounds):
        for a in (False, True) if (i + shift) % 2 == 0 else (True, False):
            (with_ if a else without).append(build(a))
    # Timing every eBPF call costs time itself, so this is a build of its own.
    old = open(BPF_STATS).read()
    try:
        open(BPF_STATS, "w").write("1")
        stats = build(True, stats=True)
    finally:
        open(BPF_STATS, "w").write(old)
    shutil.rmtree(f"{SRC}/build")
    json.dump({"build": f"{NAME} {target or 'full build'}", "cpus": os.cpu_count(), "without": without, "with": with_, "stats": stats}, open(result, "w"))


def compare():
    results = [json.load(open(f)) for f in sys.argv[2:]]
    without, with_ = [r for x in results for r in x["without"]], [r for x in results for r in x["with"]]
    stats = [x["stats"] for x in results]
    med = lambda k, runs=with_: statistics.median(r[k] for r in runs)
    print(f"{', '.join(sorted({x['build'] for x in results}))} on {len(results)} machine(s) with {', '.join(sorted({str(x['cpus']) for x in results}))} CPUs, {len(with_)} rounds")
    for k, name in ("wall", "wall time"), ("cpu", "CPU time"):
        # Each round compares neighbours in time on one machine, which cancels
        # slow drifts and differences between machines.
        diff = sorted(100 * (y[k] / x[k] - 1) for x, y in zip(without, with_))
        print(f"{name}: {med(k, without):.0f}s without agent, {med(k):.0f}s with, {statistics.median(diff):+.2f}% (rounds {', '.join(f'{d:+.2f}' for d in diff)})")
    print(f"eBPF programs: {med('bpf', stats):.1f}s, {statistics.median(100 * s['bpf'] / s['cpu'] for s in stats):.2f}% of the build's CPU time")
    print(f"agent: {med('agent_cpu'):.1f}s CPU, {statistics.median(100 * r['agent_cpu'] / r['wall'] for r in with_):.1f}% of a core, {med('agent_mb'):.0f} MB peak memory, {med('procs'):.0f} processes")
    print(f"report: {med('report_s'):.2f}s, {med('report_mb'):.0f} MB peak memory, {med('report_size'):.1f} MB large")
    lost = [r["lost"] for r in with_ + stats if any(r["lost"].values())]
    assert not lost, f"lost records: {lost}"


{"run": run, "compare": compare}[sys.argv[1]]()
