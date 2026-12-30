# Kubernetes

For runners in pods, such as those of Actions Runner Controller (ARC) in its default mode, a DaemonSet runs one agent per node. It works like the [systemd service](self-hosted.md): it recognises jobs by their processes, without asking Kubernetes, so neither workflows nor runner pods change.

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

Install the [Helm chart](../kubernetes/chart) with the version of a [release](https://github.com/brennerm/ci-profiler/releases), without the `v`. The same installation covers GitHub Actions, ARC and GitLab Runner:

```sh
kubectl create namespace ci-profiler
kubectl label namespace ci-profiler pod-security.kubernetes.io/enforce=privileged
# Only for private repositories on GitHub: a token that may read Actions.
kubectl -n ci-profiler create secret generic ci-profiler --from-literal=token="$(cat path/to/token)"
# Writes reports to the node. For OpenTelemetry instead, see outputs.md.
helm upgrade --install ci-profiler oci://ghcr.io/brennerm/charts/ci-profiler --version <version> -n ci-profiler \
  --set env.CI_PROFILER_OUT=/var/lib/ci-profiler
```

No output is on by default. Without one, the agent only logs a warning and doesn't record. Instead of `--set`, you can use a file with your own values:

```yaml
env: # the agent's variables, see outputs.md
  OTEL_EXPORTER_OTLP_ENDPOINT: http://collector.monitoring:4318
nodeSelector: # runner nodes only
  example.com/pool: runners
```

- [`values.yaml`](../kubernetes/chart/values.yaml) has all settings. Tokens belong in the secret, which has the same name as the Helm release.
- After changing the secret, run `kubectl -n ci-profiler rollout restart ds/ci-profiler`. Changed values don't need that.
- `CI_PROFILER_LOG_LEVEL` in `env` sets the least important messages in the agent's log: `debug`, `info` (default), `warn` or `error`. `CI_PROFILER_LOG_JSON: "true"` logs one JSON object per line.
- It tolerates all taints by default, so it also runs on nodes that are reserved for runners.
- [Files](outputs.md#files) stay on the node that ran the job.
- Nodes must be real or virtual machines. In kind, or k3s in a container, the agent can't look up the process IDs that eBPF reports.
- Tested with ARC 0.15.1 in its default mode. Its `dind` mode is untested.
- Jobs that run while the agent starts or is updated are lost, also on new nodes.
- What a job fetches from a service in the cluster counts as a download, under the service's name.
- Steps that ARC runs in separate pods (`containerMode: kubernetes`) aren't recorded, because they don't descend from the runner.

## Without Helm

The [manifest](../kubernetes/ci-profiler.yaml) has the same DaemonSet, and creates the namespace too:

```sh
kubectl apply -f https://raw.githubusercontent.com/brennerm/ci-profiler/v<version>/kubernetes/ci-profiler.yaml
# Writes reports to the node. For OpenTelemetry instead, see outputs.md.
kubectl -n ci-profiler create configmap ci-profiler --from-literal=CI_PROFILER_OUT=/var/lib/ci-profiler
kubectl -n ci-profiler rollout restart ds/ci-profiler   # reads the ConfigMap, and the secret if there is one
```

To switch to Helm later, first run `kubectl -n ci-profiler delete ds/ci-profiler configmap/ci-profiler`. Reports and the secret stay.

## GitLab Runner in Kubernetes

The same DaemonSet recognises the pods of GitLab Runner's [Kubernetes executor](https://docs.gitlab.com/runner/executors/kubernetes/), without any setting or token. Reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts_on_success`, and one entry per service container.

- The agent must run on the nodes with the job pods, not only on the one with GitLab Runner.
- Reports appear right after a job's last stage. If its pod is killed before that, they appear 10 seconds later.
- Pulling images and waiting for the pod aren't in the report. It starts with the pod's containers.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Jobs with the feature flag `FF_USE_LEGACY_KUBERNETES_EXECUTION_STRATEGY`, PowerShell or Windows aren't supported.
