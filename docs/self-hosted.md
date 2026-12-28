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

Download the agent for your architecture from the [releases](https://github.com/brennerm/ci-profiler/releases) to `/usr/local/bin/ci-profiler`, make it executable, and install [`selfhosted/ci-profiler.service`](../selfhosted/ci-profiler.service). Then choose at least one [output](outputs.md) in `/etc/ci-profiler/env`, such as files:

```sh
CI_PROFILER_OUT=/var/lib/ci-profiler
```

- For another sampling interval, add `-interval 20ms` to `ExecStart` in the service.
- Several runners on one machine are kept apart.
- Step names come from GitHub's API. Private repositories need `-token-file` with a token that may read Actions.
- Jobs that already ran when the agent started are skipped.
- Nothing appears on GitHub itself, because the agent is not part of the workflow.

Don't attach a self-hosted runner to a public repository permanently: pull requests can run code on it.

## GitLab Runner

The same service recognises jobs of GitLab Runner's Docker executor, without any setting or token. Instead of steps, reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts`, and one entry per service container.

- The agent must run on the machine that runs the containers, which isn't always the one with GitLab Runner.
- Reports appear 10 seconds after a job's last container ends. If an autoscaler deletes the machine before that, they are lost.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Images that the runner pulls for a job aren't in its report.
- For the Kubernetes executor, use the [DaemonSet](kubernetes.md#gitlab-runner-in-kubernetes). Other executors, such as shell, and runners with `pid_mode = "host"` aren't supported.
