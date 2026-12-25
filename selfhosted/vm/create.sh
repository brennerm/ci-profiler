#!/bin/bash
# create.sh IMAGE_DIRECTORY_URL IMAGE: boots the test VM, creating it if needed.
# VM_NAME and VM_PORT (for SSH) make another VM next to it, which shares the image.
# DISK_READ limits how fast its disk is, in bytes per second.
# KUBE_PORT also makes its Kubernetes API reachable, only from this machine.
set -euo pipefail
cd "$(dirname "$0")"
NAME=${VM_NAME:-ci-profiler-vm} STATE=.state/${VM_NAME:-}
mkdir -p "$STATE"
if [ ! -f "$STATE/base.img" ]; then
	if [ ! -f ".state/$2" ]; then
		curl -fLo ".state/$2.part" "$1/$2"
		# Ubuntu publishes SHA-256, Debian only SHA-512.
		bits=256
		sums=$(curl -sfL "$1/SHA256SUMS") || { bits=512; sums=$(curl -sfL "$1/SHA512SUMS"); }
		sum=$(awk -v f="$2" '$2 == f || $2 == "*" f {print $1}' <<<"$sums")
		echo "$sum  .state/$2.part" | sha${bits}sum -c -
		mv ".state/$2.part" ".state/$2"
	fi
	ln ".state/$2" "$STATE/base.img"
fi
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
	-e CPUS -e MEMORY -e DISK_READ -e KUBE_PORT -v "$PWD/$STATE:/state" -p "127.0.0.1:${VM_PORT:-2222}:22" ${KUBE_PORT:+-p "127.0.0.1:$KUBE_PORT:6443"} ci-profiler-vm >/dev/null
until ./ssh.sh true 2>/dev/null; do sleep 1; done
echo "VM is up"
