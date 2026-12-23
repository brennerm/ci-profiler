package collect

//go:generate go tool bpf2go -target bpfel -type ev_fork -type ev_exec -type ev_exit -type ev_dns -type ev_oom -type mem -type ev_pull -type stat -type conn -type ckey -type cpu_cur bpf ../../bpf/profiler.bpf.c -- -mcpu=v3 -O2 -g -Wall -I/usr/include/x86_64-linux-gnu
