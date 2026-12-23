#!/bin/bash
# ssh.sh [COMMAND]: runs a command in the k3s VM, such as "sudo k3s kubectl get pods -A".
VM_NAME=ci-profiler-k3s VM_PORT=2223 exec "$(dirname "$0")/../selfhosted/vm/ssh.sh" "$@"
