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
#define MSG_PEEK 2
#define MSG_ERRQUEUE 0x2000

typedef struct { int counter; } atomic_t;
struct signal_struct { atomic_t live; } CORE;
struct percpu_counter { __s64 count; } CORE;
enum { MM_FILEPAGES, MM_ANONPAGES, MM_SWAPENTS, MM_SHMEMPAGES, NR_MM_COUNTERS };
struct mm_struct {
	unsigned long arg_start, arg_end, env_start, env_end;
	unsigned long hiwater_rss;
	struct percpu_counter rss_stat[NR_MM_COUNTERS]; /* another type before Linux 6.2 */
} CORE;
/* Before Linux 6.2. Threads add what they changed every 64 page faults. */
struct mm_rss_stat { struct { long counter; } count[NR_MM_COUNTERS]; } CORE;
struct mm_struct___old { struct mm_rss_stat rss_stat; } CORE;
struct ns_common { unsigned int inum; } CORE;
struct mnt_namespace { struct ns_common ns; } CORE;
struct task_struct;
struct pid_namespace { struct task_struct *child_reaper; unsigned int level; } CORE;
struct nsproxy { struct mnt_namespace *mnt_ns; struct pid_namespace *pid_ns_for_children; } CORE;
struct task_io_accounting { __u64 read_bytes, write_bytes; } CORE;
struct task_struct {
	int pid, tgid;
	char comm[16];
	unsigned int flags;
	unsigned int __state;
	int exit_code;
	unsigned in_iowait : 1;
	__u64 start_boottime;
	struct task_struct *group_leader;
	struct task_struct *real_parent;
	struct signal_struct *signal;
	struct mm_struct *mm;
	struct task_io_accounting ioac;
	struct nsproxy *nsproxy;
} CORE;
struct linux_binprm { const char *filename; } CORE;

struct in6_addr { union { __u32 u6_addr32[4]; } in6_u; } CORE;
struct sock_common {
	__be32 skc_daddr;
	__be16 skc_dport;
	unsigned short skc_family;
	struct in6_addr skc_v6_daddr;
} CORE;
struct rtnl_link_ops { const char *kind; } CORE;
struct net_device { const struct rtnl_link_ops *rtnl_link_ops; } CORE;
struct dst_entry { struct net_device *dev; } CORE;
struct rtable { struct dst_entry dst; __u8 rt_uses_gateway; } CORE;
struct sock { struct sock_common __sk_common; struct dst_entry *sk_dst_cache; } CORE;
struct unix_sock { struct sock sk; struct sock *peer; } CORE;
struct socket { struct sock *sk; } CORE;

enum iter_type { ITER_UBUF, ITER_IOVEC };
struct iovec { void *iov_base; } CORE;
struct iov_iter___old { const struct iovec *iov; } CORE; /* before Linux 6.4 */
struct iov_iter { __u8 iter_type; const struct iovec *__iov; void *ubuf; } CORE;
struct msghdr { struct iov_iter msg_iter; } CORE;

/* Goes through all tasks, since Linux 6.7. */
struct bpf_iter_task { __u64 opaque[3]; } __attribute__((aligned(8)));
extern int bpf_iter_task_new(struct bpf_iter_task *it, struct task_struct *task, unsigned int flags) __attribute__((section(".ksyms"), weak));
extern struct task_struct *bpf_iter_task_next(struct bpf_iter_task *it) __attribute__((section(".ksyms"), weak));
extern void bpf_iter_task_destroy(struct bpf_iter_task *it) __attribute__((section(".ksyms"), weak));
enum { ALL_THREADS = 1 };

struct seq_file;
struct bpf_iter_meta { struct seq_file *seq; } CORE;
struct bpf_iter__task { struct bpf_iter_meta *meta; struct task_struct *task; } CORE;
