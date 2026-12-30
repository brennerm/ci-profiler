"""Checks what the DaemonSet's agent reported for a run of the ARC workflow, against GitHub's own list of jobs.

Usage: arc.py OWNER/REPO RUN_ID KUBECTL...
"""
import json, shlex, subprocess, sys

repo, run, *KUBECTL = sys.argv[1:]
EXPECT = {"burn-composite-a": "Run ./test/composite", "burn-composite-b": "Run ./test/composite",
          "burn-js-main": "Run ./test/js-action", "burn-js-post": "Post Run ./test/js-action",
          "npm ci": "Run npm ci", "tail": "Memory", "dd": "Disk", "curl": "Download"}
SIZE, failed = 10_000_000, 0


def check(name, ok, detail=""):
    global failed
    failed += not ok
    print("  " + ("ok    " if ok else "FAIL  ") + name, detail)


def agent(*cmd):
    args = ["-n", "ci-profiler", "exec", "ds/ci-profiler", "--", *cmd]
    return subprocess.run([*KUBECTL, *(map(shlex.quote, args) if "ssh" in KUBECTL[0] else args)], capture_output=True, text=True, timeout=60).stdout


jobs = json.loads(subprocess.run(["gh", "api", f"repos/{repo}/actions/runs/{run}/jobs"], check=True, capture_output=True, text=True).stdout)["jobs"]
for j in jobs:
    print(f"\n{j['name']} (job {j['id']}, {j['conclusion']}, runner {j['runner_name']})")
    raw = agent("cat", f"/var/lib/ci-profiler/{j['id']}/report.json")
    check("job succeeded and has a report", raw and j["conclusion"] == "success")
    if not raw:
        continue
    r = json.loads(raw)
    rec, steps = r["recording"], {s["name"]: s for s in r["steps"]}
    step_of = {rec["tags"][t]["id"]: s["name"] for s in r["steps"] for t in s["tags"]}
    variant = j["name"].split("(")[1][0]
    check("job name and runner", (r["job_name"], rec["github"]["RUNNER_NAME"]) == (j["name"], j["runner_name"]))
    burns = {p["label"] for p in rec["procs"] if p["label"] in ("burn-a", "burn-b", "burn-c")}
    check("only its own processes", burns == {f"burn-{variant}"}, burns)
    for label, want in {f"burn-{variant}": "Burn", **EXPECT}.items():
        got = {step_of.get(p["tag"]) for p in rec["procs"] if p["label"] == label}
        check(f"{label} in its step", want in got if label in ("dd", "tail", "curl") else got == {want}, got)
    # Steps that start a process: the runner does "Set up job" and "Complete job" by itself.
    names = {s["name"] for s in j["steps"] if s["conclusion"] == "success"} - {"Set up job", "Complete job"}
    check("every step has its name from GitHub", names <= set(steps), names - set(steps))
    if names <= set(steps):
        rx, mem = steps["Download"]["stat"]["rx"], steps["Memory"]["mem_peak"] / (1 << 20)
        check("downloaded bytes within 3%", SIZE <= rx <= SIZE * 1.03, rx)
        check("host names", any(d["host"] == "dl.google.com" for d in r["downloads"]), sorted({d["host"] for d in r["downloads"]}))
        check("memory", 200 <= mem < 230, f"{mem:.0f} MB")
        check("disk writes", 100 <= steps["Disk"]["stat"]["disk_written"] / (1 << 20) < 103)
    check("nothing lost", not any(rec["lost"].values()), rec["lost"])
print(f"\n{failed} failed")
sys.exit(bool(failed) or not jobs)
