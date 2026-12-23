# CI profiler

A GitHub Action that shows which commands use the time, CPU, memory, disk and network of each step in a job. It records processes with eBPF, so nothing in your steps has to change.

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

The job summary then shows time and peak memory per step, the longest commands, downloads by command and host, and a timeline. The full data is in the `ci-profile-<job id>` artifact. If the profiler fails, it prints a warning and your job carries on.

Values are sampled every 100 ms. Totals don't depend on that, but for finer graphs of short steps you can set `sample-interval` between `10ms` and `10s`:

```yaml
  - uses: brennerm/ci-profiler@main
    with: { sample-interval: 20ms }
```

During a parallel compile on a 16-core machine, the agent used about 2% of one core at 100 ms and 11% at 10 ms. Longer intervals than 100 ms saved little. `test/overhead.py` compares them on your machine.

### Containers

Work in containers counts for the step that started them: `docker run`, `docker exec`, Compose, Docker actions and the `RUN` lines of image builds. The profiler follows the IDs that Docker hands out, and leaves out what it can't match with certainty.

Image pulls by a Docker service on the same machine are listed with the step that waited for them: how long it took to find, download and unpack the layers, how many were already there, and how much was downloaded. Base images of builds only count as downloads.

## Self-hosted runners

On your own Linux machines, the agent can run as a service next to the runner. It notices every job by itself, so **workflows don't change**, and it also sees the steps before and after yours, such as checkout.

Copy the agent to `/usr/local/bin/ci-profiler` and install [`selfhosted/ci-profiler.service`](selfhosted/ci-profiler.service). Each job then gets a directory in `/var/lib/ci-profiler` with `report.json` and `summary.md`. Old reports are not deleted.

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
- Memory per step and command needs Linux 6.2 or newer. On older kernels, only the machine's memory is shown.
- Disk reads leave out what was already in memory. Writes count when a program makes them, not when they reach the disk.
- Downloads cover TCP only, not HTTP/3.
- "Busy", "Network" and so on are estimates: each sample of a step gets one label.

## What it collects

The agent runs as root, because loading eBPF requires it. Artifacts of public repositories are public, so the report leaves out raw arguments and environment variables:

- **Commands:** a known tool with its subcommand (`npm ci`), or the program's name, plus the script's file name for interpreters (`node install.js`).
- **Environment of your processes:** only `GITHUB_ACTION`, to match them to steps.
- **Workflow run:** repository, workflow, run ID, attempt, event, branch and commit.
- **Images:** names and tags of pulled images, and their number of layers and size.
- **Network:** host names, ports and byte counts. No URLs or contents.

Nothing is sent anywhere except to the job's own summary and artifact.

## Viewing profiles in Grafana

This starts Grafana, Tempo and Prometheus in Docker, and loads reports you downloaded. Each job becomes a trace of its steps and processes, with graphs of CPU, memory, disk, downloads and waiting.

```sh
make viz
gh run download <run id> -p 'ci-profile-*' -D reports
make viz-load REPORTS=reports   # prints a link per job
make viz-stop                   # keeps the data
```

The [overview](http://localhost:3000/d/ci-overview) adds up all projects by workflow, job and step. [Single workflow](http://localhost:3000/d/ci-workflow) shows its runs over time, the jobs of one run next to each other, and which steps took longer than in earlier runs. [Single job](http://localhost:3000/d/ci-job) shows one in detail.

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
