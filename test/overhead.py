"""Times workloads with and without the agent, alternating on one machine.

Hosted VMs differ from each other by more than the overhead we look for, so
comparing separate jobs would only measure noise. Needs root.
"""
import os, signal, statistics, subprocess, sys, tempfile, time

AGENT, ROUNDS = os.path.abspath(sys.argv[1]), int(sys.argv[2]) if len(sys.argv) > 2 else 7
WORK = {
    "process starts (worst case)": "for i in $(seq 1500); do /bin/true; done",
    "context switches (worst case)": "python3 -c \"import os\nr,w=os.pipe();a,b=os.pipe()\nif os.fork()==0:\n  for _ in range(60000): os.read(r,1);os.write(b,b'x')\n  os._exit(0)\nfor _ in range(60000): os.write(w,b'x');os.read(a,1)\"",
    "parallel compile": "d=$(mktemp -d); for i in $(seq 40); do echo '#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n#include <math.h>' > $d/$i.c; seq 400 | sed 's/.*/int f&(int a){return a*&+printf(\"%d\",a);}/' >> $d/$i.c; done; ls $d/*.c | xargs -P $(nproc) -I{} cc -O2 -c {} -o {}.o; rm -r $d",
}
tmp = tempfile.mkdtemp()
times = {(w, on): [] for w in WORK for on in (0, 1)}


def run(on):
    agent = None
    if on:
        ready = f"{tmp}/ready"
        if os.path.exists(ready):
            os.remove(ready)
        agent = subprocess.Popen([AGENT, "record", "-out", f"{tmp}/rec.json", "-ready", ready, "-worker-pid", str(os.getpid())])
        while not os.path.exists(ready):
            assert agent.poll() is None, "agent failed"
            time.sleep(0.02)
    for name, cmd in WORK.items():
        t = time.perf_counter()
        subprocess.run(["bash", "-c", cmd], check=True, stderr=subprocess.DEVNULL)
        times[name, on].append(time.perf_counter() - t)
    if agent:
        agent.send_signal(signal.SIGTERM)
        assert agent.wait(20) == 0


run(0)  # warm up the caches
for v in times.values():
    v.clear()
for i in range(ROUNDS):
    for on in ((0, 1), (1, 0))[i % 2]:
        run(on)
for name in WORK:
    a, b = (statistics.median(times[name, on]) for on in (0, 1))
    spread = 100 * (max(times[name, 0]) - min(times[name, 0])) / a
    print(f"{name}: {a:.2f}s without, {b:.2f}s with, {100 * (b / a - 1):+.1f}% (spread without agent: {spread:.0f}%)")
