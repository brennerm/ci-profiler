/* The few kernel types we read. CO-RE relocates the field offsets at load time,
 * so only names and types have to match, not layout. */
#pragma once
#include <linux/bpf.h>
#include <linux/types.h>
#include <stdbool.h>

#define CORE __attribute__((preserve_access_index))
#define PF_EXITING 0x00000004
#define AF_INET 2
#define AF_INET6 10

typedef struct { int counter; } atomic_t;
struct signal_struct { atomic_t live; } CORE;
struct mm_struct { unsigned long arg_start, arg_end; } CORE;
struct task_struct {
	int pid, tgid;
	char comm[16];
	unsigned int flags;
	int exit_code;
	unsigned in_iowait : 1;
	__u64 start_boottime;
	struct task_struct *group_leader;
	struct task_struct *real_parent;
	struct signal_struct *signal;
	struct mm_struct *mm;
} CORE;
struct linux_binprm { const char *filename; } CORE;

struct in6_addr { union { __u32 u6_addr32[4]; } in6_u; } CORE;
struct sock_common {
	__be32 skc_daddr;
	__be16 skc_dport;
	unsigned short skc_family;
	struct in6_addr skc_v6_daddr;
} CORE;
struct sock { struct sock_common __sk_common; } CORE;
struct msghdr;
