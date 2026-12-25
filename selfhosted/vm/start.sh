#!/bin/bash
# Boots the VM. Jobs in it may reach the internet, but not this machine or the
# local network. That is enforced here, outside the VM, where jobs can't undo it.
set -euo pipefail
for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10; do
	# Replies to the SSH connection from the host are allowed, new connections aren't.
	iptables -A OUTPUT -d "$net" -m conntrack --ctstate NEW -j REJECT
done
ip6tables -P OUTPUT DROP 2>/dev/null || true
cd /state
[ -f disk.qcow2 ] || qemu-img create -q -f qcow2 -b base.img -F qcow2 disk.qcow2 30G
cloud-localds seed.img user-data
exec qemu-system-x86_64 -enable-kvm -cpu host -smp "${CPUS:-4}" -m "${MEMORY:-6G}" -display none -serial file:console.log \
	-drive file=disk.qcow2,if=virtio,discard=unmap,bps_rd="${DISK_READ:-0}" -drive file=seed.img,if=virtio,format=raw \
	-netdev user,id=n0,hostfwd=tcp:0.0.0.0:22-10.0.2.15:22"${KUBE_PORT:+,hostfwd=tcp:0.0.0.0:6443-10.0.2.15:6443}" -device virtio-net-pci,netdev=n0
