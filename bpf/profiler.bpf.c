// SPDX-License-Identifier: GPL-2.0 OR MIT
#include "kernel.h"
#include <bpf/bpf_core_read.h>
#include <bpf/bpf_endian.h>
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>

char LICENSE[] SEC("license") = "Dual MIT/GPL";

#define MAX_TAGS 4096 /* at the same time */
#define MAX_CPUS 1024
#define ARGS_LEN 512
#define FILE_LEN 128
#define DNS_LEN 512
#define JOB_LEN 24

/* A tag identifies one direct child of the runner's worker, or on GitLab one run
 * of a job's container, and everything it started. Tag 0 is everything else on
 * the machine. */

/* false: the agent has listed one worker, and everything else on the machine is
 * reported as tag 0. true: workers are found as they start, and only their
 * children are reported, because the machine may do unrelated things. */
volatile const bool daemon_mode;
/* Whether sched_switch passes the state, as it does since Linux 5.18 or so. */
volatile const bool has_prev_state = true;
/* How many arguments tcp_recvmsg has. The oldest kernels have 6, with nonblock before
 * the flags. Then nonblock went, and later addr_len, the last one. */
volatile const __u32 recv_args = 5;
/* The agent is in a container and doesn't share the machine's process IDs. */
volatile const bool in_container;

struct stat {
	__u64 cpu, runq, io, sleep; /* ns, summed over threads */
	__u64 rx, tx, rx_local, tx_local;
	__u64 disk_read, disk_written;
	__u64 peak; /* pages, only set for processes, as they exit */
};
struct pkey { __u64 start; __u32 tgid; __u32 pad; };
/* via: received by one of Docker's services for p. Without p, it is for the whole tag in p.pad. */
enum { VIA_DOCKERD = 1, VIA_BUILDKITD };
struct ckey { struct pkey p; __u32 addr[4]; __u16 port; __u16 via; __u16 pad[2]; };
struct conn { __u64 rx, tx, first, last; };
struct cpu_cur { __u64 ts; __u32 tag; __u32 pid; };

enum { ST_RUNNING, ST_RUNNABLE, ST_IO, ST_SLEEP };
struct tinfo { __u64 ts; __u32 tag; __u32 state; __u64 disk_read, disk_written; /* counted so far */ };

enum { EV_FORK = 1, EV_EXEC, EV_EXIT, EV_DNS, EV_OOM, EV_PULL };
struct ev_hdr { __u32 type, tag; __u64 ts; struct pkey p; };
struct ev_fork { struct ev_hdr h; __u32 ppid; __u32 is_root; };
struct ev_exec { struct ev_hdr h; struct pkey client; /* set when a container starts */ __u32 args_len; __u8 is_worker, left; /* its tag */ __u8 job_token, is_stage; char job[JOB_LEN]; /* set when a GitLab job's container starts */ char file[FILE_LEN]; char args[ARGS_LEN]; };
struct ev_exit { struct ev_hdr h; struct stat s; __u32 code; __u32 pad; };
struct ev_dns { struct ev_hdr h; __u32 len; __u32 pad; __u8 data[DNS_LEN]; };

struct ev_oom { struct ev_hdr h; __u32 pid; __u32 pad; };
/* An image pull: its request line, then what Docker tells the client. */
enum { PULL_START = 1, PULL_MESSAGE, PULL_END };
#define PULL_LEN 1024
struct ev_pull { struct ev_hdr h; __u64 sock; __u32 what, len; char data[PULL_LEN]; };
/* What one process has in memory now. Read through an iterator, not the queue. */
struct mem { struct pkey p; __u32 tag; __u32 pad; __u64 pages; };

/* Keeps the event types in BTF, so bpf2go can generate Go structs. */
const struct ev_fork *_u1 __attribute__((unused));
const struct ev_exec *_u2 __attribute__((unused));
const struct ev_exit *_u3 __attribute__((unused));
const struct ev_dns *_u4 __attribute__((unused));
const struct ev_oom *_u5 __attribute__((unused));
const struct mem *_u6 __attribute__((unused));
const struct ev_pull *_u7 __attribute__((unused));

struct { __uint(type, BPF_MAP_TYPE_RINGBUF); __uint(max_entries, 16 << 20); } events SEC(".maps");
struct { __uint(type, BPF_MAP_TYPE_HASH); __uint(max_entries, 256); __type(key, __u32); __type(value, __u8); } workers SEC(".maps");
/* The agent adds tag 0 and removes the tags of finished jobs. */
struct { __uint(type, BPF_MAP_TYPE_HASH); __uint(max_entries, MAX_TAGS); __type(key, __u32); __type(value, struct stat); } tags SEC(".maps");
/* The tags of a GitLab job's containers that don't have its token. */
struct { __uint(type, BPF_MAP_TYPE_LRU_HASH); __uint(max_entries, MAX_TAGS); __type(key, __u32); __type(value, __u8); } tokenless SEC(".maps");
struct { __uint(type, BPF_MAP_TYPE_HASH); __uint(max_entries, 32768); __type(key, struct pkey); __type(value, struct stat); } procs SEC(".maps");
struct { __uint(type, BPF_MAP_TYPE_HASH); __uint(max_entries, 32768); __type(key, struct ckey); __type(value, struct conn); } conns SEC(".maps");
/* Indexed by CPU, so the agent can add the time of whatever is running now. It
 * maps this into its memory, to read it without system calls. */
struct { __uint(type, BPF_MAP_TYPE_ARRAY); __uint(map_flags, BPF_F_MMAPABLE); __uint(max_entries, MAX_CPUS); __type(key, __u32); __type(value, struct cpu_cur); } cpus SEC(".maps");
struct { __uint(type, BPF_MAP_TYPE_TASK_STORAGE); __uint(map_flags, BPF_F_NO_PREALLOC); __type(key, int); __type(value, struct tinfo); } tasks SEC(".maps");

__u32 next_tag = 1;
__u64 lost_events, lost_procs, lost_conns, lost_tags;
__u64 shared_builds; /* build commands that could belong to several steps */
__u64 shared_bytes; /* the same for what Docker downloaded */

/* Docker starts containers from its own service, so they don't descend from
 * the step. These follow the IDs that Docker hands out instead. */
#define ID_LEN 64
struct owner { __u32 tag; __u32 pad; struct pkey client; };
struct docker_id { char hex[ID_LEN]; };
/* Which process sent the last POST on a Unix socket. */
struct { __uint(type, BPF_MAP_TYPE_LRU_HASH); __uint(max_entries, 4096); __type(key, __u64); __type(value, struct owner); } posts SEC(".maps");
/* Who created a container, or a command in one with docker exec. */
struct { __uint(type, BPF_MAP_TYPE_LRU_HASH); __uint(max_entries, 16384); __type(key, struct docker_id); __type(value, struct owner); } ids SEC(".maps");
/* Requests that Docker is working on now and may use the network for, by
 * socket or PID. server is 0 for Docker's own service, or the mount namespace
 * of a BuildKit container. */
enum { WORK_BUILD, WORK_IMAGE, WORK_PULL };
struct build { struct owner o; __u32 server; __u32 what; };
struct { __uint(type, BPF_MAP_TYPE_HASH); __uint(max_entries, 1024); __type(key, __u64); __type(value, struct build); } builds SEC(".maps");
struct { __uint(type, BPF_MAP_TYPE_PERCPU_ARRAY); __uint(max_entries, 3); __type(key, __u32); __type(value, char[1024]); } scratch SEC(".maps");

static __always_inline void add(__u64 *p, __u64 v) { __sync_fetch_and_add(p, v); }

static __always_inline struct pkey key_of(struct task_struct *t)
{
	struct pkey k = { .tgid = BPF_CORE_READ(t, tgid), .start = BPF_CORE_READ(t, group_leader, start_boottime) };
	return k;
}

static __always_inline struct stat *tag_stat(__u32 tag) { return bpf_map_lookup_elem(&tags, &tag); }

/* Returns 0 if there are too many. */
static __always_inline __u32 new_tag(void)
{
	struct stat zero = {};
	__u32 tag = __sync_fetch_and_add(&next_tag, 1);
	if (!bpf_map_update_elem(&tags, &tag, &zero, BPF_NOEXIST))
		return tag;
	add(&lost_tags, 1);
	return 0;
}

static __always_inline struct stat *proc_stat(struct task_struct *t, __u32 tag)
{
	if (daemon_mode && !tag)
		return 0;
	struct pkey k = key_of(t);
	struct stat *s = bpf_map_lookup_elem(&procs, &k);
	if (s)
		return s;
	/* The exit event has already reported and removed this process. */
	if ((BPF_CORE_READ(t, flags) & PF_EXITING) && BPF_CORE_READ(t, signal, live.counter) == 0)
		return 0;
	struct stat zero = {};
	bpf_map_update_elem(&procs, &k, &zero, BPF_NOEXIST);
	s = bpf_map_lookup_elem(&procs, &k);
	if (!s)
		add(&lost_procs, 1);
	return s;
}

static __always_inline void wait_done(struct task_struct *t, struct tinfo *ti, __u64 now)
{
	__u64 d = now - ti->ts;
	__u32 st = ti->state;
	if (st == ST_RUNNING || !ti->ts || now < ti->ts)
		return;
	struct stat *a = tag_stat(ti->tag), *b = proc_stat(t, ti->tag);
	if (a)
		add(st == ST_RUNNABLE ? &a->runq : st == ST_IO ? &a->io : &a->sleep, d);
	if (b)
		add(st == ST_RUNNABLE ? &b->runq : st == ST_IO ? &b->io : &b->sleep, d);
}

SEC("tp_btf/sched_switch")
int BPF_PROG(on_switch, bool preempt, struct task_struct *prev, struct task_struct *next)
{
	unsigned int prev_state = has_prev_state ? (unsigned int)ctx[3] : BPF_CORE_READ(prev, __state);
	__u64 now = bpf_ktime_get_ns();
	__u32 cpu = bpf_get_smp_processor_id();
	struct cpu_cur *c = bpf_map_lookup_elem(&cpus, &cpu);
	if (!c)
		return 0;

	if (prev->pid) {
		struct tinfo *ti = bpf_task_storage_get(&tasks, prev, 0, 0);
		__u32 tag = ti ? ti->tag : 0;
		if (c->ts) {
			struct stat *a = tag_stat(tag), *b = proc_stat(prev, tag);
			if (a)
				add(&a->cpu, now - c->ts);
			if (b)
				add(&b->cpu, now - c->ts);
		}
		if (ti) {
			ti->ts = now;
			ti->state = (preempt || !prev_state) ? ST_RUNNABLE
				  : BPF_CORE_READ_BITFIELD(prev, in_iowait) ? ST_IO : ST_SLEEP;
		}
	}

	c->ts = now;
	c->pid = next->pid;
	c->tag = 0;
	if (next->pid) {
		struct tinfo *ti = bpf_task_storage_get(&tasks, next, 0, 0);
		if (ti) {
			c->tag = ti->tag;
			wait_done(next, ti, now);
			ti->state = ST_RUNNING;
			ti->ts = now;
		}
	}
	return 0;
}

SEC("tp_btf/sched_wakeup")
int BPF_PROG(on_wakeup, struct task_struct *p)
{
	struct tinfo *ti = bpf_task_storage_get(&tasks, p, 0, 0);
	if (!ti || (ti->state != ST_IO && ti->state != ST_SLEEP))
		return 0;
	__u64 now = bpf_ktime_get_ns();
	wait_done(p, ti, now);
	ti->state = ST_RUNNABLE;
	ti->ts = now;
	return 0;
}

#define RESERVE(type) ({ type *e_ = bpf_ringbuf_reserve(&events, sizeof(type), 0); if (!e_) add(&lost_events, 1); e_; })

SEC("tp_btf/sched_process_fork")
int BPF_PROG(on_fork, struct task_struct *parent, struct task_struct *child)
{
	bool new_proc = child->tgid != parent->tgid, root = false;
	struct tinfo *pi = bpf_task_storage_get(&tasks, parent, 0, 0);
	__u32 tag = pi ? pi->tag : 0;
	__u64 now = bpf_ktime_get_ns();

	__u32 ppid = parent->tgid;
	if (new_proc && bpf_map_lookup_elem(&workers, &ppid)) {
		tag = new_tag();
		root = tag;
	}
	if (tag) {
		struct tinfo init = { .ts = now, .tag = tag, .state = ST_RUNNABLE };
		if (!bpf_task_storage_get(&tasks, child, &init, BPF_LOCAL_STORAGE_GET_F_CREATE))
			add(&lost_procs, 1);
	}
	if (!new_proc || (daemon_mode && !tag))
		return 0;

	proc_stat(child, tag);
	struct ev_fork *e = RESERVE(struct ev_fork);
	if (!e)
		return 0;
	e->h.type = EV_FORK;
	e->h.tag = tag;
	e->h.ts = now;
	e->h.p = key_of(child);
	e->ppid = ppid;
	e->is_root = root;
	bpf_ringbuf_submit(e, 0);
	return 0;
}

static __always_inline bool is_hex(const char *s)
{
	for (int i = 0; i < ID_LEN; i++)
		if (!((s[i] >= '0' && s[i] <= '9') || (s[i] >= 'a' && s[i] <= 'f')))
			return false;
	return true;
}

#define COMM_IS(comm, name) (!__builtin_memcmp(comm, name, sizeof(name)))

/* Always 0. Before Linux 6.8 or so, the verifier checks a callback as if it ran
 * once, and removes what only happens the second time. So don't let it know
 * that nothing is found yet. */
volatile int none_found;
struct sole { __u32 server; int found; bool shared, clients, only_builds; struct owner o; };
static long find_build(void *map, __u64 *key, struct build *b, struct sole *s)
{
	if (b->server != s->server || (s->only_builds && b->what != WORK_BUILD))
		return 0;
	if (s->found && b->o.tag != s->o.tag)
		s->shared = true;
	if (s->found && (b->o.client.tgid != s->o.client.tgid || b->o.client.start != s->o.client.start))
		s->clients = true;
	s->o = b->o;
	s->found = 1;
	return 0;
}

static __always_inline __u32 mnt_ns(struct task_struct *t) { return BPF_CORE_READ(t, nsproxy, mnt_ns, ns.inum); }

/* Finds the process that asked Docker for what p is about to start. */
static __always_inline bool find_owner(struct task_struct *p, struct owner *o)
{
	/* runc ... --pid-file .../EXEC_ID.pid CONTAINER_ID. The first is only a
	 * 64-digit ID for docker exec. */
	struct { char exec[ID_LEN]; char pid[5]; char container[ID_LEN + 1]; } a;
	unsigned long end = BPF_CORE_READ(p, mm, arg_end), start = BPF_CORE_READ(p, mm, arg_start);
	if (end - start > sizeof(a) && !bpf_probe_read_user(&a, sizeof(a), (void *)(end - sizeof(a))) &&
	    !a.container[ID_LEN] && is_hex(a.container)) {
		struct docker_id id;
		struct owner *found = 0;
		if (!__builtin_memcmp(a.pid, ".pid", 5) && is_hex(a.exec)) {
			__builtin_memcpy(id.hex, a.exec, ID_LEN);
			found = bpf_map_lookup_elem(&ids, &id);
		}
		if (!found) {
			__builtin_memcpy(id.hex, a.container, ID_LEN);
			found = bpf_map_lookup_elem(&ids, &id);
		}
		if (found)
			*o = *found;
		return found;
	}

	/* A builder starting the command of a RUN line. It can only be for a
	 * build that is connected now, so it is certain if they all are one step's. */
	char parent[16], comm[16];
	BPF_CORE_READ_STR_INTO(&parent, p, real_parent, group_leader, comm);
	BPF_CORE_READ_STR_INTO(&comm, p, comm);
	struct sole s = { .only_builds = true, .found = none_found };
	if (COMM_IS(parent, "buildkitd") && COMM_IS(comm, "buildkit-runc"))
		s.server = mnt_ns(p);
	else if (!COMM_IS(parent, "dockerd") || !COMM_IS(comm, "runc"))
		return false;
	bpf_for_each_map_elem(&builds, find_build, &s, 0);
	if (s.shared) {
		add(&shared_builds, 1);
		return false;
	}
	*o = s.o;
	return s.o.tag;
}

/* Moves a process that has just started a program to another tag. */
static __always_inline struct tinfo *set_tag(struct task_struct *p, struct tinfo *ti, __u32 tag)
{
	if (!ti) {
		struct tinfo init = { .ts = bpf_ktime_get_ns(), .state = ST_RUNNING };
		if (bpf_core_field_exists(p->ioac.read_bytes)) {
			init.disk_read = BPF_CORE_READ(p, ioac.read_bytes);
			init.disk_written = BPF_CORE_READ(p, ioac.write_bytes);
		}
		ti = bpf_task_storage_get(&tasks, p, &init, BPF_LOCAL_STORAGE_GET_F_CREATE);
		if (!ti) {
			add(&lost_procs, 1);
			return 0;
		}
	}
	ti->tag = tag;
	__u32 cpu = bpf_get_smp_processor_id();
	struct cpu_cur *c = bpf_map_lookup_elem(&cpus, &cpu);
	if (c)
		c->tag = tag;
	if (tag)
		proc_stat(p, tag);
	return ti;
}

/* What a container's variables say about its job. */
struct ci_job { char id[JOB_LEN]; __u8 token; /* has the job's token, which GitLab Runner doesn't give to services */ };

/* Leaves a struct ci_job in scratch 2, without ID if these variables have none.
 * Not inlined or static, so that verifiers check the loop once, not for every
 * way to get here. That would be too much for Linux 5.15. */
__attribute__((noinline)) int find_job(unsigned long at, unsigned long end)
{
	__u32 one = 1, two = 2; /* 0 is for programs that this can interrupt */
	char *var = bpf_map_lookup_elem(&scratch, &one);
	struct ci_job *job = bpf_map_lookup_elem(&scratch, &two);
	if (!var || !job)
		return 0;
	__builtin_memset(job, 0, sizeof(*job));
	for (int i = 0; i < 1024 && at < end; i++) { /* longer variables take several rounds */
		long n = bpf_probe_read_user_str(var, 1024, (void *)at);
		if (n <= 0)
			break;
		if (!__builtin_memcmp(var, "CI_JOB_ID=", 10))
			bpf_probe_read_user_str(job->id, JOB_LEN, (void *)(at + 10));
		else if (!__builtin_memcmp(var, "CI_JOB_TOKEN=", 13))
			job->token = 1;
		at += n;
	}
	return 0;
}

/* GitLab Runner starts a job's containers with the job's variables. Reads them
 * if p is the first process of such a container. */
static __always_inline bool gitlab_job(struct task_struct *p, struct ci_job *job)
{
	struct pid_namespace *ns = BPF_CORE_READ(p, nsproxy, pid_ns_for_children);
	if (!BPF_CORE_READ(ns, level) || BPF_CORE_READ(ns, child_reaper) != p)
		return false;
	find_job(BPF_CORE_READ(p, mm, env_start), BPF_CORE_READ(p, mm, env_end));
	__u32 two = 2;
	struct ci_job *found = bpf_map_lookup_elem(&scratch, &two);
	if (!found || !found->id[0])
		return false;
	*job = *found;
	return true;
}

/* Whether these arguments are a shell and /scripts-PROJECT-JOB/STAGE, as in the
 * pods of GitLab Runner. The agent checks the rest of the path. Not inlined for
 * the same reason as find_job. */
__attribute__((noinline)) int is_stage(unsigned long at, unsigned long end)
{
	__u32 one = 1;
	char *arg = bpf_map_lookup_elem(&scratch, &one);
	if (!arg)
		return 0;
	long n = bpf_probe_read_user_str(arg, 256, (void *)at);
	if (n <= 0)
		return 0;
	at += n;
	n = bpf_probe_read_user_str(arg, 256, (void *)at);
	if (n <= 0 || at + n != end || arg[0] != '/')
		return 0;
	for (int i = 0; i < 256 && i < n; i++) /* the runner can be told to use another directory */
		if (!__builtin_memcmp(arg + i, "/scripts-", 9))
			return 1;
	return 0;
}

/* In a pod, a GitLab job's containers run all the time, and its stages in them.
 * A stage's own processes can't start another one, because their tag isn't a container's. */
static __always_inline bool gitlab_stage(struct task_struct *p, __u32 tag)
{
	if (!BPF_CORE_READ(p, nsproxy, pid_ns_for_children, level) || (tag && !bpf_map_lookup_elem(&tokenless, &tag)))
		return false;
	return is_stage(BPF_CORE_READ(p, mm, arg_start), BPF_CORE_READ(p, mm, arg_end));
}

SEC("tp_btf/sched_process_exec")
int BPF_PROG(on_exec, struct task_struct *p, int old_pid, struct linux_binprm *bprm)
{
	struct tinfo *ti = bpf_task_storage_get(&tasks, p, 0, 0);
	__u32 tag = ti ? ti->tag : 0;
	bool worker = false, left = false;
	struct owner o = {};
	if (!tag && find_owner(p, &o)) {
		ti = set_tag(p, ti, o.tag);
		tag = ti ? o.tag : 0;
	}
	char name[16];
	BPF_CORE_READ_STR_INTO(&name, p, comm);
	if (COMM_IS(name, "buildctl")) { /* how buildx reaches a BuildKit container */
		__u64 key = p->tgid;
		struct build b = { .o = { .tag = tag, .client = key_of(p) }, .server = mnt_ns(p) };
		bpf_map_update_elem(&builds, &key, &b, BPF_ANY);
	} else if (tag && COMM_IS(name, "buildkitd")) {
		/* Like Docker's service, it works for whichever step builds, not
		 * only for the one that started it. */
		set_tag(p, ti, 0);
		left = true;
		o.tag = 0;
	}
	struct ci_job job = {};
	bool stage = daemon_mode && gitlab_stage(p, tag);
	if (stage || (daemon_mode && !tag && gitlab_job(p, &job))) {
		tag = new_tag();
		if (!tag)
			return 0;
		set_tag(p, ti, tag);
		__u8 yes = 1;
		if (!stage && !job.token)
			bpf_map_update_elem(&tokenless, &tag, &yes, BPF_ANY);
	}
	if (daemon_mode && !tag) {
		/* A job can't pass for a worker, because its processes have a tag. */
		static const char name[] = "Runner.Worker";
		char comm[16];
		BPF_CORE_READ_STR_INTO(&comm, p, comm);
		if (__builtin_memcmp(comm, name, sizeof(name)))
			return 0;
		__u32 tgid = p->tgid;
		__u8 one = 1;
		if (bpf_map_update_elem(&workers, &tgid, &one, BPF_ANY)) {
			add(&lost_tags, 1);
			return 0;
		}
		worker = true;
	}
	struct ev_exec *e = RESERVE(struct ev_exec);
	if (!e)
		return 0;
	e->h.type = EV_EXEC;
	e->h.tag = tag;
	e->is_worker = worker;
	e->left = left;
	e->is_stage = stage;
	e->job_token = job.token;
	__builtin_memcpy(e->job, job.id, sizeof(job.id));
	__builtin_memset(&e->client, 0, sizeof(e->client));
	if (o.tag)
		e->client = o.client;
	e->h.ts = bpf_ktime_get_ns();
	e->h.p = key_of(p);
	if (bpf_probe_read_kernel_str(e->file, sizeof(e->file), bprm->filename) < 0)
		e->file[0] = 0;
	unsigned long start = BPF_CORE_READ(p, mm, arg_start), end = BPF_CORE_READ(p, mm, arg_end);
	__u64 len = end - start;
	if (len > ARGS_LEN)
		len = ARGS_LEN;
	e->args_len = bpf_probe_read_user(e->args, len, (void *)start) ? 0 : len;
	bpf_ringbuf_submit(e, 0);
	return 0;
}

/* The kernel counts reads that go to a disk, and writes once a program has
 * made them, even if they are saved later. Adds what is new for this thread. */
static __always_inline void count_disk(struct task_struct *t, struct tinfo *ti)
{
	if (!bpf_core_field_exists(t->ioac.read_bytes))
		return;
	__u64 r = BPF_CORE_READ(t, ioac.read_bytes), w = BPF_CORE_READ(t, ioac.write_bytes);
	if (r == ti->disk_read && w == ti->disk_written)
		return;
	/* The sampler and the thread's own exit can get here at the same time. */
	__u64 r0 = __sync_lock_test_and_set(&ti->disk_read, r), w0 = __sync_lock_test_and_set(&ti->disk_written, w);
	r = r > r0 ? r - r0 : 0;
	w = w > w0 ? w - w0 : 0;
	struct pkey k = key_of(t);
	struct stat *a = tag_stat(ti->tag), *b = bpf_map_lookup_elem(&procs, &k);
	if (a) {
		add(&a->disk_read, r);
		add(&a->disk_written, w);
	}
	if (b) {
		add(&b->disk_read, r);
		add(&b->disk_written, w);
	}
}

SEC("tp_btf/sched_process_exit")
int BPF_PROG(on_exit, struct task_struct *p)
{
	struct tinfo *ti = bpf_task_storage_get(&tasks, p, 0, 0);
	if (ti)
		count_disk(p, ti);
	if (BPF_CORE_READ(p, signal, live.counter) != 0)
		return 0;
	struct pkey k = key_of(p);
	__u32 tgid = k.tgid;
	__u64 build = tgid;
	bpf_map_delete_elem(&builds, &build);
	bool worker = daemon_mode && !bpf_map_delete_elem(&workers, &tgid);
	struct stat *s = bpf_map_lookup_elem(&procs, &k), copy = {};
	if (s)
		copy = *s;
	/* Several threads can see live == 0; only the one that deletes reports. */
	if ((!s || bpf_map_delete_elem(&procs, &k)) && !worker)
		return 0;

	__u64 now = bpf_ktime_get_ns();
	__u32 cpu = bpf_get_smp_processor_id();
	struct cpu_cur *c = bpf_map_lookup_elem(&cpus, &cpu);
	if (c && c->ts)
		copy.cpu += now - c->ts; /* the tag gets this at the next switch */

	struct ev_exit *e = RESERVE(struct ev_exit);
	if (!e)
		return 0;
	e->h.type = EV_EXIT;
	e->h.tag = ti ? ti->tag : 0;
	e->h.ts = now;
	e->h.p = k;
	e->s = copy;
	e->code = BPF_CORE_READ(p, exit_code);
	bpf_ringbuf_submit(e, 0);
	return 0;
}

/* Close enough: the kernel adds each CPU's or thread's share only once it is a few dozen pages. */
#define PAGES(mm, kind) ({ \
	__s64 n_ = 0; \
	struct mm_struct___old *old_ = (void *)(mm); \
	if (bpf_core_field_exists((mm)->rss_stat[0].count)) \
		n_ = BPF_CORE_READ(mm, rss_stat[kind].count); \
	else if (bpf_core_field_exists(old_->rss_stat.count)) \
		n_ = BPF_CORE_READ(old_, rss_stat.count[kind].counter); \
	n_ > 0 ? (__u64)n_ : 0; })

/* Memory a process needs for itself, also if it was moved to swap: not files,
 * which the kernel can drop and which processes share. */
static __always_inline __u64 own_pages(struct mm_struct *mm)
{
	return PAGES(mm, MM_ANONPAGES) + PAGES(mm, MM_SHMEMPAGES) + PAGES(mm, MM_SWAPENTS);
}

/* The last place in an exit where the process still has its memory. */
SEC("fentry/taskstats_exit")
int BPF_PROG(on_exit_mem, struct task_struct *t, int group_dead)
{
	if (!group_dead)
		return 0;
	struct pkey k = key_of(t);
	struct stat *s = bpf_map_lookup_elem(&procs, &k);
	struct mm_struct *mm = BPF_CORE_READ(t, mm);
	if (!s || !mm)
		return 0;
	/* The kernel's peak includes files, so take off what it has of those now. */
	__u64 own = own_pages(mm), high = BPF_CORE_READ(mm, hiwater_rss), file = PAGES(mm, MM_FILEPAGES);
	if (high > file && high - file > own)
		own = high - file;
	s->peak = own;
	return 0;
}

static __always_inline void write_mem(struct seq_file *seq, struct task_struct *t)
{
	struct tinfo *ti = bpf_task_storage_get(&tasks, t, 0, 0);
	if (!ti || !ti->tag)
		return;
	count_disk(t, ti);
	if (t->pid != t->tgid)
		return;
	struct mm_struct *mm = BPF_CORE_READ(t, mm);
	if (!mm)
		return;
	struct mem m = { .p = key_of(t), .tag = ti->tag, .pages = own_pages(mm) };
	bpf_seq_write(seq, &m, sizeof(m));
}

SEC("iter/task")
int on_mem(struct bpf_iter__task *ctx)
{
	struct task_struct *t = ctx->task;
	if (t) {
		write_mem(ctx->meta->seq, t);
		return 0;
	}
	/* The end. In a container, that were only the container's own tasks.
	 * shortcut: about 800 processes fit, use a map if jobs have more. */
	if (!in_container || !bpf_iter_task_new)
		return 0;
	struct bpf_iter_task it;
	bpf_iter_task_new(&it, 0, ALL_THREADS);
	while ((t = bpf_iter_task_next(&it)))
		write_mem(ctx->meta->seq, t);
	bpf_iter_task_destroy(&it);
	return 0;
}

/* The argument is the PID, or since Linux 6.9 or so the task itself. */
SEC("raw_tp/mark_victim")
int on_oom(struct bpf_raw_tracepoint_args *ctx)
{
	__u64 arg = ctx->args[0];
	__u32 pid = arg;
	if (arg >> 32)
		pid = BPF_CORE_READ((struct task_struct *)arg, tgid);
	struct ev_oom *e = RESERVE(struct ev_oom);
	if (!e)
		return 0;
	__builtin_memset(e, 0, sizeof(*e));
	e->h.type = EV_OOM;
	e->h.ts = bpf_ktime_get_ns();
	e->pid = pid;
	bpf_ringbuf_submit(e, 0);
	return 0;
}

/* Whether a connection stays on this machine's container networks: it leaves
 * through a bridge, or from a container without passing a gateway. The
 * machine's own address counts as remote. */
static __always_inline bool to_container(struct sock *sk, bool v4)
{
	struct dst_entry *dst = BPF_CORE_READ(sk, sk_dst_cache);
	if (!dst || !bpf_core_field_exists(dst->dev))
		return false;
	char kind[8] = {};
	const char *name = BPF_CORE_READ(dst, dev, rtnl_link_ops, kind);
	if (!name || bpf_probe_read_kernel_str(kind, sizeof(kind), name) < 0)
		return false;
	if (COMM_IS(kind, "bridge"))
		return true;
	return COMM_IS(kind, "veth") && v4 &&
	       !BPF_CORE_READ((struct rtable *)dst, rt_uses_gateway);
}

/* Reads what a program is about to send, without knowing more than its start. */
static __always_inline int sent_data(struct msghdr *msg, void *buf, __u32 len)
{
	struct iov_iter *it = &msg->msg_iter;
	const void *from = 0;
	__u8 type = BPF_CORE_READ(it, iter_type);
	if (bpf_core_field_exists(it->ubuf) && type == bpf_core_enum_value(enum iter_type, ITER_UBUF))
		from = BPF_CORE_READ(it, ubuf);
	else if (bpf_core_field_exists(it->__iov) && type == bpf_core_enum_value(enum iter_type, ITER_IOVEC))
		from = BPF_CORE_READ(it, __iov, iov_base);
	else if (bpf_core_field_exists(((struct iov_iter___old *)it)->iov) && type == bpf_core_enum_value(enum iter_type, ITER_IOVEC))
		from = BPF_CORE_READ((struct iov_iter___old *)it, iov, iov_base);
	return from ? bpf_probe_read_user(buf, len, from) : -1;
}

static __always_inline struct ev_pull *pull_event(__u64 sock, struct owner *o, __u32 what)
{
	struct ev_pull *e = RESERVE(struct ev_pull);
	if (!e)
		return 0;
	e->h.type = EV_PULL;
	e->h.tag = o->tag;
	e->h.ts = bpf_ktime_get_ns();
	e->h.p = o->client;
	e->sock = sock;
	e->what = what;
	e->len = 0;
	return e;
}

static __always_inline void end_work(__u64 key, struct build *b)
{
	struct ev_pull *e;
	if (b->what == WORK_PULL && b->o.tag && (e = pull_event(key, &b->o, PULL_END)))
		bpf_ringbuf_submit(e, 0);
	bpf_map_delete_elem(&builds, &key);
}

/* Notes requests that work with images: POST /v1.57/images/create?fromImage=... */
static __always_inline void image_request(__u64 key, struct msghdr *msg, __u64 len, struct owner *o)
{
	__u32 zero = 0;
	char *buf = bpf_map_lookup_elem(&scratch, &zero);
	__u32 n = len < 511 ? len : 511;
	if (!buf || sent_data(msg, buf, n & 511))
		return;
	__u32 at = 6;
	if (buf[6] == 'v')
		for (__u32 i = 7; i < 14; i++)
			if (buf[i] == '/') {
				at = i + 1;
				break;
			}
	struct build b = { .o = *o };
	if (!__builtin_memcmp(buf + at, "images/create?", 14))
		b.what = WORK_PULL;
	else if (!__builtin_memcmp(buf + at, "images/", 7) || !__builtin_memcmp(buf + at, "build?", 6))
		b.what = WORK_IMAGE;
	else
		return;
	bpf_map_update_elem(&builds, &key, &b, BPF_ANY);
	if (b.what != WORK_PULL || !o->tag)
		return;
	struct ev_pull *e = pull_event(key, o, PULL_START);
	if (!e)
		return;
	/* Only up to the end of the address: the headers have credentials. */
	__u32 i;
	for (i = 0; i < n && i < 511; i++) {
		if (i > 5 && buf[i] == ' ')
			break;
		e->data[i] = buf[i];
	}
	e->len = i;
	bpf_ringbuf_submit(e, 0);
}

/* Docker's answer to one of those. */
static __always_inline void image_answer(__u64 key, struct build *b, struct msghdr *msg, __u64 len)
{
	char start[10] = {};
	if (len < 5 || sent_data(msg, start, len < 10 ? 5 : 10))
		return;
	if (!__builtin_memcmp(start, "0\r\n\r\n", 5)) {
		end_work(key, b);
		return;
	}
	if (b->what == WORK_PULL && b->o.tag) {
		struct ev_pull *e = pull_event(key, &b->o, PULL_MESSAGE);
		if (e) {
			__u32 n = len < PULL_LEN - 1 ? len : PULL_LEN - 1;
			if (sent_data(msg, e->data, n & (PULL_LEN - 1))) {
				bpf_ringbuf_discard(e, 0);
			} else {
				e->len = len;
				bpf_ringbuf_submit(e, 0);
			}
		}
	}
	if (!__builtin_memcmp(start, "HTTP/1.1 ", 9) && start[9] >= '4')
		end_work(key, b);
}

SEC("fentry/unix_stream_sendmsg")
int BPF_PROG(on_unix_send, struct socket *sock, struct msghdr *msg, __u64 len)
{
	struct task_struct *t = bpf_get_current_task_btf();
	struct sock *sk = sock->sk;
	__u64 peer = (__u64)BPF_CORE_READ((struct unix_sock *)sk, peer), self = (__u64)sk;
	struct build *work = bpf_map_lookup_elem(&builds, &peer);
	if (work && work->what != WORK_BUILD)
		image_answer(peer, work, msg, len);
	char start[16];
	if (len < 80 || sent_data(msg, start, sizeof(start)))
		return 0;
	/* A client's next request means that the last one is done. */
	work = bpf_map_lookup_elem(&builds, &self);
	if (work && work->what != WORK_BUILD &&
	    (!__builtin_memcmp(start, "POST /", 6) || !__builtin_memcmp(start, "GET /", 5) || !__builtin_memcmp(start, "HEAD /", 6)))
		end_work(self, work);
	if (!__builtin_memcmp(start, "POST /", 6)) {
		__u64 key = (__u64)sk;
		struct tinfo *ti = bpf_task_storage_get(&tasks, t, 0, 0);
		struct owner o = { .tag = ti ? ti->tag : 0, .client = key_of(t) };
		bpf_map_update_elem(&posts, &key, &o, BPF_ANY);
		if (!__builtin_memcmp(start, "POST /session ", 14)) { /* open for as long as the build runs */
			struct build b = { .o = o };
			bpf_map_update_elem(&builds, &key, &b, BPF_ANY);
		} else {
			image_request(key, msg, len, &o);
		}
		return 0;
	}
	/* Docker's answer to creating something: {"Id":"64 digits". */
	if (__builtin_memcmp(start, "HTTP/1.1 201 ", 13))
		return 0;
	char comm[16];
	BPF_CORE_READ_STR_INTO(&comm, t, group_leader, comm);
	if (!COMM_IS(comm, "dockerd"))
		return 0;
	struct owner *o = bpf_map_lookup_elem(&posts, &peer);
	__u32 zero = 0;
	char *buf = bpf_map_lookup_elem(&scratch, &zero);
	if (!o || !o->tag || !buf)
		return 0;
	__u32 n = len < 1023 ? len : 1023;
	if (sent_data(msg, buf, n & 1023))
		return 0;
	for (__u32 i = 13; i + 7 + ID_LEN <= n && i < 900; i++) {
		if (buf[i] != '{' || __builtin_memcmp(buf + i, "{\"Id\":\"", 7))
			continue;
		struct docker_id id;
		__builtin_memcpy(id.hex, buf + i + 7, ID_LEN);
		if (is_hex(id.hex))
			bpf_map_update_elem(&ids, &id, o, BPF_ANY);
		break;
	}
	return 0;
}

SEC("fentry/unix_release_sock")
int BPF_PROG(on_unix_close, struct sock *sk)
{
	__u64 key = (__u64)sk;
	struct build *b = bpf_map_lookup_elem(&builds, &key);
	if (b)
		end_work(key, b);
	bpf_map_delete_elem(&posts, &key);
	return 0;
}

/* Finds whom Docker's service is downloading or uploading for: certain if everything it
 * works on now is for one step. */
static __always_inline __u32 transfer_for(struct task_struct *t, __u64 bytes, struct ckey *k)
{
	char comm[16];
	BPF_CORE_READ_STR_INTO(&comm, t, group_leader, comm);
	struct sole s = { .found = none_found };
	if (COMM_IS(comm, "buildkitd")) {
		s.server = mnt_ns(t);
		k->via = VIA_BUILDKITD;
	} else if (COMM_IS(comm, "dockerd")) {
		k->via = VIA_DOCKERD;
	} else {
		return 0;
	}
	bpf_for_each_map_elem(&builds, find_build, &s, 0);
	if (s.shared)
		add(&shared_bytes, bytes);
	if (s.shared || !s.o.tag) {
		k->via = 0;
		return 0;
	}
	k->p = s.o.client;
	if (s.clients) {
		struct pkey any = { .pad = s.o.tag };
		k->p = any;
	}
	return s.o.tag;
}

static __always_inline void count_tcp(struct sock *sk, __u64 bytes, bool rx)
{
	struct task_struct *t = bpf_get_current_task_btf();
	struct ckey k = { .p = key_of(t) };
	bool local = false;
	if (sk->__sk_common.skc_family == AF_INET) {
		k.addr[2] = bpf_htonl(0xffff);
		k.addr[3] = sk->__sk_common.skc_daddr;
	} else {
		BPF_CORE_READ_INTO(&k.addr, sk, __sk_common.skc_v6_daddr.in6_u.u6_addr32);
		local = !k.addr[0] && !k.addr[1] && !k.addr[2] && k.addr[3] == bpf_htonl(1);
	}
	if (!k.addr[0] && !k.addr[1] && k.addr[2] == bpf_htonl(0xffff) && (bpf_ntohl(k.addr[3]) >> 24) == 127)
		local = true;
	if (!local)
		local = to_container(sk, !k.addr[0] && !k.addr[1] && k.addr[2] == bpf_htonl(0xffff));
	k.port = bpf_ntohs(sk->__sk_common.skc_dport);

	struct tinfo *ti = bpf_task_storage_get(&tasks, t, 0, 0);
	__u32 tag = ti ? ti->tag : 0;
	struct stat *a, *b;
	__u32 other = !tag ? transfer_for(t, bytes, &k) : 0;
	if (other) {
		tag = other;
		b = bpf_map_lookup_elem(&procs, &k.p);
	} else {
		b = proc_stat(t, tag);
	}
	a = tag_stat(tag);
	if (a)
		add(rx ? (local ? &a->rx_local : &a->rx) : (local ? &a->tx_local : &a->tx), bytes);
	if (b)
		add(rx ? (local ? &b->rx_local : &b->rx) : (local ? &b->tx_local : &b->tx), bytes);
	if (local || (daemon_mode && (!tag || !a))) /* nobody would remove what comes after the job's end */
		return;

	__u64 now = bpf_ktime_get_ns();
	struct conn *c = bpf_map_lookup_elem(&conns, &k);
	if (!c) {
		struct conn init = { .first = now };
		bpf_map_update_elem(&conns, &k, &init, BPF_NOEXIST);
		c = bpf_map_lookup_elem(&conns, &k);
		if (!c) {
			add(&lost_conns, 1);
			return;
		}
	}
	add(rx ? &c->rx : &c->tx, bytes);
	c->last = now;
}

/* tcp_cleanup_rbuf would see both of these, but kernels built with Clang, such
 * as GitLab.com's, inline it. Then it never runs. These are only called from
 * other files. */
SEC("fexit/tcp_recvmsg")
int on_tcp_recv(unsigned long long *ctx)
{
	int flags, ret;
	/* The result comes after the arguments. The barriers stop the compiler from merging
	 * the reads into one whose place it computes, which verifiers refuse. */
	if (recv_args == 6) {
		flags = ctx[4];
		ret = ctx[6];
		barrier_var(flags);
		barrier_var(ret);
	} else if (recv_args == 5) {
		flags = ctx[3];
		ret = ctx[5];
		barrier_var(flags);
		barrier_var(ret);
	} else {
		flags = ctx[3];
		ret = ctx[4];
	}
	if (ret > 0 && !(flags & (MSG_PEEK | MSG_ERRQUEUE)))
		count_tcp((struct sock *)ctx[0], ret, true);
	return 0;
}

SEC("fexit/tcp_splice_read")
int BPF_PROG(on_tcp_splice, struct socket *sock, void *ppos, void *pipe, __u64 len, unsigned int flags, long ret)
{
	if (ret > 0)
		count_tcp(sock->sk, ret, true);
	return 0;
}

SEC("fexit/tcp_sendmsg")
int BPF_PROG(on_tcp_send, struct sock *sk, struct msghdr *msg, __u64 size, int ret)
{
	if (ret > 0)
		count_tcp(sk, ret, false);
	return 0;
}

/* DNS answers, copied to the agent to map addresses to names. */
SEC("cgroup_skb/ingress")
int on_ingress(struct __sk_buff *skb)
{
	__u8 b0, proto;
	__u16 sport;
	__u32 off;
	if (bpf_skb_load_bytes(skb, 0, &b0, 1))
		return 1;
	if (b0 >> 4 == 4) {
		if (bpf_skb_load_bytes(skb, 9, &proto, 1))
			return 1;
		off = (b0 & 15) * 4;
	} else {
		if (bpf_skb_load_bytes(skb, 6, &proto, 1))
			return 1;
		off = 40;
	}
	if (proto != 17 || bpf_skb_load_bytes(skb, off, &sport, 2) || sport != bpf_htons(53))
		return 1;
	off += 8;
	__u32 len = skb->len;
	if (len <= off)
		return 1;
	len -= off;
	if (len > DNS_LEN)
		len = DNS_LEN;
	struct ev_dns *e = RESERVE(struct ev_dns);
	if (!e)
		return 1;
	__builtin_memset(&e->h, 0, sizeof(e->h));
	e->h.type = EV_DNS;
	e->h.ts = bpf_ktime_get_ns();
	/* It is in these bounds already, but verifiers before Linux 6.8 or so can't tell. */
	barrier_var(len);
	len = ((len - 1) & (DNS_LEN - 1)) + 1;
	e->len = len;
	if (bpf_skb_load_bytes(skb, off, e->data, len)) {
		bpf_ringbuf_discard(e, 0);
		return 1;
	}
	bpf_ringbuf_submit(e, 0);
	return 1;
}
