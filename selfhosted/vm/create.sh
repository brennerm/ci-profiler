#!/bin/bash
# create.sh IMAGE_DIRECTORY_URL IMAGE: boots the test VM, creating it if needed.
# VM_NAME and VM_PORT (for SSH) make another VM next to it, which shares the image.
# KUBE_PORT also makes its Kubernetes API reachable, only from this machine.
set -euo pipefail
cd "$(dirname "$0")"
NAME=${VM_NAME:-ci-profiler-vm} STATE=.state/${VM_NAME:-}
mkdir -p "$STATE"
if [ ! -f .state/base.img ]; then
	curl -fLo .state/download "$1/$2"
	sum=$(curl -sf "$1/SHA256SUMS" | awk -v f="*$2" '$2 == f {print $1}')
	echo "$sum  .state/download" | sha256sum -c -
	mv .state/download .state/base.img
fi
[ -f "$STATE/base.img" ] || ln .state/base.img "$STATE/base.img"
[ -f "$STATE/key" ] || ssh-keygen -q -t ed25519 -N '' -C "$NAME" -f "$STATE/key"
cat >"$STATE/user-data" <<U
#cloud-config
hostname: $NAME
users:
  - { name: ops, shell: /bin/bash, sudo: "ALL=(ALL) NOPASSWD:ALL", ssh_authorized_keys: ["$(cat "$STATE/key.pub")"] }
  # Jobs run as this user, without sudo.
  - { name: runner, shell: /bin/bash }
U
docker build -q -t ci-profiler-vm . >/dev/null
docker network inspect "$NAME" >/dev/null 2>&1 || docker network create "$NAME" >/dev/null
docker start "$NAME" 2>/dev/null || docker run -d --name "$NAME" --network "$NAME" --device /dev/kvm --cap-add NET_ADMIN \
	-e CPUS -e MEMORY -e KUBE_PORT -v "$PWD/$STATE:/state" -p "127.0.0.1:${VM_PORT:-2222}:22" ${KUBE_PORT:+-p "127.0.0.1:$KUBE_PORT:6443"} ci-profiler-vm >/dev/null
until ./ssh.sh true 2>/dev/null; do sleep 1; done
echo "VM is up"
