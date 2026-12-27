# CI profiler

A GitHub Action that shows which commands use the time, CPU, memory, disk and network of each step in a job. It records processes with eBPF, so nothing in your steps has to change.

**Status: proof of concept.** There is no release yet.

## Deployment

The same agent can be deployed in four ways:

| | Runs on | Records | Workflow changes | Report goes to |
|---|---|---|---|---|
| [GitHub Action](#github-action) | GitHub-hosted Linux VMs | the job it is added to | one step per job | job summary, artifact, OpenTelemetry |
| [GitLab service container](#gitlabcom) | GitLab.com's Linux runners | the job it is added to | one line per job, or a few | artifact |
| [systemd service](#self-hosted-runners) | your own Linux machines | all jobs of all runners on the machine, also [GitLab's](#gitlab-runner) | none | files on the machine, OpenTelemetry |
| [Kubernetes DaemonSet](#kubernetes) | nodes with runner pods, also [GitLab Runner's](#gitlab-runner-in-kubernetes) | all jobs of all runner pods on the node | none | files on the node, OpenTelemetry |

You choose which of these [outputs](#outputs) to use.

All of them need root (a privileged container on Kubernetes), because the agent loads eBPF programs into the kernel.

### Supported kernels

The architecture and `uname -r` decide whether the agent runs, not the distribution:

| Linux | Tested with | x86-64 | ARM64 |
|---|---|---|---|
| older than 5.15 | – | no | no |
| 5.15 | Ubuntu 22.04 | **yes** | no |
| 6.1 | Debian 12 | **yes** | no |
| 6.8 | Ubuntu 24.04 | **yes** | **yes** |
| 6.12 | Debian 13 | **yes** | **yes** |
| 7.0 | Ubuntu 26.04 | **yes** | not tested |

Versions in between should work if the next older one in the table does. ARM64 kernels before about 6.4 can't run some of the agent's eBPF programs, so it doesn't start there. The kernel also needs type information in `/sys/kernel/btf/vmlinux`, which these distributions include.

## GitHub Action

```mermaid
flowchart LR
    subgraph vm["GitHub-hosted VM"]
        main["Profiler step"] -->|"starts with sudo"| agent["Agent"]
        steps["Your steps"] -.->|"eBPF events"| agent
        agent -->|"recording"| post["Profiler's post step"]
    end
    api["GitHub API"] -->|"step names"| post
    post --> summary["Job summary"]
    post -.->|"if turned on"| artifact["Artifact ci-profile-JOB_ID"]
    post -.->|"if turned on"| otel["OpenTelemetry backend"]
```

Add it as the first step of a job:

```yaml
permissions:
  contents: read
  actions: read # only needed in private repositories, for step names
steps:
  - uses: brennerm/ci-profiler@<version>
  - uses: actions/checkout@v7
  - run: npm ci
```

Take the version from the [releases](https://github.com/brennerm/ci-profiler/releases), such as `v1.0.0-beta.1`. To use an agent you built yourself, pass its path as `agent-path`.

The job summary then shows time and peak memory per step, the longest commands, downloads by command and host, and a timeline of steps, commands and image pulls with their download sizes and failures. With `artifact: true`, the full data is also uploaded as the artifact `ci-profile-<job id>`. There are [other outputs](#outputs) too. If the profiler fails, it prints a warning and your job carries on.

Values are sampled every 100 ms. Totals don't depend on that, but for finer graphs of short steps you can set `sample-interval` between `10ms` and `10s`:

```yaml
  - uses: brennerm/ci-profiler@<version>
    with: { sample-interval: 20ms }
```

During a parallel compile on a 16-core machine, the agent used about 2% of one core at 100 ms and 11% at 10 ms. Longer intervals than 100 ms saved little. `test/overhead.py` compares them on your machine.

### Containers

Work in containers counts for the step that started them: `docker run`, `docker exec`, Compose, Docker actions and the `RUN` lines of image builds. The profiler follows the IDs that Docker hands out, and leaves out what it can't match with certainty.

Image pulls by a Docker service on the same machine are listed with the step that waited for them: how long it took to find, download and unpack the layers, how many were already there, and how much was downloaded. Base images of builds only count as downloads.

## GitLab.com

On GitLab.com's hosted Linux runners, the agent runs as a [service](https://docs.gitlab.com/ci/services/) next to the job. It sees the whole job from the start, including the checkout:

```yaml
include:
  - remote: https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/gitlab/ci-profiler.yml

build:
  extends: .ci-profiler
  script:
    - npm ci
```

The report is in the job's artifacts, in `ci-profile/`.

- If a job has its own `services`, `after_script` or `artifacts: paths`, they replace those of [the template](gitlab/ci-profiler.yml). Copy its lines there, with the service first and `finish` last.
- Later stages, such as the upload of artifacts, aren't in the report, because it is one of them.
- There is no report if the job runs into its timeout, because GitLab then skips `after_script`.
- It also works on your own runners with the Docker executor and `privileged = true`. Memory needs Linux 6.7 or later there.
- If the agent can't start, for example without `privileged`, the job still runs, but GitLab first waits for it, for up to 30 seconds.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.

## Self-hosted runners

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

Download the agent for your architecture from the [releases](https://github.com/brennerm/ci-profiler/releases) to `/usr/local/bin/ci-profiler`, make it executable, and install [`selfhosted/ci-profiler.service`](selfhosted/ci-profiler.service). Then choose at least one [output](#outputs) in `/etc/ci-profiler/env`, such as files:

```sh
CI_PROFILER_OUT=/var/lib/ci-profiler
```

- For another sampling interval, add `-interval 20ms` to `ExecStart` in the service.
- Several runners on one machine are kept apart.
- Step names come from GitHub's API. Private repositories need `-token-file` with a token that may read Actions.
- Jobs that already ran when the agent started are skipped.
- Nothing appears on GitHub itself, because the agent is not part of the workflow.

`selfhosted/vm` has a throwaway VM with a runner for testing. Jobs in it reach the internet, but not your machine or local network. It needs Docker and `/dev/kvm`:

```sh
make vm                       # boots it
make vm-runner REPO=you/repo  # installs the agent and registers a runner
make vm-watch                 # loads each finished job into Grafana (make viz)
make vm-remove REPO=you/repo  # takes the runner off GitHub and deletes the VM
```

Don't attach a self-hosted runner to a public repository permanently: pull requests can run code on it.

### GitLab Runner

The same service recognises jobs of GitLab Runner's Docker executor, without any setting or token. Instead of steps, reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts`, and one entry per service container.

- The agent must run on the machine that runs the containers, which isn't always the one with GitLab Runner.
- Reports appear 10 seconds after a job's last container ends. If an autoscaler deletes the machine before that, they are lost.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Images that the runner pulls for a job aren't in its report.
- For the Kubernetes executor, use the [DaemonSet](#gitlab-runner-in-kubernetes). Other executors, such as shell, and runners with `pid_mode = "host"` aren't supported.

## Kubernetes

For runners in pods, such as those of Actions Runner Controller (ARC) in its default mode, a DaemonSet runs one agent per node. It works like the service above: it recognises jobs by their processes, without asking Kubernetes, so neither workflows nor runner pods change.

```mermaid
flowchart LR
    subgraph node["Each Linux node"]
        p1["Runner pod 1"] -.->|"eBPF events"| agent["Agent pod<br/>(privileged, hostPID)"]
        p2["Runner pod 2"] -.->|"eBPF events"| agent
        agent -->|"one directory per job"| out[("Files<br/>(hostPath)")]
    end
    agent --> otel["OpenTelemetry backend"]
    secret["Secret ci-profiler<br/>(optional token)"] --> agent
    api["GitHub API"] -->|"step names"| agent
```

Deploy a [release](https://github.com/brennerm/ci-profiler/releases). Its [manifest](kubernetes/ci-profiler.yaml) names the image of the same version, for x86-64 and ARM64:

```sh
kubectl apply -f https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/kubernetes/ci-profiler.yaml
# Writes reports to the node. For OpenTelemetry instead, see "Outputs" below.
kubectl -n ci-profiler create configmap ci-profiler --from-literal=CI_PROFILER_OUT=/var/lib/ci-profiler
# Only for private repositories: a token that may read Actions.
kubectl -n ci-profiler create secret generic ci-profiler --from-literal=token="$(cat path/to/token)"
kubectl -n ci-profiler rollout restart ds/ci-profiler   # reads both
```

- The manifest creates the namespace `ci-profiler`, which allows privileged pods, and tolerates all taints. Add a `nodeSelector` to run it on runner nodes only.
- [Files](#files) stay on the node that ran the job.
- Nodes must be real or virtual machines. In kind, or k3s in a container, the agent can't look up the process IDs that eBPF reports.
- Tested with ARC 0.15.1 in its default mode. Its `dind` mode is untested.
- Jobs that run while the agent starts or is updated are lost, also on new nodes.
- What a job fetches from a service in the cluster counts as a download, under the service's name.
- Steps that ARC runs in separate pods (`containerMode: kubernetes`) aren't recorded, because they don't descend from the runner.

### GitLab Runner in Kubernetes

The same DaemonSet recognises the pods of GitLab Runner's [Kubernetes executor](https://docs.gitlab.com/runner/executors/kubernetes/), without any setting or token. Reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts_on_success`, and one entry per service container.

- The agent must run on the nodes with the job pods, not only on the one with GitLab Runner.
- Reports appear right after a job's last stage. If its pod is killed before that, they appear 10 seconds later.
- Pulling images and waiting for the pod aren't in the report. It starts with the pod's containers.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Jobs with the feature flag `FF_USE_LEGACY_KUBERNETES_EXECUTION_STRATEGY`, PowerShell or Windows aren't supported.
- Tested with GitLab Runner 19.7.

### Try it

To try it on k3s in a throwaway VM, which needs Docker and `/dev/kvm`:

```sh
make k3s         # boots the VM, installs k3s and deploys the agent
make k3s-test    # the same, then profiles test jobs in pods, also with a real GitLab Runner
kubernetes/ssh.sh sudo k3s kubectl get pods -A
make k3s-remove  # deletes the VM
```

To test with real GitHub jobs, install ARC in that VM. The cluster then holds the token of your `gh` command, so remove ARC when you are done:

```sh
kubernetes/arc.sh you/repo   # runners for "runs-on: ci-profiler-arc"
# For the workflow on this repository's arc-test branch, once it has run:
python3 test/arc.py you/repo RUN_ID kubernetes/ssh.sh sudo k3s kubectl
kubernetes/arc.sh --remove   # takes them off GitHub, and deletes ARC and the token
```

## Outputs

A finished profile only goes where you configure it. Outputs don't depend on each other: use one or several, and if one fails, the others still work. Without any, the agent doesn't record.

| Output | GitHub Action | Service and DaemonSet |
|---|---|---|
| Job summary | `summary`, on by default | – |
| Artifact with the full report | `artifact: true` | – |
| Files, one directory per job | – | `CI_PROFILER_OUT=/var/lib/ci-profiler` |
| [OpenTelemetry](#opentelemetry) | `otlp-endpoint` | `OTEL_EXPORTER_OTLP_ENDPOINT` |

The service reads these variables from `/etc/ci-profiler/env`, one `NAME=value` per line. For the DaemonSet, they are in the ConfigMap `ci-profiler`, except those for OpenTelemetry.

### Files

Each job gets a directory with `report.json` and `summary.md`. They are deleted after 30 days, and the oldest ones earlier if all together need more than 5 GB. `CI_PROFILER_KEEP_DAYS` and `CI_PROFILER_KEEP_MB` change that, with `0` for no limit. Directories with other files in them are never deleted.

The service can only write to `/var/lib/ci-profiler`. For another place, change `StateDirectory` too.

### OpenTelemetry

The agent can send each finished job to an OpenTelemetry backend or Collector: a trace of its steps and processes, and metrics of what they used. If sending fails, the job carries on, and the log says why.

In the GitHub Action, set the endpoint, and the backend's token if it needs one. The runner must be able to reach it:

```yaml
  - uses: brennerm/ci-profiler@<version>
    with:
      otlp-endpoint: https://collector.example.com:4318
      otlp-headers: ${{ secrets.OTLP_HEADERS }} # such as Authorization=Bearer%20TOKEN
```

The systemd service and the DaemonSet use OpenTelemetry's standard variables:

| Variable | Action input | |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `otlp-endpoint` | base URL: `/v1/traces` and `/v1/metrics` are added |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | `otlp-traces-endpoint` | full URL for traces |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | `otlp-metrics-endpoint` | full URL for metrics |
| `OTEL_EXPORTER_OTLP_HEADERS` | `otlp-headers` | `key=value,key2=value2`, percent-encoded |

If only the traces or only the metrics endpoint is set, only those are sent. For separate headers, there are also `OTEL_EXPORTER_OTLP_TRACES_HEADERS` and `OTEL_EXPORTER_OTLP_METRICS_HEADERS`.

- **systemd:** put them in `/etc/ci-profiler/env`, and make it readable only by root. Then restart the service.
- **Kubernetes:** add `otlp-endpoint` and `otlp-headers` to the secret `ci-profiler`, next to the optional `token`. Then restart the DaemonSet as above.

The agent retries for up to a minute, or 20 seconds if it has to stop. After that, the profile is lost unless another output has the report: then run `agent export -in report.json` with these variables. Trace IDs and timestamps stay the same.

- Only protobuf over HTTP is supported, usually on port 4318. For a backend that only takes gRPC, put a Collector in between.
- Jobs are sent when they end, so timestamps are as old as the job is long. Prometheus needs `out_of_order_time_window` for that, as in [`viz/prometheus.yml`](viz/prometheus.yml).
- Processes shorter than 5 ms are only counted. Several metrics have the job ID as a label, so each job adds new series, which some hosted backends charge for.

## Limits

- Linux VMs only (x86-64 and ARM64): GitHub-hosted `ubuntu-*`, but not `ubuntu-slim`, and not jobs with `container:`.
- Nothing before the profiler's own step is recorded.
- The CPU and disk use of Docker's own services, such as for unpacking images, shows as "not matched".
- What Docker downloads is left out while it pulls or builds for several steps or jobs at once. The report says how much that was.
- Docker's service also fetches a little for itself, such as signature data (tens of kB), which can count for a step that pulls at that moment.
- If something outside the job pulls images through Docker's TCP port or a tool the profiler can't see, its bytes may count for a step that pulls at the same moment. The report warns if a pull's bytes don't fit the size of its layers.
- Commands of image builds are left out if several steps or jobs build with the same builder at the same time, because nobody can tell them apart from outside. The report says so.
- Images built with `DOCKER_BUILDKIT=0`, and containers started through a Docker API over TCP, aren't matched.
- Memory per step is what its processes hold themselves, without files. Pages that forked processes share count more than once. If the whole VM runs out of memory and dies, there is no report.
- Disk reads leave out what was already in memory. Writes count when a program makes them, not when they reach the disk.
- Downloads cover TCP only, not HTTP/3.
- "Busy", "Network" and so on are estimates: each sample of a step gets one label.

## What it collects

The agent runs as root, because loading eBPF requires it. Artifacts of public repositories are public, so the report leaves out raw arguments and environment variables:

- **Commands:** a known tool with its subcommand (`npm ci`), or the program's name, plus the script's file name for interpreters (`node install.js`).
- **Environment of your processes:** only `GITHUB_ACTION`, to match them to steps, or `CI_JOB_ID` on GitLab. Whether there is a `CI_JOB_TOKEN` tells the job's own containers from services; its value isn't kept.
- **Workflow run:** repository, workflow, run ID, attempt, event, branch and commit. On GitLab, the same about the pipeline.
- **Images:** names and tags of pulled images, and their number of layers and size.
- **Network:** host names, ports and byte counts. No URLs or contents.

This data only goes to the [outputs](#outputs) you turn on. By default, that is only the job's own summary.

## Viewing profiles in Grafana

This starts Grafana, Tempo and Prometheus in Docker, and loads reports you downloaded, with the agent from `make build`. The jobs need `artifact: true`. Each job becomes a trace of its steps and processes, with graphs of CPU, memory, disk, downloads and waiting.

```sh
make build                      # once
make viz
gh run download <run id> -p 'ci-profile-*' -D reports
make viz-load REPORTS=reports   # prints a link per job
make viz-stop                   # keeps the data
```

The [overview](http://localhost:3000/d/ci-overview) adds up all projects by workflow, job and step. [Single workflow](http://localhost:3000/d/ci-workflow) shows its runs over time, the jobs of one run next to each other, and which steps took longer than in earlier runs. [Single job](http://localhost:3000/d/ci-job) shows one in detail.

Everything listens on localhost only. To open Grafana to your local network, without a login, put `GRAFANA_BIND=0.0.0.0` in `viz/.env` and run `make viz` again. Reports must be less than 30 days old, and processes shorter than 5 ms are left out of the traces.

## Development

Builds use your machine's Go, clang, LLVM, libbpf headers (`libbpf-dev`) and Node. `Dockerfile.dev` shows what to install. To build in a container instead, add `DOCKER=1`, for example `make build DOCKER=1`. The tests need Docker and a kernel with `/sys/kernel/btf/vmlinux`.

```sh
make image      # container for the tests and DOCKER=1, once
make build      # the agent, into bin/
make test       # unit tests, then known workloads on your real kernel
make overhead   # workloads with and without the agent
make action     # bundles action/ into dist/, which is committed
```

`make test` and `make overhead` start a privileged container and load eBPF programs into your running kernel. They are removed when the agent exits.

The kernel code is in `bpf/`. The rest of the agent is Go: `internal/collect` records, `internal/detect` names commands, `internal/steps` matches processes to steps, `internal/report` writes the output, and `internal/otlp` sends it to OpenTelemetry.

### Commits and releases

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org), and CI checks them: `feat`, `fix`, `perf`, `refactor`, `docs`, `test`, `build`, `ci`, `chore` or `revert`, with an optional scope, such as `fix(viz): …`. A `!` before the colon marks a breaking change.

[semantic-release](https://semantic-release.gitbook.io) derives the version and the release notes from them: `feat` raises the minor version, `fix` and `perf` the patch version, and a breaking change the major version. The Release workflow builds the agents and the container image for x86-64 and ARM64, publishes both, and tags a commit that pins them.

- **Beta:** run the workflow on `main`.
- **Stable:** fast-forward `stable` to `main` and run the workflow on `stable`. Then fast-forward `main` to `stable`, so that the next beta counts from there.

```sh
gh workflow run release.yml --ref main
```

GitHub creates the image's package as private: after the first release, make it public in the package's settings.
