"""Times workloads with and without the agent, alternating on one machine.

Usage: overhead.py AGENT [ROUNDS] [INTERVAL...]. Needs root.
Hosted VMs differ from each other by more than the overhead we look for, so
comparing separate jobs would only measure noise.
"""
import glob, json, os, signal, statistics, subprocess, sys, tempfile, time

AGENT, ROUNDS = os.path.abspath(sys.argv[1]), int(sys.argv[2]) if len(sys.argv) > 2 else 5
CONFIGS = [None, *(sys.argv[3:] or ["100ms"])]  # None: without the agent
COMPILE = "d=$(mktemp -d); for i in $(seq 16); do echo '#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n#include <math.h>' > $d/$i.c; seq 400 | sed 's/.*/int f&(int a){return a*&+printf(\"%d\",a);}/' >> $d/$i.c; done; ls $d/*.c | xargs -P $(nproc) -I{} cc -O2 -c {} -o {}.o; rm -r $d"
CROWDED = "parallel compile beside 1000 idle processes"
WORK = {
    "process starts (worst case)": "for i in $(seq 1500); do /bin/true; done",
    "context switches (worst case)": "python3 -c \"import os\nr,w=os.pipe();a,b=os.pipe()\nif os.fork()==0:\n  for _ in range(60000): os.read(r,1);os.write(b,b'x')\n  os._exit(0)\nfor _ in range(60000): os.write(w,b'x');os.read(a,1)\"",
    "parallel compile": COMPILE,
    CROWDED: COMPILE,
}
tmp = tempfile.mkdtemp()
times = {(w, c): [] for w in WORK for c in CONFIGS}
used = {(w, c): [] for w in WORK for c in CONFIGS}  # share of one core
samples = {c: [] for c in CONFIGS}  # bytes per minute


def cpu(pid):
    total = 0
    for f in glob.glob(f"/proc/{pid}/task/*/schedstat"):
        total += int(open(f).read().split()[0])
    return total / 1e9


def run(config):
    agent = None
    if config:
        ready = f"{tmp}/ready"
        if os.path.exists(ready):
            os.remove(ready)
        agent = subprocess.Popen([AGENT, "record", "-out", f"{tmp}/rec.json", "-ready", ready, "-worker-pid", str(os.getpid()), "-interval", config])
        while not os.path.exists(ready):
            assert agent.poll() is None, "agent failed"
            time.sleep(0.02)
    for name, cmd in WORK.items():
        idle = None
        if name == CROWDED:
            idle = subprocess.Popen(["bash", "-c", "for i in $(seq 1000); do sleep 100 & done; echo up; wait"], stdout=subprocess.PIPE, start_new_session=True)
            idle.stdout.readline()
        before = cpu(agent.pid) if agent else 0
        t = time.perf_counter()
        subprocess.run(["bash", "-c", cmd], check=True, stderr=subprocess.DEVNULL)
        t = time.perf_counter() - t
        times[name, config].append(t)
        used[name, config].append((cpu(agent.pid) - before) / t if agent else 0)
        if idle:
            os.killpg(idle.pid, signal.SIGKILL)
            idle.wait()
    if agent:
        agent.send_signal(signal.SIGTERM)
        assert agent.wait(20) == 0
        rec = json.load(open(f"{tmp}/rec.json"))
        size = sum(len(json.dumps(x, separators=(",", ":"))) for x in [rec["memory"]["samples"], rec["disk"]["samples"], *(t["slices"] for t in rec["tags"])])
        samples[config].append(size / rec["duration_ms"] * 60000)


run(None)  # warm up the caches
for d in (times, used):
    for v in d.values():
        v.clear()
for i in range(ROUNDS):
    n = i % len(CONFIGS)
    for c in CONFIGS[n:] + CONFIGS[:n]:  # another one goes first each time
        run(c)
for name in WORK:
    base = times[name, None]
    a = statistics.median(base)
    print(f"{name}: {a:.2f}s without agent (spread {100 * (max(base) - min(base)) / a:.0f}%)")
    for c in CONFIGS[1:]:
        b = statistics.median(times[name, c])
        # Each round compares neighbours in time, which cancels slow drifts.
        diff = sorted(100 * (y / x - 1) for x, y in zip(base, times[name, c]))
        q = len(diff) // 4
        print(f"  every {c}: {b:.2f}s, {statistics.median(diff):+.1f}% (middle half of rounds {diff[q]:+.1f} to {diff[-1 - q]:+.1f}%), agent uses {100 * statistics.median(used[name, c]):.1f}% of a core")
print("samples in the report: " + ", ".join(f"{statistics.median(samples[c]) / 1e3:.0f} kB per minute every {c}" for c in CONFIGS[1:]))
