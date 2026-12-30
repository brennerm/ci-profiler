# Self-hosted runners

On your own Linux machines, the agent can run as a service next to the runner. It notices every job by itself, so **workflows don't change**, and it also sees the steps before and after yours, such as checkout.

```mermaid
flowchart LR
    subgraph machine["Your machine"]
        r1["Runner 1"] --> j1["Job"]
        r2["Runner 2"] --> j2["Job"]
        j1 -.->|"eBPF events"| agent["Agent<br/>(systemd service)"]
        j2 -.->|"eBPF events"| agent
        agent -->|"one directory per job"| out[("Files")]
    end
    agent --> otel["OpenTelemetry backend"]
    api["GitHub API"] -->|"step names"| agent
```

Download the package for your distribution and architecture from the [releases](https://github.com/brennerm/ci-profiler/releases) and install it:

```sh
sudo apt install ./ci-profiler-linux-amd64.deb # Debian, Ubuntu
sudo dnf install ./ci-profiler-linux-amd64.rpm # Fedora, RHEL
```

To check the download first, get `SHA256SUMS` from the same release and run `sha256sum -c --ignore-missing SHA256SUMS` next to it.

Then choose at least one [output](outputs.md) in `/etc/ci-profiler/env`, such as files. None is on by default, and nothing is recorded without one:

```sh
CI_PROFILER_OUT=/var/lib/ci-profiler
```

Start the service:

```sh
sudo systemctl enable --now ci-profiler
```

- After changes to `/etc/ci-profiler/env`, run `sudo systemctl restart ci-profiler`.
- To upgrade, install the newer package. It keeps your settings and restarts the service if it runs. Jobs that run at that moment are lost.
- For another sampling interval, run `sudo systemctl edit ci-profiler` and add `[Service]`, `ExecStart=` and `ExecStart=ci-profiler daemon -interval 20ms`, each on its own line.
- `journalctl -u ci-profiler` shows the agent's log. `CI_PROFILER_LOG_LEVEL` in `/etc/ci-profiler/env` sets the least important messages in it: `debug`, `info` (default), `warn` or `error`. `CI_PROFILER_LOG_JSON=true` logs one JSON object per line. The flags `-log-level` and `-log-json` do the same, and win.
- Several runners on one machine are kept apart.
- Step names come from GitHub's API. Private repositories need a token that may read Actions, as `GITHUB_TOKEN` in `/etc/ci-profiler/env`.
- Jobs that already ran when the agent started are skipped.
- Nothing appears on GitHub itself, because the agent is not part of the workflow.

### Without a package

Download the agent for your architecture from the releases to `/usr/local/bin/ci-profiler`, make it executable, and install [`selfhosted/ci-profiler.service`](../selfhosted/ci-profiler.service) in `/etc/systemd/system`. Then choose at least one output in `/etc/ci-profiler/env`, such as `CI_PROFILER_OUT=/var/lib/ci-profiler`.

Before you switch to a package, delete both files, because they take precedence over the package's.

## GitLab Runner

The same service recognises jobs of GitLab Runner's Docker executor, without any setting or token. Instead of steps, reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts`, and one entry per service container.

- The agent must run on the machine that runs the containers, which isn't always the one with GitLab Runner.
- Reports appear 10 seconds after a job's last container ends. If an autoscaler deletes the machine before that, they are lost.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Images that the runner pulls for a job aren't in its report.
- For the Kubernetes executor, use the [DaemonSet](kubernetes.md#gitlab-runner-in-kubernetes). Other executors, such as shell, and runners with `pid_mode = "host"` aren't supported.
