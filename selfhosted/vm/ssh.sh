#!/bin/bash
# ssh.sh [COMMAND]: runs a command in the VM as its ops user.
cd "$(dirname "$0")/.state"
exec ssh -q -i key -p 2222 -o UserKnownHostsFile=known_hosts -o StrictHostKeyChecking=accept-new -o ConnectTimeout=3 ops@127.0.0.1 "$@"
