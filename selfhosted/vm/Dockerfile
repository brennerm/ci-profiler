FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends qemu-system-x86 qemu-utils cloud-image-utils iptables openssh-client && rm -rf /var/lib/apt/lists/*
COPY start.sh /start.sh
CMD ["/start.sh"]
