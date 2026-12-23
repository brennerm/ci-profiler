#!/bin/bash
# ssh.sh [COMMAND]: runs a command in the VM as its ops user.
# VM_NAME and VM_PORT pick another VM than the one with the runner.
cd "$(dirname "$0")/.state/${VM_NAME:-}"
exec ssh -q -i key -p "${VM_PORT:-2222}" -o UserKnownHostsFile=known_hosts -o StrictHostKeyChecking=accept-new -o ConnectTimeout=3 ops@127.0.0.1 "$@"
