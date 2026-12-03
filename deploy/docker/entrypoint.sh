#!/bin/sh
# First start: downloads the client into /data, copies the game data from
# /paks and writes /data/agent/config.json (token printed below). Later
# starts: updates the client if there is a newer release, keeps the config.
set -e
RES="${WOLFTV_RESOLUTION:-720p}"
case "$RES" in
  1080p) SCREEN=1920x1080x24 ;;
  *)     SCREEN=1280x720x24 ;;
esac
TOKEN="${WOLFTV_TOKEN:-}"
[ -z "$TOKEN" ] && [ -n "${WOLFTV_TOKEN_FILE:-}" ] && [ -r "$WOLFTV_TOKEN_FILE" ] && TOKEN=$(cat "$WOLFTV_TOKEN_FILE")
wolftv-agent setup --docker --dir /data --paks /paks --resolution "$RES" --display :140 \
  ${TWITCH_STREAM_KEY:+--stream-key "$TWITCH_STREAM_KEY"} ${TOKEN:+--token "$TOKEN"}

rm -f /tmp/.X140-lock /tmp/.X11-unix/X140
Xvfb :140 -screen 0 "$SCREEN" -nolisten tcp &
sleep 1

# The agent restarts itself (update, /restart) by exiting: this loop brings
# it back, and ET / ffmpeg keep running in between (the new agent adopts them).
export DISPLAY=:140 SDL_AUDIODRIVER=dummy WTV_SUPERVISOR=docker
cd /data/agent
while true; do
  ./wolftv-agent config.json || true
  sleep 2
done
