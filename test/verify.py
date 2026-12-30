"""Checks the reports of the jobs in test.yml. Usage: verify.py DIR EXPECTED_REPORTS"""
import glob, json, os, sys

EXPECT = {  # process name → step it must belong to
    "burn-named": "Named step", "burn-run-1": "Run test/burn.sh run-1 2", "burn-run-2": "Run test/burn.sh run-2 2",
    "burn-composite-a": "Run ./test/composite", "burn-composite-b": "Run ./test/composite",
    "burn-js-main": "Run ./test/js-action", "burn-js-post": "Post Run ./test/js-action",
    "burn-background": "Background process",
    # In containers and image builds.
    "md5sum": "Container", "sha1sum": "Exec", "sha256sum": "Buildx",
}
SIZE = 50_000_000
failed = 0
reports = [json.load(open(f)) for f in glob.glob(f"{sys.argv[1]}/**/report.json", recursive=True)]


def check(name, ok, detail=""):
    global failed
    failed += not ok
    print("  " + ("ok    " if ok else "FAIL  ") + name, detail)


for r in reports:
    rec = r["recording"]
    print(f"\n{r['job_name']} (job {r['job_id']}, kernel {rec['kernel']}, {rec['cpus']} CPUs)")
    steps_of_tag = {rec["tags"][t]["id"]: s for s in r["steps"] for t in s["tags"]}
    right = total = 0
    for name, want in EXPECT.items():
        found = [p for p in rec["procs"] if p["label"] == name]
        got = {steps_of_tag[p["tag"]]["name"] if p["tag"] in steps_of_tag else "(none)" for p in found}
        cpu = sum(p["stat"]["cpu_ns"] for p in found)
        total += cpu
        right += cpu if got == {want} else 0
        check(name, got == {want}, "" if got == {want} else f"in {got}, want {want}")
    check("known CPU time in the right step ≥ 95%", total and right / total >= 0.95, f"{100 * right / max(total, 1):.1f}%")
    dl = [s for s in r["steps"] if s["name"] == "Download"]
    rx = dl[0]["stat"]["rx"] if dl else 0
    check("downloaded bytes within 3%", SIZE <= rx <= SIZE * 1.03, f"{100 * (rx / SIZE - 1):+.2f}%")
    box = [d["rx"] for d in r["downloads"] if d["step"] == "Container" and d["process"] == "ssl_client" and d["host"] == "dl.google.com"]
    check("download in a container", len(box) == 1 and 20_895_394 <= box[0] < 20_895_394 * 1.03, box)
    pulls = [(steps_of_tag[p["tag"]]["name"], p["image"], p["layers"], p["size"]) for p in rec.get("pulls", []) if p["tag"] in steps_of_tag]
    by_docker = {}
    for d in r["downloads"]:
        by_docker[d["step"], d["process"]] = by_docker.get((d["step"], d["process"]), 0) + d["rx"]
    check("pull by docker run", any(p[:2] == ("Container", "alpine:latest") for p in pulls) and by_docker.get(("Container", "dockerd"), 0) > 3e6, pulls)
    kit = [p for p in pulls if "moby/buildkit" in p[1]]
    # The action asks for it twice, but only the first time has something to download.
    check("pull by an action", len({p[0] for p in kit}) == 1 and [p[2] > 0 for p in kit].count(True) == 1 and by_docker.get((kit[0][0], "dockerd"), 0) > 50e6, kit)
    check("base image of a build", by_docker.get(("Buildx", "buildkitd"), 0) > 3e6, by_docker)
    docker_build = [s["stat"]["cpu_ns"] / 1e9 for s in r["steps"] if s["name"] == "Docker build"]
    check("CPU time of a RUN line", docker_build and docker_build[0] > 0.3, docker_build)
    check("host name", any(d["host"] == "dl.google.com" for d in r["downloads"]), [d["host"] for d in r["downloads"]][:5])
    mem = [s["mem_peak"] / (1 << 20) for s in r["steps"] if s["name"] == "Memory"]
    check("peak memory of a step", mem and 300 <= mem[0] < 330, mem)
    check("machine's memory", rec["memory"]["total"] > rec["memory"]["peak"] > 300 << 20, {k: rec["memory"][k] for k in ("total", "peak")})
    written = [s["stat"]["disk_written"] / (1 << 20) for s in r["steps"] if s["name"] == "Disk"]
    check("bytes a step wrote", written and 100 <= written[0] < 103, written)
    check("machine's disks", rec["disk"]["read"] + rec["disk"]["written"] > 0 and rec["disk"]["samples"], {k: rec["disk"][k] for k in ("read", "written", "ops", "busy_ms")})
    run, env = r.get("run") or {}, os.environ
    check("run details", all(run.get(k) == env.get(v) for k, v in {
        "repository": "GITHUB_REPOSITORY", "id": "GITHUB_RUN_ID", "attempt": "GITHUB_RUN_ATTEMPT", "workflow": "GITHUB_WORKFLOW", "commit": "GITHUB_SHA"}.items()), run)
    check("nothing lost", not any(rec["lost"].values()), rec["lost"])
    check("no secret", "hunter2" not in json.dumps(r))
    print("  steps:", [(s["name"], s["key"], s["match"], round((s["end_ms"] - s["start_ms"]) / 1000, 1)) for s in r["steps"]])
    print(f"  matched CPU overall: {100 * r['attributed_cpu_share']:.1f}%; not matched:", [(u["label"], round(u["cpu_ms"])) for u in r["unattributed"] or []][:12])

print()
check("one report per job", len(reports) == int(sys.argv[2]), len(reports))
check("job IDs are distinct", len({r["job_id"] for r in reports}) == len(reports))
check("job names are distinct", len({r["job_name"] for r in reports}) == len(reports))
sys.exit(1 if failed else 0)
