#!/usr/bin/env python3
"""Loads report.json files into the local Tempo and Prometheus.

Usage: load.py FILE_OR_DIRECTORY...
Loading a report again is harmless: trace IDs and timestamps stay the same.
internal/otlp does the same conversion in the agent. Change them together.
"""
import datetime, hashlib, json, pathlib, sys, time, urllib.error, urllib.parse, urllib.request

TEMPO, PROM, GRAFANA = "http://localhost:4318/v1/traces", "http://localhost:9090/api/v1/otlp/v1/metrics", "http://localhost:3000"
MIN_SPAN_MS = 5  # shorter processes are only counted, to keep traces readable

# Labels of ci_job_info, which has one series per job. The samples only have the job ID.
RUN_LABELS = {"platform": "platform", "repository": "repository", "workflow": "workflow", "run_id": "id", "run_attempt": "attempt", "branch": "branch", "run_url": "url"}


def post(url, body):
    req = urllib.request.Request(url, json.dumps(body).encode(), {"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            answer = r.read()
    except urllib.error.HTTPError as e:
        sys.exit(f"{url}: HTTP {e.code}: {e.read().decode()[:500]}")
    except urllib.error.URLError as e:
        sys.exit(f"{url}: {e.reason}. Is the stack running? (make viz)")
    if answer.strip().startswith(b"{") and json.loads(answer).get("partialSuccess"):
        sys.exit(f"{url}: {answer.decode()[:500]}")


def attrs(d):
    def value(v):
        if isinstance(v, bool):
            return {"boolValue": v}
        if isinstance(v, int):
            return {"intValue": str(v)}
        return {"doubleValue": v} if isinstance(v, float) else {"stringValue": v}
    return [{"key": k, "value": value(v)} for k, v in d.items() if v is not None]


def usage(s):
    return {"cpu.seconds": s["cpu_ns"] / 1e9, "cpu.wait_seconds": s["runq_ns"] / 1e9, "disk.wait_seconds": s["disk_wait_ns"] / 1e9,
            "network.received_bytes": s["rx"], "network.sent_bytes": s["tx"],
            "disk.read_bytes": s.get("disk_read"), "disk.written_bytes": s.get("disk_written")}


def memory(x, key="mem_peak"):  # missing in older reports
    return {"memory.peak_bytes": x.get(key)}


def load(path):
    rep = json.loads(path.read_text())
    rec, procs = rep["recording"], rep["recording"]["procs"]
    started = datetime.datetime.fromisoformat(rec["started_at"]).timestamp()
    t0 = int(started * 1e6) * 1000
    ns = lambda ms: str(t0 + int(ms * 1e6))
    job_id = rep["job_id"] or "local-" + datetime.datetime.fromtimestamp(started).strftime("%Y%m%d-%H%M%S")
    job_name = rep["job_name"] or job_id
    trace = hashlib.md5(f"ci-profiler/{job_id}".encode()).hexdigest()
    span_id = lambda name: hashlib.md5(f"{job_id}/{name}".encode()).hexdigest()[:16]

    run = rep.get("run") or {}  # missing in older reports and local tests
    run.setdefault("platform", "github")  # so are older ones without it
    local = "id" not in run
    # OpenTelemetry's names for these. On every span, so that any search can use them.
    context = {"job.id": job_id, "vcs.repository.name": run.get("repository"), "vcs.ref.head.name": run.get("branch"),
               "vcs.ref.head.revision": run.get("commit"), "cicd.pipeline.name": run.get("workflow"),
               "cicd.pipeline.run.id": run.get("id"), "cicd.pipeline.run.attempt": run.get("attempt"), "cicd.pipeline.run.url": run.get("url")}

    # One OTLP "service" per step, because Grafana colours spans by service.
    services = {}

    def span(service, name, key, parent, start, end, extra, error=False):
        services.setdefault(service, []).append({
            "traceId": trace, "spanId": span_id(key), "parentSpanId": parent and span_id(parent), "name": name, "kind": 1,
            "startTimeUnixNano": ns(start), "endTimeUnixNano": ns(max(end, start + 0.001)), "attributes": attrs(extra),
            "status": {"code": 2} if error else {}})

    span("job", job_name, "job", "", 0, rec["duration_ms"],
         {"job.id": job_id, "cpus": rec["cpus"], "kernel": rec["kernel"], "cpu.attributed_share": float(rep["attributed_cpu_share"])})

    hosts = {}
    for c in rec["conns"] or []:
        hosts.setdefault(c["proc"], set()).add(c["host"])
    step_of_tag, points = {}, {k: [] for k in ("cores", "cpu_wait", "disk_wait", "receive", "memory", "disk_read", "disk_written")}
    for i, s in enumerate(rep["steps"]):
        label = f"{i + 1:02d} {s['name']}"
        span(label, s["name"], f"step{i}", "job", s["start_ms"], s["end_ms"],
             {"step.key": s["key"], "step.match": s["match"], "cpu.avg_cores": float(s["avg_cores"]), **usage(s["stat"]), **memory(s),
              **{"time." + k.removesuffix("_ms"): v / 1000 for k, v in s["time"].items()}})
        totals = {}  # interval → sums over the step's process trees
        for ti in s["tags"]:
            tag = rec["tags"][ti]
            step_of_tag[tag["id"]] = (i, label)
            for n, sl in enumerate(tag["slices"] or []):
                slot = totals.setdefault(int(tag["start_ms"] / rec["slice_ms"]) + n, [0] * 7)
                for k in range(len(sl)):  # fewer in older reports
                    slot[k] += sl[k]
        # Zeros on both sides, so that the graph starts and ends at the axis.
        for n in list(totals):
            totals.setdefault(n - 1, [0] * 7), totals.setdefault(n + 1, [0] * 7)
        labels, width = attrs({"job_id": job_id, "step": label}), rec["slice_ms"] * 1000
        for n, sl in totals.items():
            at = ns((n + 1) * rec["slice_ms"])
            rate = lambda b: b * 1000 / rec["slice_ms"]
            for key, v in zip(points, (sl[0] / width, sl[1] / width, sl[2] / width, rate(sl[3]), sl[4], rate(sl[5]), rate(sl[6]))):
                points[key].append({"timeUnixNano": at, "asDouble": v, "attributes": labels})

    shown = lambda p: p["exec"] and p["end_ms"] - p["start_ms"] >= MIN_SPAN_MS
    hidden = {}
    for i, p in enumerate(procs):
        if p["tag"] not in step_of_tag:
            continue
        up = p["parent"]
        while up >= 0 and not (shown(procs[up]) and procs[up]["tag"] == p["tag"]):
            up = procs[up]["parent"]
        if not shown(p):
            if p["exec"]:
                hidden[up] = hidden.get(up, 0) + 1
    for i, p in enumerate(procs):
        if p["tag"] not in step_of_tag or not shown(p):
            continue
        step, label = step_of_tag[p["tag"]]
        up = p["parent"]
        while up >= 0 and not (shown(procs[up]) and procs[up]["tag"] == p["tag"]):
            up = procs[up]["parent"]
        span(label, p["label"], f"proc{i}", f"proc{up}" if up >= 0 else f"step{step}", p["start_ms"], p["end_ms"],
             {"process.pid": p["pid"], "process.exit_code": p["exit"], **usage(p["stat"]), **memory(p, "tree_mem_peak"), "oom_killed": p.get("oom_killed"), "hidden_short_children": hidden.get(i),
              "network.hosts": ", ".join(sorted(hosts[i])) if i in hosts else None}, error=p["exit"] != 0)

    for n, p in enumerate(rec.get("pulls") or []):
        if p["tag"] not in step_of_tag:
            continue
        step, label = step_of_tag[p["tag"]]
        up = p["proc"]
        while up >= 0 and not (shown(procs[up]) and procs[up]["tag"] == p["tag"]):
            up = procs[up]["parent"]
        span(label, f"pull {p['image']}", f"pull{n}", f"proc{up}" if up >= 0 else f"step{step}", p["start_ms"], p["end_ms"],
             {"container.image.name": p["image"], "image.layers_downloaded": p["layers"], "image.layers_present": p["cached"], "image.layer_bytes": p["size"]}, error=p.get("failed", False))
        if p.get("found_ms"):
            got = max(p["found_ms"], p.get("downloaded_ms", 0))
            for part, start, end in (("find layers", p["start_ms"], p["found_ms"]), ("download", p["found_ms"], got), ("unpack the rest", got, p["end_ms"])):
                span(label, part, f"pull{n}/{part}", f"pull{n}", start, end, {})

    post(TEMPO, {"resourceSpans": [{"resource": {"attributes": attrs({"service.name": k, **context})},
                                   "scopeSpans": [{"scope": {"name": "ci-profiler"}, "spans": v}]} for k, v in services.items()]})
    # Constant series that link the job to its trace and time range.
    first, last = int(started * 1000) - 1000, int(started * 1000 + rec["duration_ms"]) + 1000
    info = [{"timeUnixNano": ns(ms), "asDouble": 1, "attributes": attrs({"job_id": job_id, "job_name": job_name, "trace_id": trace,
                                                                                "from_ms": str(first), "to_ms": str(last), "slice_ms": str(int(rec["slice_ms"])),
                                                                                **{k: run.get(v, "") for k, v in RUN_LABELS.items()}})}
            for ms in range(0, int(rec["duration_ms"]), 500)]
    # Totals per run, one sample each at the end of the job. Without a job ID, so that the
    # series stay few and can be compared over time. Local tests belong to no workflow.
    totals = {k: [] for k in ("ci_job_duration_seconds", "ci_step_duration_seconds", "ci_step_cpu_seconds", "ci_step_received_bytes", "ci_step_time_seconds",
                              "ci_step_peak_memory_bytes", "ci_job_peak_memory_bytes", "ci_job_total_memory_bytes", "ci_step_disk_read_bytes", "ci_step_disk_written_bytes")}
    machine, disk = rec.get("memory") or {}, rec.get("disk") or {}
    if not local:
        group = {"platform": run["platform"], "repository": run["repository"], "workflow": run["workflow"], "job_name": job_name}

        def total(name, value, **labels):
            totals[name].append({"timeUnixNano": ns(rec["duration_ms"]), "asDouble": value, "attributes": attrs({**group, **labels})})

        total("ci_job_duration_seconds", rec["duration_ms"] / 1000)
        if machine:
            total("ci_job_peak_memory_bytes", machine["peak"])
            total("ci_job_total_memory_bytes", machine["total"])
        seen = {}
        for s in rep["steps"]:
            seen[s["name"]] = n = seen.get(s["name"], 0) + 1
            name = s["name"] if n == 1 else f"{s['name']} ({n})"
            total("ci_step_duration_seconds", (s["end_ms"] - s["start_ms"]) / 1000, step=name)
            total("ci_step_cpu_seconds", s["stat"]["cpu_ns"] / 1e9, step=name)
            total("ci_step_received_bytes", s["stat"]["rx"], step=name)
            if machine:
                total("ci_step_peak_memory_bytes", s["mem_peak"], step=name)
            if disk:
                total("ci_step_disk_read_bytes", s["stat"]["disk_read"], step=name)
                total("ci_step_disk_written_bytes", s["stat"]["disk_written"], step=name)
            for k, v in s["time"].items():
                total("ci_step_time_seconds", v / 1000, step=name, activity=k.removesuffix("_ms"))
    # The same per job of a run, to list runs and compare the jobs in one.
    per_job = {}
    if not local:
        labels = attrs({**{k: run.get(v, "") for k, v in RUN_LABELS.items()}, "run": f"{run['id']}/{run['attempt']}", "job_id": job_id, "job_name": job_name,
                        "from_ms": str(first), "to_ms": str(last)})
        for name, value in {"start_seconds": started, "end_seconds": started + rec["duration_ms"] / 1000,
                            "cpu_seconds": sum(s["stat"]["cpu_ns"] for s in rep["steps"]) / 1e9, "received_bytes": sum(s["stat"]["rx"] for s in rep["steps"]),
                            **({"peak_memory_bytes": machine["peak"]} if machine else {})}.items():
            per_job["ci_run_job_" + name] = [{"timeUnixNano": ns(rec["duration_ms"]), "asDouble": value, "attributes": labels}]
        # And per step, to compare a run with earlier ones.
        for total_name, name in (("ci_step_duration_seconds", "ci_run_step_duration_seconds"), ("ci_step_received_bytes", "ci_run_step_received_bytes")):
            per_job[name] = [{**p, "attributes": p["attributes"] + attrs({"run": f"{run['id']}/{run['attempt']}"})} for p in totals[total_name]]
    used = [{"timeUnixNano": ns(ms), "asDouble": b, "attributes": attrs({"job_id": job_id})} for ms, b in machine.get("samples", [])]
    disks = {"ci_machine_disk_read_bytes_per_second": [], "ci_machine_disk_write_bytes_per_second": []}
    for ms, *amounts in (disk.get("samples") or []):
        for l, b in zip(disks.values(), amounts):
            l.append({"timeUnixNano": ns(ms), "asDouble": b * 1000 / rec["slice_ms"], "attributes": attrs({"job_id": job_id})})
    metric = lambda name, pts: {"name": name, "gauge": {"dataPoints": sorted(pts, key=lambda p: int(p["timeUnixNano"]))}}
    post(PROM, {"resourceMetrics": [{"resource": {"attributes": attrs({"service.name": "ci-profiler"})}, "scopeMetrics": [{
        "scope": {"name": "ci-profiler"}, "metrics": [
            metric("ci_job_info", info), metric("ci_step_cpu_cores", points["cores"]), metric("ci_step_cpu_waiting_threads", points["cpu_wait"]),
            metric("ci_step_disk_waiting_threads", points["disk_wait"]), metric("ci_step_receive_bytes_per_second", points["receive"]),
            *([metric("ci_step_memory_bytes", points["memory"]), metric("ci_machine_memory_bytes", used)] if machine else []),
            *([metric("ci_step_disk_read_bytes_per_second", points["disk_read"]), metric("ci_step_disk_write_bytes_per_second", points["disk_written"]),
               *(metric(k, v) for k, v in disks.items() if v)] if disk else []),
            *(metric(k, v) for k, v in {**totals, **per_job}.items() if v)]}]}]})
    q = urllib.parse.urlencode({"var-job": job_id, "from": first, "to": last})
    print(f"{job_name}: {sum(map(len, services.values()))} spans, {sum(map(len, points.values()))} samples\n  {GRAFANA}/d/ci-job?{q}")


def wait_ready(url):
    for _ in range(60):
        try:
            return urllib.request.urlopen(url, timeout=2).close()
        except OSError:  # also HTTP errors: Tempo answers 503 while starting
            time.sleep(1)
    sys.exit(f"{url} isn't ready. Is the stack running? (make viz)")


files = []
for a in map(pathlib.Path, sys.argv[1:]):
    files += sorted(a.rglob("report.json")) if a.is_dir() else [a]
if not files:
    sys.exit("usage: load.py FILE_OR_DIRECTORY... (no report.json found)")
wait_ready("http://localhost:3200/ready")
wait_ready("http://localhost:9090/-/ready")
for f in files:
    load(f)
