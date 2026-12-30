"""Runs two jobs at once, as two self-hosted runners would, and checks that the
daemon tells them apart without help from the workflow. Needs root."""
import gzip, http.server, json, os, shutil, signal, subprocess, sys, tempfile, threading, time

AGENT, HERE = os.path.abspath(sys.argv[1]), os.path.dirname(os.path.abspath(__file__))
SECRET = "hunter2-do-not-leak"
tmp = tempfile.mkdtemp()
out = f"{tmp}/reports"
failed = []


def check(name, ok, detail=""):
    print(("ok    " if ok else "FAIL  ") + name, detail)
    if not ok:
        failed.append(name)


started = {}
asked = []
sent = []


class Api(http.server.BaseHTTPRequestHandler):  # GitHub's list of a run's jobs
    def do_GET(self):
        iso = lambda t: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t))
        asked.append(self.path)
        # GitHub never sees job 3 end, so the daemon keeps asking.
        jobs = [{"id": 100 + n, "name": f"job {n}", "runner_name": f"runner-{n}", "status": "in_progress" if n == 3 else "completed", "started_at": iso(t),
                 "steps": [{"name": "Burn", "number": 2, "status": "completed", "conclusion": "success", "started_at": iso(t), "completed_at": iso(t + 2)},
                           {"name": "Fetch", "number": 3, "status": "completed", "conclusion": "success", "started_at": iso(t + 2), "completed_at": iso(t + 3)}]}
                for n, t in started.items()]
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({"total_count": len(jobs), "jobs": jobs}).encode())

    def do_POST(self):  # an OpenTelemetry backend
        body = gzip.decompress(self.rfile.read(int(self.headers["Content-Length"])))
        sent.append((self.path, self.headers["Authorization"], body))
        self.send_response(200)
        self.end_headers()

    def log_message(self, *a):
        pass


api = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Api)
threading.Thread(target=api.serve_forever, daemon=True).start()

# A process called Runner.Worker, whose children are steps.
shutil.copy("/bin/bash", f"{tmp}/Runner.Worker")
FILES = {"CI_PROFILER_OUT": out}
OTEL = {"OTEL_EXPORTER_OTLP_ENDPOINT": f"http://127.0.0.1:{api.server_port}/otlp", "OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer%20t"}


def start(outputs):
    cwd = tempfile.mkdtemp(dir=tmp)
    with open(f"{tmp}/log", "w") as log:
        agent = subprocess.Popen([AGENT, "daemon", "-api", f"http://127.0.0.1:{api.server_port}"], stderr=log, cwd=cwd, env={**os.environ, **outputs})
    while "waiting" not in open(f"{tmp}/log").read():
        if agent.poll() is not None:
            sys.exit("daemon failed: " + open(f"{tmp}/log").read())
        time.sleep(0.05)
    return agent, cwd


# Reports of earlier jobs: one is too old.
for name, days in ("1", 31), ("2", 29):
    os.makedirs(f"{out}/{name}")
    open(f"{out}/{name}/report.json", "w").close()
    os.utime(f"{out}/{name}/report.json", (time.time() - days * 86400,) * 2)
agent, _ = start({**FILES, **OTEL})
check("only the old report deleted", os.listdir(out) == ["2"], os.listdir(out))
shutil.rmtree(f"{out}/2")


# With Docker, each job also runs a container, recognisable by its program.
HASH = {1: "md5sum", 2: "sha1sum"}
docker = subprocess.run("docker pull -q alpine", shell=True, capture_output=True).returncode == 0


def run(n, attempt="1"):
    container = f"docker run --rm alpine sh -c 'head -c 500000000 /dev/zero | {HASH[n]}' >/dev/null;" if docker else ""
    env = {**os.environ, "GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": "7", "GITHUB_RUN_ATTEMPT": attempt, "GITHUB_SERVER_URL": "https://github.com",
           "GITHUB_WORKFLOW": "CI", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:1", "GITHUB_REF_NAME": "main", "RUNNER_NAME": f"runner-{n}", "TOKEN": SECRET}
    started[n] = time.time()
    return subprocess.Popen([f"{tmp}/Runner.Worker", "-c", f"""
        GITHUB_ACTION=__run {HERE}/burn.sh job{n} 2
        GITHUB_ACTION=__run_2 bash -c "curl -sSfo /dev/null -r 0-{n * 1_000_000 - 1} -H 'X: {SECRET}' https://dl.google.com/go/go1.25.0.linux-amd64.tar.gz; python3 -c 'b = b\\"x\\" * ({n} * 100 << 20); import time; time.sleep(0.5)'; dd if=/dev/zero of={tmp}/w{n} bs=1M count={n * 50} status=none; {container} true"
        true"""], env=env)


unrelated = subprocess.Popen([f"{HERE}/burn.sh", "unrelated", "3"])
workers = [run(1), run(2)]
for w in workers + [unrelated]:
    w.wait()
deadline = time.time() + 15
while time.time() < deadline and not all(os.path.exists(f"{out}/{i}/report.json") for i in (101, 102)):
    time.sleep(0.1)
while time.time() < deadline and len(sent) < 4:
    time.sleep(0.1)
agent.send_signal(signal.SIGTERM)
check("daemon exits cleanly", agent.wait(10) == 0)
print(open(f"{tmp}/log").read())
check("one report per job", sorted(os.listdir(out)) == ["101", "102"], os.listdir(out))
check("sent to OpenTelemetry", sorted(p for p, _, _ in sent) == ["/otlp/v1/metrics"] * 2 + ["/otlp/v1/traces"] * 2 and {a for _, a, _ in sent} == {"Bearer t"}, [p for p, _, _ in sent])
check("no secret sent", not any(SECRET.encode() in b for _, _, b in sent))
for n in (1, 2):
    check(f"job {n}: a trace of its own", sum(f"burn-job{n}".encode() in b for p, _, b in sent if p.endswith("traces")) == 1)
    raw = open(f"{out}/{100 + n}/report.json").read()
    r = json.loads(raw)
    rec = r["recording"]
    labels = {p["label"] for p in rec["procs"]}
    check(f"job {n}: name and steps from the API", (r["job_name"], [s["name"] for s in r["steps"]]) == (f"job {n}", ["Burn", "Fetch"]), [s["name"] for s in r["steps"]])
    check(f"job {n}: run details", r["run"]["url"] == "https://github.com/o/r/actions/runs/7/attempts/1", r["run"]["url"])
    check(f"job {n}: only its own processes", f"burn-job{n}" in labels and f"burn-job{3 - n}" not in labels and "burn-unrelated" not in labels, labels)
    burn, fetch = r["steps"]
    # On a busy machine, it also waits for a CPU. Both together are all it does.
    cpu, wait = (burn["stat"][k] / 1e6 / (burn["end_ms"] - burn["start_ms"]) for k in ("cpu_ns", "runq_ns"))
    check(f"job {n}: CPU time", 0.9 < cpu + wait < 1.1 and cpu > 0.3, f"{cpu:.3f} cores, waiting for {wait:.3f}")
    check(f"job {n}: samples add up to the CPU time", abs(burn["avg_cores"] - cpu) < 0.02, f"{burn['avg_cores']:.3f} cores")
    rx = fetch["stat"]["rx"]
    check(f"job {n}: download", n * 1e6 <= rx <= n * 1e6 * 1.03 + 20000, rx)
    mem = fetch["mem_peak"] / (1 << 20)
    check(f"job {n}: memory", n * 100 <= mem < n * 100 + 30 and rec["memory"]["peak"] > fetch["mem_peak"], f"{mem:.0f} MB")
    written = fetch["stat"]["disk_written"] / (1 << 20)
    check(f"job {n}: disk writes", n * 50 <= written < n * 50 + 3, f"{written:.1f} MB")
    if docker:
        tags = [rec["tags"][t]["id"] for t in fetch["tags"]]
        cpu = sum(p["stat"]["cpu_ns"] for p in rec["procs"] if p["label"] == HASH[n] and p["tag"] in tags) / 1e9
        check(f"job {n}: its own container", cpu > 0.1 and HASH[3 - n] not in labels, f"{cpu:.1f} s")
    check(f"job {n}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw)

agent = subprocess.Popen([AGENT, "daemon", "-ready", f"{tmp}/ready"], stderr=subprocess.PIPE, text=True)
time.sleep(1)
running = agent.poll() is None and os.path.exists(f"{tmp}/ready")
agent.terminate()
log = agent.communicate(timeout=10)[1]
check("without outputs: runs with a warning, doesn't record", running and agent.returncode == 0 and "no output" in log and "waiting" not in log, log)
# Only OpenTelemetry: no files, so a job must not get lost if the daemon has to stop meanwhile.
before = set(os.listdir(out))
agent, cwd = start(OTEL)
del asked[:], sent[:]
started[3] = time.time()
subprocess.run([f"{tmp}/Runner.Worker", "-c", f"GITHUB_ACTION=__run {HERE}/burn.sh job3 1\ntrue"],
               env={**os.environ, "GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": "8", "GITHUB_RUN_ATTEMPT": "1", "RUNNER_NAME": "runner-3"})
deadline = time.time() + 10
while time.time() < deadline and not asked:
    time.sleep(0.05)
agent.send_signal(signal.SIGTERM)
check("without files: exits cleanly", agent.wait(25) == 0)
print(open(f"{tmp}/log").read())
check("without files: sent while stopping", sorted(p for p, _, _ in sent) == ["/otlp/v1/metrics", "/otlp/v1/traces"] and any(b"burn-job3" in b for _, _, b in sent), [p for p, _, _ in sent])
check("without files: none written", not os.listdir(cwd) and set(os.listdir(out)) == before, os.listdir(cwd))
subprocess.run(["rm", "-rf", tmp])
sys.exit(f"{len(failed)} failed" if failed else 0)
