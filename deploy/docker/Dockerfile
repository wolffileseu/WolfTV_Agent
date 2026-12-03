# WolfTV headless: Xvfb + OpenGL + the WolfTV client + the agent, streaming
# with ffmpeg (no OBS). See README "Docker". Without a GPU everything runs on
# the CPU (Mesa llvmpipe, x264); with /dev/dri (Intel/AMD) or an NVIDIA GPU
# passed in, ET renders through VirtualGL and ffmpeg encodes on the GPU.
FROM debian:trixie-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl tini xvfb x11-apps libgl1-mesa-dri ffmpeg pulseaudio fonts-dejavu-core \
      libgl1 libegl1 libx11-6 libxext6 libasound2t64 libpulse0 libwayland-client0 libxkbcommon0 \
      mesa-va-drivers intel-media-va-driver vainfo libglu1-mesa libxv1 libxtst6 \
 && rm -rf /var/lib/apt/lists/*

# VirtualGL (GPU rendering without a monitor), official .deb
RUN set -e; arch=$(dpkg --print-architecture); \
    url=$(curl -fsSL https://api.github.com/repos/VirtualGL/virtualgl/releases/latest \
          | grep -o "https://[^\"]*/virtualgl_[^\"]*_${arch}\.deb" | head -1); \
    if [ -n "$url" ]; then curl -fsSL -o /tmp/vgl.deb "$url" \
      && apt-get update && apt-get install -y --no-install-recommends /tmp/vgl.deb \
      && rm -rf /tmp/vgl.deb /var/lib/apt/lists/*; \
    else echo "VirtualGL not available for $arch -- CPU rendering only"; fi

# NVIDIA Container Toolkit: hand in OpenGL/EGL (graphics) and NVENC (video)
ENV NVIDIA_DRIVER_CAPABILITIES=all

# latest agent release, verified against its SHA256SUMS. The ADD of the
# release info makes Docker rebuild this step when a new release is out
# (instead of reusing a cached older agent).
ARG AGENT_RELEASE=latest
ADD https://api.github.com/repos/wolffileseu/WolfTV_Agent/releases/latest /tmp/agent-release.json
RUN set -e; \
    base=https://github.com/wolffileseu/WolfTV_Agent/releases; \
    if [ "$AGENT_RELEASE" = latest ]; then url=$base/latest/download; else url=$base/download/$AGENT_RELEASE; fi; \
    cd /tmp && curl -fsSLO $url/wolftv-agent && curl -fsSLO $url/SHA256SUMS \
    && grep ' wolftv-agent$' SHA256SUMS | sha256sum -c - \
    && install -m 0755 wolftv-agent /usr/local/bin/wolftv-agent && rm -f wolftv-agent SHA256SUMS agent-release.json

COPY entrypoint.sh /usr/local/bin/wolftv-entrypoint
RUN chmod 0755 /usr/local/bin/wolftv-entrypoint

# /data: client, config.json, logs, demos (keep it)   /paks: pak0-2.pk3 (read-only)
VOLUME ["/data"]
EXPOSE 8788
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/wolftv-entrypoint"]
