"""As much of GitLab as a real GitLab Runner needs to run jobs. As a program, it
listens on port 80 and offers the jobs of its argument, a JSON list. GET /
then says how they ended."""
import gzip, http.server, json, sys, threading, zlib

SECRET = "hunter2-do-not-leak"


def job(n, script, after, services=[], variables=[]):
    var = lambda key, value, public=True: {"key": key, "value": value, "public": public, "masked": not public}
    return {
        "id": n, "token": f"token-{n}", "allow_git_fetch": True,
        "job_info": {"id": n, "name": f"job {n}", "stage": "test", "project_id": 1, "project_name": "p"},
        "git_info": {"repo_url": "http://127.0.0.1/g/p.git", "ref": "main", "sha": "a" * 40, "before_sha": "0" * 40, "ref_type": "branch"},
        "runner_info": {"timeout": 300},
        # The message is longer than what the kernel part reads at once.
        "variables": [var("CI_COMMIT_MESSAGE", "long " * 1000), var("CI_JOB_ID", str(n)), var("CI_JOB_TOKEN", SECRET, False), var("PASSWORD", SECRET, False),
                      var("CI_JOB_NAME", f"job {n}"), var("CI_JOB_URL", f"https://gitlab.example.com/g/p/-/jobs/{n}"), var("CI_PROJECT_PATH", "g/p"), var("CI_CONFIG_PATH", ".gitlab-ci.yml"), var("CI_PIPELINE_ID", "7"),
                      var("CI_PIPELINE_SOURCE", "push"), var("CI_PIPELINE_URL", "https://gitlab.example.com/g/p/-/pipelines/7"),
                      var("CI_COMMIT_REF_NAME", "main"), var("CI_COMMIT_SHA", "a" * 40), var("GIT_STRATEGY", "none"), *(var(*v) for v in variables)],
        "steps": [{"name": "script", "script": script, "timeout": 300, "when": "on_success"},
                  {"name": "after_script", "script": after, "timeout": 300, "when": "always"}],
        "image": {"name": "alpine"},
        "services": services,
        "artifacts": [{"name": "a", "paths": ["result", "ci-profile/"], "when": "always", "artifact_type": "archive", "artifact_format": "zip"},
                      {"name": "annotations", "paths": ["ci-profile/annotations.json"], "when": "always", "artifact_type": "annotations", "artifact_format": "gzip"}],
        "features": {"trace_sections": True},
    }


todo = []
log, states, artifacts, annotations = {}, {}, {}, {}
sent = []  # to OpenTelemetry


class GitLab(http.server.BaseHTTPRequestHandler):
    def body(self):
        if self.headers.get("Transfer-Encoding") != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length") or 0))
        b = b""
        while size := int(self.rfile.readline(), 16):
            b += self.rfile.read(size)
            self.rfile.readline()
        self.rfile.readline()
        return b

    def answer(self):
        body, code, reply, headers = self.body(), 200, {}, {}
        path = self.path.split("?")[0].removeprefix("/api/v4")
        if path == "/jobs/request":
            code, reply = (201, todo.pop()) if todo else (204, None)
        elif path.endswith("/trace"):
            n = path.split("/")[2]
            log[n] = log.get(n, b"") + body
            code, headers = 202, {"Range": f"0-{len(log[n])}", "Job-Status": "running"}
        elif path.endswith("/artifacts"):
            code = 201
            if "artifact_type=annotations" in self.path:
                annotations[path.split("/")[2]] = zlib.decompressobj(31).decompress(body[body.index(b"\x1f\x8b"):])
            else:
                artifacts[path.split("/")[2]] = body[body.index(b"PK"):]
        elif self.command == "PUT":
            states[path.split("/")[2]] = json.loads(body).get("state")
        elif path.startswith("/otlp"):
            sent.append((path, self.headers["Authorization"], gzip.decompress(body)))
        elif path == "/":
            reply = {"states": states, "log": {n: b.decode() for n, b in log.items()}}
        reply = json.dumps(reply).encode() if reply is not None else b""
        self.send_response(code)
        for k, v in {**headers, "Content-Type": "application/json", "Content-Length": str(len(reply))}.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(reply)

    do_POST = do_PUT = do_PATCH = do_GET = answer

    def log_message(self, *a):
        pass


HASHES = {"md5sum", "sha1sum", "sha256sum", "sha512sum"}


def verify(check, who, raw, n, hash, stages, service=None):
    """Checks the report of job n, whose script runs hash for 2 seconds. Returns its recording and steps."""
    r = json.loads(raw)
    rec, steps = r["recording"], {s["name"]: s for s in r["steps"]}
    labels = {p["label"] for p in rec["procs"]}
    check(f"{who}: stages", [s for s in steps if not s.startswith("service")] == stages and len(steps) == len(r["steps"]), list(steps))
    check(f"{who}: service", [s for s in steps if s.startswith("service")] == [f"service: {service}"] * bool(service))
    check(f"{who}: name and run", (r["job_name"], r["run"]["platform"], r["run"]["repository"], r["run"]["url"]) == (f"job {n}", "gitlab", "g/p", "https://gitlab.example.com/g/p/-/pipelines/7"), r["run"])
    check(f"{who}: only its own processes", labels & HASHES == {hash}, labels)
    script = steps["step_script"]
    # The longest one comes first, which can also be the download.
    top = max(script["commands"], key=lambda c: c["stat"]["cpu_ns"])
    check(f"{who}: commands of the script", top["label"] == hash, [(c["label"], round(c["wall_ms"])) for c in script["commands"]])
    # How long the script's other commands take depends on the machine.
    cpu, wait = (top["stat"][k] / 1e6 for k in ("cpu_ns", "runq_ns"))
    check(f"{who}: CPU time", 1900 < cpu + wait < 2500 and cpu > 600 and script["stat"]["cpu_ns"] >= top["stat"]["cpu_ns"], f"{cpu:.0f} ms, waiting for {wait:.0f} ms")
    after = steps["after_script"]["end_ms"] - steps["after_script"]["start_ms"]
    check(f"{who}: after_script", 300 <= after < 2500 and rec["duration_ms"] < 40000, f"{after:.0f} ms, {rec['duration_ms']:.0f} ms in all")
    late = [p for p in rec["procs"] if not p["start_ms"] <= p["end_ms"] <= rec["duration_ms"] + 50]
    check(f"{who}: nothing from after its end", not late, late)
    check(f"{who}: nothing lost, no secret", not any(rec["lost"].values()) and SECRET not in raw, rec["lost"])
    return rec, steps


def serve(port):
    server = http.server.ThreadingHTTPServer(("0.0.0.0", port), GitLab)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server.server_port


if __name__ == "__main__":
    todo = json.loads(sys.argv[1])
    serve(80)
    threading.Event().wait()
