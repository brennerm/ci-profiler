# Limits

- The CPU use of Docker's own services, such as for unpacking images, shows as "not matched". Their disk use only counts for the whole machine.
- What Docker downloads or uploads is left out while it pulls or builds for several steps or jobs at once. The report says how much that was.
- Docker's service also fetches a little for itself, such as signature data (tens of kB), which can count for a step that pulls at that moment.
- If something outside the job pulls images through Docker's TCP port or a tool the profiler can't see, its bytes may count for a step that pulls at the same moment. The report warns if a pull's bytes don't fit the size of its layers.
- Commands of image builds are left out if several steps or jobs build with the same builder at the same time, because nobody can tell them apart from outside. The report says so.
- Images built with `DOCKER_BUILDKIT=0`, and containers started through a Docker API over TCP, aren't matched.
- Memory per step is what its processes hold themselves, in memory or in swap, without files. Pages that forked processes share count more than once. If the whole VM runs out of memory and dies, there is no report.
- Swap use is only known for the whole machine, and leaves out what stayed in memory with zswap. What a step's processes read back from swap also counts as its disk reads, and waiting for that as "Waiting for disk".
- Disk reads leave out what was already in memory. Writes count when a program makes them, not when they reach the disk.
- Downloads and uploads cover TCP only, not HTTP/3.
- The speed of a download is an average over the samples in which its step received data. It includes connecting and short waits for the server, so small downloads look slower than the network is. So do downloads from one host while the same step also downloads from others. The speed of an image pull is the compressed size of its layers over the time in which Docker downloaded them, without layers that Docker gave no size for.
- "Busy", "Network" and so on are estimates: each sample of a step gets one label.
- The package cache of an install command such as `npm ci` counts as warm if each run downloaded less than 500 kB. So a cold install of a few small packages also does. One with a warm cache doesn't if an install script downloads more, or if the tool asks the registry about many packages: `pip install` from about 400, `uv pip install` from about 150, and `npm install` without a lockfile from about 750. If a cache action restored the packages, that download is in its own step. Installs inside other commands, such as `make`, aren't labelled.
