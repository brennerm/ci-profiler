#!/bin/bash
# helm.sh ARGUMENTS: runs Helm for the k3s VM's cluster. Paths are relative to this directory.
set -euo pipefail
cd "$(dirname "$0")"
umask 077
config=$(mktemp)
trap 'rm -f "$config"' EXIT
./ssh.sh 'sudo cat /etc/rancher/k3s/k3s.yaml' >"$config"
docker run --rm --network host -u "$(id -u)" -e HOME=/tmp -e KUBECONFIG=/config -v "$config:/config:ro" -v "$PWD:/apps:ro" -w /apps alpine/helm:3 "$@"
