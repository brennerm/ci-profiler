#!/bin/bash
# create.sh IMAGE_DIRECTORY_URL IMAGE: boots the test VM, creating it if needed.
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p .state
if [ ! -f .state/base.img ]; then
	curl -fLo .state/download "$1/$2"
	sum=$(curl -sf "$1/SHA256SUMS" | awk -v f="*$2" '$2 == f {print $1}')
	echo "$sum  .state/download" | sha256sum -c -
	mv .state/download .state/base.img
fi
[ -f .state/key ] || ssh-keygen -q -t ed25519 -N '' -C ci-profiler-vm -f .state/key
cat >.state/user-data <<U
#cloud-config
hostname: ci-profiler-vm
users:
  - { name: ops, shell: /bin/bash, sudo: "ALL=(ALL) NOPASSWD:ALL", ssh_authorized_keys: ["$(cat .state/key.pub)"] }
  # Jobs run as this user, without sudo.
  - { name: runner, shell: /bin/bash }
U
docker build -q -t ci-profiler-vm . >/dev/null
docker network inspect ci-profiler-vm >/dev/null 2>&1 || docker network create ci-profiler-vm >/dev/null
docker start ci-profiler-vm 2>/dev/null || docker run -d --name ci-profiler-vm --network ci-profiler-vm --device /dev/kvm --cap-add NET_ADMIN \
	-v "$PWD/.state:/state" -p 127.0.0.1:2222:22 ci-profiler-vm >/dev/null
until ./ssh.sh true 2>/dev/null; do sleep 1; done
echo "VM is up"
