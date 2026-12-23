#!/bin/bash
# arc.sh OWNER/REPO: installs ARC in the k3s VM and registers its runners, for "runs-on: ci-profiler-arc".
# arc.sh --remove: takes them off GitHub and removes ARC and its token.
#
# The cluster gets the token of the gh command, which can do a lot more than
# this needs. So remove ARC when you are done, above all for a public repository.
set -euo pipefail
cd "$(dirname "$0")"
VERSION=0.15.1 CHARTS=oci://ghcr.io/actions/actions-runner-controller-charts
umask 077
config=$(mktemp)
trap 'rm -f "$config"' EXIT
./ssh.sh 'sudo cat /etc/rancher/k3s/k3s.yaml' >"$config"
helm() { docker run --rm --network host -u "$(id -u)" -e HOME=/tmp -e KUBECONFIG=/config -v "$config:/config:ro" alpine/helm:3 "$@"; }
kubectl() { ./ssh.sh "sudo k3s kubectl $*"; }

if [ "$1" = --remove ]; then
	# The controller has to be there until the runners are gone from GitHub.
	helm uninstall ci-profiler-arc -n arc-runners --ignore-not-found --wait
	kubectl -n arc-runners wait --for=delete autoscalingrunnersets.actions.github.com --all --timeout=90s
	helm uninstall arc -n arc-systems --ignore-not-found --wait
	kubectl delete namespace arc-runners arc-systems --ignore-not-found
	exit
fi
helm upgrade --install arc "$CHARTS/gha-runner-scale-set-controller" --version "$VERSION" -n arc-systems --create-namespace --wait --timeout 3m
kubectl "create namespace arc-runners --dry-run=client -o yaml | sudo k3s kubectl apply -f -"
gh auth token | tr -d '\n' | kubectl "-n arc-runners create secret generic github --from-file=github_token=/dev/stdin --dry-run=client -o yaml | sudo k3s kubectl apply --server-side -f -"
helm upgrade --install ci-profiler-arc "$CHARTS/gha-runner-scale-set" --version "$VERSION" -n arc-runners \
	--set githubConfigUrl="https://github.com/$1" --set githubConfigSecret=github --set minRunners=0 --set maxRunners=2
