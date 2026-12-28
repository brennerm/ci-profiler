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

Deploy a [release](https://github.com/brennerm/ci-profiler/releases). Its [manifest](../kubernetes/ci-profiler.yaml) names the image of the same version, for x86-64 and ARM64:

```sh
kubectl apply -f https://raw.githubusercontent.com/brennerm/ci-profiler/<version>/kubernetes/ci-profiler.yaml
# Writes reports to the node. For OpenTelemetry instead, see outputs.md.
kubectl -n ci-profiler create configmap ci-profiler --from-literal=CI_PROFILER_OUT=/var/lib/ci-profiler
# Only for private repositories: a token that may read Actions.
kubectl -n ci-profiler create secret generic ci-profiler --from-literal=token="$(cat path/to/token)"
kubectl -n ci-profiler rollout restart ds/ci-profiler   # reads both
```

- The manifest creates the namespace `ci-profiler`, which allows privileged pods, and tolerates all taints. Add a `nodeSelector` to run it on runner nodes only.
- [Files](outputs.md#files) stay on the node that ran the job.
- Nodes must be real or virtual machines. In kind, or k3s in a container, the agent can't look up the process IDs that eBPF reports.
- Tested with ARC 0.15.1 in its default mode. Its `dind` mode is untested.
- Jobs that run while the agent starts or is updated are lost, also on new nodes.
- What a job fetches from a service in the cluster counts as a download, under the service's name.
- Steps that ARC runs in separate pods (`containerMode: kubernetes`) aren't recorded, because they don't descend from the runner.

## GitLab Runner in Kubernetes

The same DaemonSet recognises the pods of GitLab Runner's [Kubernetes executor](https://docs.gitlab.com/runner/executors/kubernetes/), without any setting or token. Reports have the stages of GitLab's job log, such as `get_sources`, `step_script` and `upload_artifacts_on_success`, and one entry per service container.

- The agent must run on the nodes with the job pods, not only on the one with GitLab Runner.
- Reports appear right after a job's last stage. If its pod is killed before that, they appear 10 seconds later.
- Pulling images and waiting for the pod aren't in the report. It starts with the pod's containers.
- With Docker-in-Docker, everything it runs counts for its service container, not for `step_script`.
- Jobs with the feature flag `FF_USE_LEGACY_KUBERNETES_EXECUTION_STRATEGY`, PowerShell or Windows aren't supported.
