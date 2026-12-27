#!/bin/bash
# k3s.sh VERSION: installs k3s in its VM if needed, and deploys the agent image to it.
#
# A VM rather than k3s in a container or kind: there, a node's process IDs would
# not be the kernel's, so the agent couldn't look up what eBPF reports.
set -euo pipefail
cd "$(dirname "$0")"
./ssh.sh "bash -seu" <<R
if [ ! -x /usr/local/bin/k3s ]; then
	cd /tmp
	url="https://github.com/k3s-io/k3s/releases/download/${1/+/%2B}"
	curl -sfLO "\$url/k3s"
	curl -sfL "\$url/sha256sum-amd64.txt" | grep ' k3s$' | sha256sum -c -
	sudo install -m755 k3s /usr/local/bin/k3s
fi
sudo tee /etc/systemd/system/k3s.service >/dev/null <<U
[Unit]
Description=k3s
After=network-online.target
Wants=network-online.target
[Service]
Type=notify
ExecStart=/usr/local/bin/k3s server --disable=traefik,servicelb,metrics-server
KillMode=process
Delegate=yes
LimitNOFILE=1048576
TasksMax=infinity
TimeoutStartSec=0
Restart=always
[Install]
WantedBy=multi-user.target
U
sudo systemctl daemon-reload
sudo systemctl enable -q --now k3s
until sudo k3s kubectl get node ci-profiler-k3s >/dev/null 2>&1; do sleep 1; done
sudo k3s kubectl wait --for=condition=Ready node/ci-profiler-k3s --timeout=120s
R
docker save ci-profiler:dev | ./ssh.sh 'sudo k3s ctr images import - >/dev/null'
sed 's|image: .*|image: ci-profiler:dev|' ci-profiler.yaml | ./ssh.sh 'sudo k3s kubectl apply -f -'
./ssh.sh 'sudo k3s kubectl -n ci-profiler create configmap ci-profiler --from-literal=CI_PROFILER_OUT=/var/lib/ci-profiler --dry-run=client -o yaml | sudo k3s kubectl apply -f -'
# The tag stays the same, so Kubernetes doesn't notice a new image.
./ssh.sh 'sudo k3s kubectl -n ci-profiler rollout restart ds/ci-profiler && sudo k3s kubectl -n ci-profiler rollout status ds/ci-profiler --timeout=180s'
