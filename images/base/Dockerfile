# cloudex-base: the default sandbox image (linux/amd64, linux/arm64). Keep it
# small: the container disk is 20 GB on standard-4 and the image comes out of that.
# Base pinned by digest (2026-11-20); update together with the tag.
FROM ubuntu:24.04@sha256:261d8cb462e9e7dba34577fd5e443220b1d9cc650157958bbab4523a5c5124e2

ARG TARGETARCH
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl wget git openssh-server sudo tmux rsync jq unzip zip less \
      vim build-essential pkg-config python3 python3-pip python3-venv procps \
      iproute2 iputils-ping dnsutils htop file xz-utils zstd squashfs-tools pv \
      libnss-myhostname bubblewrap \
  && rm -rf /var/lib/apt/lists/*

# Node 22 for the agent CLIs.
RUN curl -fsSL https://deb.nodesource.com/setup_22.x | bash - \
  && apt-get install -y --no-install-recommends nodejs \
  && rm -rf /var/lib/apt/lists/*

# Docker Engine. The guest has no iptables, so containers use --network=host.
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
  && install -m 0755 -d /etc/apt/keyrings \
  && curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc \
  && echo "deb [arch=${arch} signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable" \
       > /etc/apt/sources.list.d/docker.list \
  && apt-get update && apt-get install -y --no-install-recommends \
       docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin \
  && rm -rf /var/lib/apt/lists/*

# GitHub CLI, so agents can open pull requests. It and git (through Cloudex's
# credential helper) use GH_TOKEN or GITHUB_TOKEN from the sandbox's env.
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
  && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
  && chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg \
  && echo "deb [arch=${arch} signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
       > /etc/apt/sources.list.d/github-cli.list \
  && apt-get update && apt-get install -y --no-install-recommends gh \
  && rm -rf /var/lib/apt/lists/*

# Agent CLIs, pinned to the versions a release was verified with: cloudex
# agents reads their JSON output. Users sign in once inside the sandbox; the
# login survives stop and resume. They can't update themselves (the npm prefix
# is root's), so Claude Code's updater is off rather than failing on every start.
RUN npm install -g @anthropic-ai/claude-code@2.1.318 @openai/codex@0.166.0 && npm cache clean --force \
  && printf 'DISABLE_AUTOUPDATER=1\nOPENCODE_DISABLE_AUTOUPDATE=1\n' >> /etc/environment \
  && printf 'export DISABLE_AUTOUPDATER=1 OPENCODE_DISABLE_AUTOUPDATE=1\n' > /etc/profile.d/cloudex-agents.sh

# OpenCode from its release, checked against the release's digest: the npm
# package installs the binary in a postinstall script, which is how it failed
# in this image before.
ARG OPENCODE_VERSION=2.2.5
ARG OPENCODE_SHA256_AMD64=09f44302c10fd036912f59c81fd1aef5df45dd06f649197f9dfc9bbe2a79614e
ARG OPENCODE_SHA256_ARM64=5a528f42caf576c6cdece6a191eb273d3db54effa5518e0402684d8f8026aeb6
RUN arch="${TARGETARCH:-$(dpkg --print-architecture)}" \
  && case "$arch" in \
       amd64) oc_arch=x64; oc_sha="$OPENCODE_SHA256_AMD64" ;; \
       arm64) oc_arch=arm64; oc_sha="$OPENCODE_SHA256_ARM64" ;; \
       *) echo "unsupported arch: $arch" >&2; exit 1 ;; \
     esac \
  && curl -fsSL -o /tmp/opencode.tgz "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/opencode-linux-${oc_arch}.tar.gz" \
  && echo "${oc_sha}  /tmp/opencode.tgz" | sha256sum -c - \
  && tar xzf /tmp/opencode.tgz -C /usr/local/bin opencode && chmod 755 /usr/local/bin/opencode && rm /tmp/opencode.tgz \
  && opencode --version

# The sandbox user is uid 1000 (the API execs as 1000:1000), so drop the
# image's stock ubuntu user, which holds that id. sshd ends sessions whose
# client hasn't answered for 3 minutes. The host keys openssh-server made
# while installing go: each sandbox makes its own when it first boots.
RUN userdel -r ubuntu 2>/dev/null; useradd -m -u 1000 -s /bin/bash -G sudo,docker cloudex \
  && echo 'cloudex ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/cloudex \
  && rm -f /home/cloudex/.bash_logout /etc/ssh/ssh_host_* \
  && mkdir -p /run/sshd \
  && sed -i 's/^#\?PasswordAuthentication .*/PasswordAuthentication no/' /etc/ssh/sshd_config \
  && printf 'ClientAliveInterval 30\nClientAliveCountMax 6\n' > /etc/ssh/sshd_config.d/cloudex.conf

COPY entrypoint.sh /usr/local/bin/cloudex-entrypoint
COPY bin/ /usr/local/bin/

# Last: the list of the image's files, which named saves are compared with, so
# that a save holds only what a sandbox changed. Images built FROM this one
# should run it again as their own last step.
RUN cloudex-files baseline

ENTRYPOINT ["/usr/local/bin/cloudex-entrypoint"]
