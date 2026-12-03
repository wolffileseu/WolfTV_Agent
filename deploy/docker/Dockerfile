# WolfTV headless: Xvfb + software OpenGL + the WolfTV client + the agent,
# streaming with ffmpeg (no OBS). See README "Docker".
FROM debian:trixie-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl tini xvfb x11-apps libgl1-mesa-dri ffmpeg \
      libgl1 libegl1 libx11-6 libxext6 libasound2t64 libpulse0 libwayland-client0 libxkbcommon0 \
 && rm -rf /var/lib/apt/lists/*

# latest agent release, verified against its SHA256SUMS
ARG AGENT_RELEASE=latest
RUN set -e; \
    base=https://github.com/wolffileseu/WolfTV_Agent/releases; \
    if [ "$AGENT_RELEASE" = latest ]; then url=$base/latest/download; else url=$base/download/$AGENT_RELEASE; fi; \
    cd /tmp && curl -fsSLO $url/wolftv-agent && curl -fsSLO $url/SHA256SUMS \
    && grep ' wolftv-agent$' SHA256SUMS | sha256sum -c - \
    && install -m 0755 wolftv-agent /usr/local/bin/wolftv-agent && rm -f wolftv-agent SHA256SUMS

COPY entrypoint.sh /usr/local/bin/wolftv-entrypoint
RUN chmod 0755 /usr/local/bin/wolftv-entrypoint

# /data: client, config.json, logs, demos (keep it)   /paks: pak0-2.pk3 (read-only)
VOLUME ["/data"]
EXPOSE 8788
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/wolftv-entrypoint"]
