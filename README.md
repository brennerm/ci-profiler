# CI profiler

A GitHub Action that shows which commands use the time, CPU and network of each step in a job. It records processes with eBPF, so nothing in your steps has to change.

**Status: proof of concept.** There is no release yet.

## Usage

Add it as the first step of a job:

```yaml
permissions:
  contents: read
  actions: read # only needed in private repositories, for step names
steps:
  - uses: brennerm/ci-profiler@main
  - uses: actions/checkout@v7
  - run: npm ci
```

The job summary then shows time per step, the longest commands, downloads by command and host, and a timeline. The full data is in the `ci-profile-<job id>` artifact. If the profiler fails, it prints a warning and your job carries on.

## Limits

- Linux VMs only (x86-64 and ARM64): GitHub-hosted `ubuntu-*`, but not `ubuntu-slim`, and not jobs with `container:`.
- Nothing before the profiler's own step is recorded.
- Docker containers and image builds are started by the Docker daemon, so they show as "not matched" instead of under their step.
- Downloads cover TCP only, not HTTP/3.
- "Busy", "Network" and so on are estimates: each 100 ms of a step gets one label.

## What it collects

The agent runs as root, because loading eBPF requires it. Artifacts of public repositories are public, so the report leaves out raw arguments and environment variables:

- **Commands:** a known tool with its subcommand (`npm ci`), or the program's name, plus the script's file name for interpreters (`node install.js`).
- **Environment of your processes:** only `GITHUB_ACTION`, to match them to steps.
- **Workflow run:** repository, workflow, run ID, attempt, event, branch and commit.
- **Network:** host names, ports and byte counts. No URLs or contents.

Nothing is sent anywhere except to the job's own summary and artifact.

## Viewing profiles in Grafana

This starts Grafana, Tempo and Prometheus in Docker, and loads reports you downloaded. Each job becomes a trace of its steps and processes, with graphs of CPU, downloads and waiting.

```sh
make viz
gh run download <run id> -p 'ci-profile-*' -D reports
make viz-load REPORTS=reports   # prints a link per job
make viz-stop                   # keeps the data
```

Everything listens on localhost only. To open Grafana to your local network, without a login, put `GRAFANA_BIND=0.0.0.0` in `viz/.env` and run `make viz` again. Reports must be less than 30 days old, and processes shorter than 5 ms are left out of the traces.

## Development

Everything runs in a container, so you only need Docker, `make` and a kernel with `/sys/kernel/btf/vmlinux`.

```sh
make image      # toolchain, once
make test       # unit tests, then known workloads on your real kernel
make overhead   # workloads with and without the agent
make action     # bundles action/ into dist/, which is committed
```

`make test` and `make overhead` start a privileged container and load eBPF programs into your running kernel. They are removed when the agent exits.

The kernel code is in `bpf/`. The rest of the agent is Go: `internal/collect` records, `internal/detect` names commands, `internal/steps` matches processes to steps, and `internal/report` writes the output.

To release, run the Release workflow with a version such as `v0.1.0`. It pins the agents' checksums in `action/release.json` and tags that commit.
