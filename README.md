<p align="center">
  <img src="docs/assets/wolftv-logo.png" alt="WolfTV — Powered by Wolffiles.eu" width="520">
</p>

<h1 align="center">WolfTV Agent</h1>

<p align="center">
  <a href="https://github.com/wolffileseu/WolfTV_Agent/releases/latest"><img src="https://img.shields.io/github/v/release/wolffileseu/WolfTV_Agent?sort=semver" alt="Release"></a>
  <a href="https://github.com/wolffileseu/WolfTV_Agent/actions/workflows/release.yml"><img src="https://github.com/wolffileseu/WolfTV_Agent/actions/workflows/release.yml/badge.svg" alt="Build"></a>
  <img src="https://img.shields.io/badge/go-1.23-00ADD8?logo=go&logoColor=white" alt="Go 1.23">
  <img src="https://img.shields.io/badge/platform-windows%20%7C%20linux-lightgrey" alt="Platforms">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-green" alt="License: MIT"></a>
</p>

**The control agent for WolfTV** — an automated, unattended 24/7 spectator
broadcast for *Wolfenstein: Enemy Territory*. It runs on the streaming machine,
supervises a patched ET client and OBS, directs the camera, airs slow-motion
replays, and exposes a small HTTP API for the
[WolfTV panel](https://github.com/wolffileseu/WolfTV_Web).

```mermaid
flowchart LR
    Panel["Panel / overlay"] -- "HTTP + token" --> Agent
    Agent -- "TCP pipeline" --> Live["ET client<br/>(live)"]
    Agent -- "TCP pipeline" --> Replay["ET client<br/>(replay)"]
    Agent -- "obs-websocket" --> OBS
    Agent -. "Helix API" .-> Twitch
    Live --> Server["game server"]
    OBS --> Stream(("stream"))
```

One Go binary, Windows and Linux, no runtime dependencies.

<p align="center">
  <a href="https://wolffileseu.github.io/WolfTV/assets/shots/stream.webp"><img src="https://wolffileseu.github.io/WolfTV/assets/shots/stream.webp" alt="The broadcast the agent streams: overlay with server, map and player, a second camera angle as picture in picture" width="720"></a><br>
  <sub>The agent's own stream (no OBS): overlay, camera angle on air, a second angle as picture in picture.
  Panel pictures: <a href="https://wolffileseu.github.io/WolfTV/#tour">installation guide</a>.</sub>
</p>
<p align="center">
  <a href="https://wolffileseu.github.io/WolfTV/assets/shots/angles.webp"><img src="https://wolffileseu.github.io/WolfTV/assets/shots/angles.webp" alt="Panel: the agent's camera angles" width="49%"></a>
  <a href="https://wolffileseu.github.io/WolfTV/assets/shots/agent.webp"><img src="https://wolffileseu.github.io/WolfTV/assets/shots/agent.webp" alt="Panel: agent version, update and health of every loop" width="49%"></a>
</p>

## Contents

- [Features](#features)
- [Quick start](#quick-start)
- [Console commands](#console-commands) — type into the agent window
- [HTTP API](#http-api)
- [Configuration](#configuration)
- [Stream quality and GPU](#stream-quality-and-gpu) — 480p…2160p from the panel, any GPU or none, Windows and Linux
- [Reliability](#reliability) — hang protection, crash restart, autostart, log rotation
- [Alerts (Discord)](#alerts-discord) · [Self-update](#self-update)
- [Camera angles](#camera-angles) — 2–4 cameras on the same server, hard cuts, picture in picture
- [RTCW](#rtcw) — the WolfTV RTCW client (iortcw), `game: rtcw`
  · [TrueCombat:Elite](#truecombatelite-and-a-third-camera-on-the-same-pc) — third camera on one PC, own exe name
- [TV servers (ETLTV)](#tv-servers-etltv) — broadcast from an ET:Legacy TV server, no player slots on the game server
- [Replay cinema](#replay-cinema) — two-instance model, auto-director
- [PK3 cleanup on rotation](#pk3-cleanup-on-rotation)
- [Twitch integration](#twitch-integration) · [Chat bridge](#chat-bridge) — game ⇄ panel ⇄ Twitch chat
- [Building & releasing](#building--releasing)
- [Platform notes](#platform-notes) · [Security](#security) · [License](#license)

## Features

- **Broadcast control** — launches and supervises ET, joins and switches
  servers seamlessly over the pipeline (`connect`, no restart), starts/stops the
  OBS stream and cuts scenes.
- **Auto-director** — follows the player with the most recent-kill *heat*, so
  the camera is already on whoever makes the next multikill; humans win ties.
- **Camera angles** — up to four cameras on the same server for one
  broadcast; the director hard-cuts to the camera that already follows the
  action, the others wait on the next-hottest players; picture in picture
  with the agent's own stream.
- **Replay cinema** — a second, non-streaming ET instance plays the recorded
  demo around a highlight in slow motion while the live instance keeps
  streaming; optionally fully automatic, cut on a lull like a sports broadcast.
- **Never hangs** — every pipe, OBS and HTTP operation has a deadline; a hung
  ET is detected, killed and relaunched; an internal liveness watchdog dumps
  all goroutines and exits for the supervisor if a core loop ever stalls.
- **Self-healing** — watchdog relaunches a dead/frozen/disconnected client,
  switches away from unreachable servers, re-adopts a running ET across agent
  restarts, recovers from panics with a detailed crash report.
- **Audio guard** — watches the stream's audio level (in OBS, or without OBS
  in the agent's own ffmpeg) and sends `snd_restart` on silence; checks the
  Windows default playback device.
- **Without OBS** — streams with ffmpeg to Twitch, YouTube, Kick or any RTMP(S)
  server (target and key set in the panel), overlay, standby picture,
  replays and a live preview — on a headless Linux server or in Docker.
- **Live config** — `/reload` applies most settings without a restart;
  `/restart` re-execs the agent while the broadcast keeps running.
- **Console commands** — type `status`, `follow 3`, `exec snd_restart`,
  `switch <ip:port>` … straight into the agent window; the window title shows
  the live state (`LIVE | oasis @ 1.2.3.4:27960 | streaming`).
- **Discord alerts** — crash, hung ET, stream/OBS/audio outages (after a
  grace period, with a "recovered" message), updates; plus a daily summary.
- **Self-update** — checks GitHub for new releases; `update install` downloads,
  verifies the SHA-256 checksum, self-tests and swaps the binary while ET keeps
  running. Optional fully automatic mode.
- **Bounded log** — the log file rotates by size and never fills the disk.
- **Backup / restore** — the panel saves the agent's settings with its own
  database and puts them back (new machine, lost Docker volume).
- **Twitch** — automatic clips of big moments, viewer vote for the next
  server (`!vote 2` in the chat), viewer count for the panel's statistics.
- **Extras** — Twitch title + stream markers, per-rotation pk3 cleanup,
  CPU/RAM/GPU/disk/network stats, preview screenshots.

## Quick start

1. **Download** `wolftv-agent.exe` (Windows) or `wolftv-agent` (Linux) from the
   [latest release](https://github.com/wolffileseu/WolfTV_Agent/releases/latest)
   into the install directory, e.g. `C:\wolffiles_agent`.
2. **Configure:** copy [`config.example.json`](config.example.json) (Windows)
   or [`config.example.linux.json`](config.example.linux.json) (Linux) to
   `config.json` — or just start the agent once: it writes an OS-specific
   template and exits — and set at least `token` (long random string, shared with the
   panel), `et_path`, `obs_password` and the scene names. Keys starting with
   `_comment` are documentation and ignored.
3. **Run** it next to `config.json`:
   ```sh
   wolftv-agent.exe            # Windows
   ./wolftv-agent              # Linux
   wolftv-agent --version      # prints e.g. v1.2.0
   ```
4. **Autostart** on Windows: see [Autostart](#autostart-windows-task-scheduler).
5. **Point the panel** at `http://<host>:8788` with the same token.

**Requirements:** OBS 28+ (obs-websocket built in), the patched WolfTV /
ET:Legacy client that speaks the WTV pipeline protocol, and an audio loopback
(e.g. VB-CABLE) if you use the silence monitor.

## Console commands

The agent window is a small command line: type a command after the `> `
prompt and press Enter. The prompt always stays at the bottom — log lines that
arrive while you type are printed *above* it and your half-typed command is
redrawn below, never torn apart. **Up/Down** recall earlier commands,
**Backspace** deletes, **Ctrl+U** clears the line.
Every command runs through the same handler as the matching HTTP call (same
checks, same log lines) on its own goroutine, so a slow `switch` never blocks
the agent; each typed line is logged as `console: > …`.

| Command | Does |
|---|---|
| `status` | broadcast, server/map, pipeline, OBS, audio, loop health |
| `players` | roster of the current server (`<- camera` marks the followed one) |
| `follow <slot>` | point the camera at a player slot |
| `exec <command>` | send a console command to the live ET (`exec snd_restart`) |
| `scene live\|replay\|standby` | switch the OBS scene |
| `switch <ip:port> [...]` / `start <ip:port> [...]` | switch server / launch and stream |
| `stop yes` | stop ET and the stream (needs the `yes`) |
| `replay stop` | abort a running replay |
| `reload` / `restart` | re-read `config.json` / re-exec the agent (ET keeps running) |
| `log [n]` | last *n* log lines |
| `update` / `update install` | check GitHub for a newer release / install it ([Self-update](#self-update)) |
| `alert test` | post a test message to the alert webhook |
| `twitch login` | connect Twitch: opens the browser, catches the answer on `localhost:3000`, applies it live |
| `version`, `help` | |

The **window title** always shows the current state, e.g.
`WolfTV Agent v1.2.0 | LIVE | oasis @ 1.2.3.4:27960 | streaming` — also handy
in the taskbar. On Windows the `.exe` carries the WolfTV icon, and the agent
puts it on its console window and taskbar button too (otherwise a window started through
`cmd.exe` shows the cmd icon; Windows Terminal draws its own tab icons). Text can still be
copied via *Alt+Space → Edit → Mark* (QuickEdit is off, see
[Hang protection](#hang-protection)). On Linux the commands work when the agent
runs in a terminal; as a service without a terminal they are simply off. If
the console refuses raw input mode, the agent falls back to plain line input.

## HTTP API

Every endpoint requires `Authorization: Bearer <token>`. Normal routes answer
within `http_handler_timeout_sec` (default 10 s) or return `503`; `/start`,
`/switch` and `/stop` may take up to 3 minutes.

| Endpoint | Method | Purpose |
|---|---|---|
| `/start` | POST | launch ET, join the best server, start streaming — a **manual start is always clean**: any running ET (live, replay, strays) is ended first |
| `/switch` | POST | switch to another server (seamless via pipeline) |
| `/stop` | POST | stop ET and the stream (optionally kill OBS) |
| `/status` | GET | ET / OBS / pipeline / audio / liveness status + telemetry |
| `/system` | GET | CPU / RAM / GPU / disk / network throughput |
| `/players` | GET | live roster (slot, team, ping, bot, current) + `slots_reliable` (`false` when the client could not anchor the slot numbers; `/follow` then follows the name it listed at that slot) |
| `/follow` | POST | point the camera at a player slot |
| `/exec` | POST | send a console command to the live client |
| `/flag?team=axis\|allies` | GET | the game's own team flag (`gfx/limbo/flag_*.tga` from `etmain/pak0.pk3` under `fs_basepath`, the folder of `et_path` or `fs_homepath`) as PNG -- the panel overlay's name bar; read from the player's own game data, never shipped with WolfTV |
| `/events` | GET | live feed: kills (a team kill is marked `team_kill` and never counts for a multikill highlight or the director's heat), highlights, demo segments |
| `/scene` | GET/POST | read / switch the OBS program scene; without OBS the agent's own live / replay / standby picture |
| `/stream/config` | GET/POST | stream quality: resolution, fps, bitrate, encoder, x264 preset, GPU rendering — applied live, kept in `stream.json` ([details](#stream-quality-and-gpu)) |
| `/stream/hw` | GET | detected GPUs and usable encoders; `?refresh=1` tests again (a few seconds) |
| `/preview` | GET | JPEG still of what is on air (`?width=`, default 960): the OBS program scene, or without OBS the agent's own picture with overlay; `?angle=k` one camera angle (OBS: its scene) |
| `/stream/target` | GET/POST | where the stream goes: Twitch / YouTube / Kick / any RTMP(S) server + stream key, set from the panel ([details](#stream-target-from-the-panel)) |
| `/log` | GET | tail the agent log (`?lines=N`, max 2000) |
| `/reload` | POST | re-read `config.json` live |
| `/restart` | POST | re-exec the agent; the live ET keeps running |
| `/angles` | GET/POST | camera angles: status; POST `{"program":k}` cuts angle k on air, `{"pip":k}` (0 = off) picture in picture, `{"angle":k,"slot":n}` points angle k at a player ([details](#camera-angles)) |
| `/angles/config` | GET/POST | number of angles, director cuts, picture in picture (corner, size) — kept in `angles.json` |
| `/backup` | GET | tar.gz of the settings files (see [Backup and restore](#backup-and-restore)) |
| `/backup/restore` | POST | body: such a tar.gz; writes the files back and restarts; `?config=0` leaves `config.json` alone |
| `/replay/segments` | GET | recorded demo segments + their highlights |
| `/replay` | POST | air a demo segment around a highlight |
| `/replay/stop` | POST | abort a replay, cut back to live |
| `/replay/status` | GET | current replay phase |
| `/director/config` | GET/POST | read / live-update the auto-director |
| `/director/status` | GET | what the auto-director is considering |
| `/twitch/status` | GET | Twitch auth / title / marker state, connected login and scopes, `live` + `viewers` (polled every 60 s) |
| `/twitch/clips` | GET/POST | automatic clips: settings and the last 100 clips ([details](#automatic-clips)) |
| `/vote`, `/vote/cast`, `/vote/end` | GET/POST | viewer vote for the next server ([details](#viewer-vote)) |
| `/twitch/auth/url` | GET | authorize URL for the panel's *Connect with Twitch* (`?redirect_uri=`) |
| `/twitch/auth` | POST | finish the connect: `{"code","state","redirect_uri"}` → token exchanged, stored, applied live |
| `/twitch/auth/app` | POST | store Twitch client ID / secret `{"client_id","client_secret"}` |
| `/chat` | GET | merged chat (game, panel, Twitch) after `?since=<seq>` + bridge state |
| `/chat/say` | POST | say a panel message into the game `{"source":"web","name":"","text":""}` |
| `/chat/config` | GET/POST | read / live-update the chat bridge (`chat.json`) |
| `/update` | GET | current / latest version (`?check=1` asks GitHub now) |
| `/update/install` | POST | download, verify, install the latest release and restart |
| `/alerts/test` | POST | post a test message to the alert webhook |

`/start` and `/switch` take `{"servers":["ip:port", ...], "password":"", "overlay_url":""}`;
the first reachable (and, with `skip_empty`, non-empty) server wins.

**Password-protected servers:** `password` is the server's join password
(`g_password`; on a TV server its viewer password). Printable ASCII, at most
64 characters, without `"`, `;` or `\` (400 otherwise). It never goes on the
ET command line (anyone on the machine can read that in the process list):
a fresh ET starts without `+connect` and joins with `password "…";connect …`
over its pipe as soon as the client says hello; a running ET switches over
the pipe the same way. The camera angles join the same way. The agent keeps
the password for reconnects, watchdog relaunches and restarts
(`live-state.json`, 0600); a switch to a server without password clears it.
Only without a pipe (`pipe_addr` empty) it falls back to `+password` on the
command line.

<details>
<summary><b><code>/status</code> fields</b></summary>

| field | meaning |
|---|---|
| `agent_version` | version of the running binary |
| `et_running`, `adopted`, `uptime_sec` | live ET process state (`adopted` = inherited across an agent restart) |
| `server`, `watchdog`, `pipeline`, `telemetry`, `following`, `client_version` | what the live instance is doing; `following` is the name of the player on air (with camera angles: the angle on air's player, empty in free cam); `telemetry.following` is the client's raw report (often the slot number given to `follow`) |
| `on_air_slot`, `on_air` | the slot the camera on air shows (`-1` = free cam) and, from the player list (refreshed every 5 s in the background), `on_air` = `{slot, name, name_clean, team}` with `team` `axis`/`allies` -- the panel overlay's name bar; missing in free cam or while the list is unknown. The agent's own ffmpeg overlay writes `Following: <name> (Axis)` |
| `telemetry.speclock`, `telemetry.limbo` | from WolfTV clients newer than 1.7.3 / RTCW 1.0.3: `speclock` = teams locked from spectators while the camera is in free cam (bitmask, 1 = axis, 2 = allies; only when > 0); `limbo` = the followed player is in limbo, so the picture shows a teammate |
| `audio` | `{monitor, level, silent_sec, ok, default_device, device_ok}` |
| `obs_up`, `streaming`, `obs_checked_sec` | OBS state from the background poller and its age |
| `obs_enabled` | `false` when the agent runs without OBS |
| `stream` | ffmpeg stream (no OBS): `running`, `uptime_sec`, `restarts`, `last_error`, masked `target` |
| `liveness` | seconds since each core loop last ticked (`director`, `pipeline-live`, `pipeline-replay`, `watchdog`, `alerts`) |
| `pipe_hung_count`, `last_hung` | how often the live client was found hung, and the last reason |
| `console_dropped_lines` | console lines dropped because the console window was blocked (the log file has them) |
| `stale`, `stale_sec` | present only if the answer came from the cached snapshot |
| `last_crash` | `{time, subsystem, summary, report_file, restart_count}` |
| `update` | `{current, latest, available, mode, checked_at, url, installing, error}` |
| `alerts` | `{enabled, counters: {sent, failed, dropped}, events_today}` |

`/status` never waits on the pipeline or OBS: it answers in milliseconds even
while ET hangs.
</details>

## Configuration

Everything lives in `config.json` next to the binary;
[`config.example.json`](config.example.json) is the documented template. The
most important keys:

| key | default | |
|---|---|---|
| `listen` | `0.0.0.0:8788` | HTTP address |
| `token` | — | bearer token, ≥ 16 chars (use 32+) |
| `et_path`, `et_exe_name`, `et_args` | — / `wolftv.exe` | ET binary and launch args; pin every cvar the live instance depends on in `et_args`. New templates (game `et`) also set `b_backupcvars 0` (ETPro stops writing a new `etpro/cvar_backup<N>.cfg` whenever its `sv_cvar` check corrects a cvar), `snaps 40` and `rate 90000` (every snapshot the server sends; it clamps them to its own `sv_fps` / `sv_maxRate`). An existing `config.json` is not rewritten: add them yourself; camera angles and the replay instance get them whenever `et_args` lacks them |
| `game` | `et` | `et` = WolfTV ET client (also for ET mods like TrueCombat:Elite), `rtcw` = WolfTV RTCW client — see [RTCW](#rtcw) |
| `resolution` | — | `480p` / `540p` / `720p` / `900p` / `1080p` / `1440p` / `2160p`, see below; the panel overrides it |
| `obs_addr`, `obs_password`, `obs_path` | `localhost:4455` | obs-websocket; `obs_path` lets the agent launch OBS when its websocket does not answer. Since v1.15.1 it never starts a second OBS of the same `obs_path`: if that OBS already runs (launched by the agent, by hand or by an earlier agent run) it waits up to 60 s for the websocket and then reports "OBS runs but its websocket ... does not answer" -- check Tools -> WebSocket Server Settings there. Before, every failed switch could open one more OBS when `obs_args` has `--multi`. Typical causes of a websocket that does not answer although OBS runs: OBS started by hand without `--portable` (it then reads the other install's settings and listens on another port), the websocket server off or a wrong password, a dialog waiting at OBS start, or OBS busy for a few seconds; two `/start` calls at once used to launch two OBS. |
| `obs_args` | — | extra arguments when the agent launches OBS, e.g. `["--multi", "--portable"]` for a second OBS (ET + RTCW on one PC, see [RTCW](#rtcw)); with `--multi`, `kill_obs_on_stop` closes only the OBS this agent launched |
| `obs_enabled` | `true` | `false` = run without OBS (headless server, see below): when the agent streams it switches the picture itself, `/preview` grabs the agent's own picture; with `stream_url` the agent streams with ffmpeg; needs a restart |
| `scene_live`, `scene_replay`, `scene_standby` | `Live` | OBS scene names |
| `scene_angles` | `Live 2` … | OBS scenes of camera angle 2..4, see [Camera angles](#camera-angles) |
| `angle_pipe_base` | pipe port + 10 | first pipe port of the extra angle ETs (8800, 8801, 8802); restart to change |
| `pipe_addr` | — | live client control pipe (`cl_wtvPort`), e.g. `127.0.0.1:8790` |
| `dir_min_sec`, `dir_max_sec` | 120 / 300 | camera switch interval |
| `watch_interval_sec`, `tele_timeout_sec` | 60 / 30 | watchdog cadence; pipe silence that counts as a frozen client |
| `audio_input`, `audio_silence_sec`, `audio_autofix` | — / 30 / — | OBS input to watch for silence (without OBS the agent measures the stream's own sound); auto `snd_restart` |
| `pipe_timeout_sec` | 5 | deadline per pipe write / query round-trip |
| `pipe_keepalive_sec` | 15 | TCP keepalive on the pipe connections |
| `http_handler_timeout_sec` | 10 | max time for a normal HTTP route (restart to change) |
| `liveness_stall_sec` | 60 | a core loop silent this long → goroutine dump + exit 3 |
| `log_max_mb`, `log_keep` | 20 / 5 | rotate the log at this size, keep this many old files (restart to change) |
| `alert_webhook_url` … | off | Discord alerts, see [Alerts](#alerts-discord) |
| `update_mode`, `update_check_hours` | `notify` / 6 | see [Self-update](#self-update) |
| `replay_enabled` … | off | replay instance, see [Replay cinema](#replay-cinema) |
| `twitch_enabled` … | off | see [Twitch](#twitch-integration) |
| `rotate_pk3_clear` … | off | see [PK3 cleanup](#pk3-cleanup-on-rotation) |

### Resolution

Set `"resolution"` to a preset instead of hand-editing `r_mode` /
`r_customwidth` / `r_customheight`:

| preset | pixels |
|---|---|
| `480p` | 854×480 |
| `540p` | 960×540 |
| `720p` | 1280×720 |
| `900p` | 1600×900 |
| `1080p` | 1920×1080 |
| `1440p` | 2560×1440 |
| `2160p` | 3840×2160 |

Applied to **both** the live and the replay instance. Explicit `r_custom*` in
`et_args` wins (logged once); an unknown value warns and falls back to `1080p`;
empty leaves resolution to `et_args`. The panel (*System → Stream quality*)
changes it live — see [Stream quality and GPU](#stream-quality-and-gpu).

## Stream quality and GPU

One setting for every machine: with or without a graphics card, NVIDIA, Intel
(also an iGPU passed into a Proxmox VM) or AMD, Windows or Linux. The panel's
**System → Stream quality** card (or `POST /stream/config`) sets:

| setting | values | applied |
|---|---|---|
| resolution | `480p` `540p` `720p` `900p` `1080p` `1440p` `2160p` | live: ET gets the new size and a `vid_restart`; the agent's ffmpeg restarts; OBS gets the new canvas/output size |
| fps | 10–60 | live (ffmpeg restart; OBS video settings) |
| bitrate | 300–50000 kbit/s | live (ffmpeg); in OBS set it under Settings → Output |
| encoder | `auto`, `x264` (CPU), `nvenc` (NVIDIA), `vaapi` (Intel/AMD on Linux), `qsv` (Intel QuickSync on Windows), `amf` (AMD on Windows) | live (ffmpeg) |
| x264 preset | `ultrafast` … `medium` | live (ffmpeg, CPU encoder only) |
| GPU rendering | `auto`, `on`, `off` (Linux) | next ET start |

The values are kept in **`stream.json`** next to `config.json` and win over
`resolution` / `stream_*` / `stream_encoder` / `gpu_render` there.

**`auto` is tested, not guessed.** At start the agent lists the GPUs (Linux:
`/sys/class/drm`, NVIDIA via `nvidia-smi`; Windows: WMI) and lets ffmpeg
encode a few frames with each candidate encoder. `auto` takes the best one
that worked (NVENC → VA-API → QuickSync → AMF → x264); a chosen encoder that
does not work here falls back to x264 with a note in the log and the panel.
*Detect hardware again* re-runs the tests after adding a GPU or drivers.

**GPU rendering on a headless Linux box.** ET draws into Xvfb, which only
has software OpenGL. When a real GPU and VirtualGL are present (`gpu_render:
auto`), ET is started through `vglrun -d /dev/dri/cardN` (EGL — no X server
on the GPU, no monitor, no dummy plug): ET renders on the GPU, the frames land
in Xvfb, ffmpeg grabs them and encodes on the GPU too. `wolftv-agent setup`
installs VirtualGL and the VA-API drivers when it finds a GPU; the Docker
image has them. The NVIDIA driver itself is yours to install.

| machine | ET renders on | encoder (`auto`) | expected (only the CPU row is measured) |
|---|---|---|---|
| no GPU, 4 cores | CPU (Mesa llvmpipe) | x264 | 720p30 ([measured](#how-much-cpu--measured)) |
| Intel iGPU (Linux / Proxmox VM with GVT-g, SR-IOV or passthrough) | GPU (VirtualGL) | VA-API | 1080p60 |
| AMD GPU / APU (Linux) | GPU (VirtualGL) | VA-API | 1080p60 |
| NVIDIA (Linux, driver installed) | GPU (VirtualGL, EGL) | NVENC | 1440p60 |
| Windows, any GPU | the desktop's driver | OBS's encoder, or ffmpeg NVENC / QuickSync / AMF | what the card does |

**Windows without OBS.** `obs_enabled: false` plus `stream_url` works on
Windows too: ffmpeg (`ffmpeg_path`) grabs the ET window by its title
(`cl_wtvTitle`, gdigrab), records the sound from the virtual cable
(`audio_input`, see [Game sound](#game-sound-without-obs)) and encodes with the
chosen encoder. A Windows VM
needs a display (a virtual display driver, not an RDP session) for ET to
render.

**Proxmox.** Intel iGPU into a VM: GVT-g (up to 10th gen, `i915.enable_gvt=1`),
SR-IOV (11th gen+) or full PCI passthrough; then `/dev/dri/renderD128`
appears in the VM and `setup` picks it up. Docker: pass `/dev/dri`
(Intel/AMD) or the NVIDIA GPU (NVIDIA Container Toolkit) — see the comments in
`docker-compose.yml`.

### Live reconfiguration — `/reload`

`POST /reload` re-reads `config.json` and reports what took effect and what
still needs a restart:

```json
{ "ok": true,
  "changed": ["dir_min_sec", "scene_replay", "obs_password"],
  "needs_restart": ["listen", "et_args"] }
```

- **Applied live:** director timings, audio thresholds, scene names, OBS
  settings, watchdog and pipe timeouts, replay window defaults, Twitch title,
  pk3 rules, disk path, Discord alert settings (`alert_*`), `update_mode`,
  `update_check_hours`.
- **Needs a restart:** `listen`, `token`, `pipe_addr`, `replay_pipe_addr`,
  `et_path`, `et_exe_name`, `et_args`, `live_homepath`, `replay_enabled`,
  `resolution`, `log_file`, `log_max_mb`, `log_keep`,
  `http_handler_timeout_sec`, Twitch credentials.

A file that fails to parse or validate is rejected and the running config is
kept — the agent is never left half-configured.

### Agent restart — `/restart`

`POST /restart` spawns a fresh copy of the agent (same directory and
arguments) and exits. **The live ET keeps running**: the new process adopts it
through the control pipe and recovers the server pool, password and overlay
from `live-state.json` (written next to `config.json` on every deploy), so it
can keep — and if needed relaunch — the broadcast. It refuses with `409`
while a replay is in flight.

An adopted ET is watched exactly like a spawned one (by its pipe instead of a
process handle), after a ~15 s grace for the pipe to reattach. If it dies and
nothing was recoverable, the watchdog logs a loud error every cycle until a
panel `/start`.

After a restart, an update install or a crash re-exec the new process first
waits (up to 10 s) until the old one has released the HTTP port, i.e. has
exited: the ET client serves one agent connection at a time and replaces the
old one with every new connection, so probing while the predecessor is still
attached would knock both off the pipe. On startup, an ET that accepts the
probe but never answers (read timeout) is killed instead of adopted; an ET
that drops the probe at once is alive and busy with another agent, so the
probe is retried and the ET adopted — never killed. If the live pipe does
not answer at once after a restart or update, the agent tries 5 more seconds
and then keeps looking for 2 minutes (`adopt: … answers now -- taking it
over`) instead of leaving a running live ET unmanaged; a `/start` meanwhile
takes precedence. Camera angles taken over at startup are left alone for 30 s
until the live camera reports back. The late look never acts while a
`/start` or `/switch` is deploying.

**Pipe token** (WolfTV client 1.6+): the agent keeps a random token in
`pipe-token` (0600) next to `config.json` and gives it to every ET it starts
in the environment (`WOLFTV_PIPE_TOKEN` — not on the command line, which any
local user can read); it sends it in its hello. Then no other local program
can take a camera over or send it console commands. Older clients ignore it.
Not part of the backup: each machine has its own.

Console lines sent through `/exec` are logged with passwords masked
(`password`, `rcon_password`, `g_password`, … → `****`).

The same holds for **`update install`**: the updated agent adopts the running
live ET, the stream does not drop. A **replay ET** the old agent left behind
cannot be driven by the new one, so it is closed (polite `quit`, then by PID);
if OBS was still on the replay scene, the agent cuts back to live.

**Exactly one live ET and at most one replay ET.** An ET that is already
running is used, never duplicated: after a restart or update it is adopted and
counts as running everywhere — server switches go over its pipe, the director
drives it, the watchdog watches it. Right before the agent itself launches an
ET, whatever still holds that instance's pipe port is ended, and so is every
other ET process that belongs to neither instance (started by hand, left by an
older agent). A manual `/start` (panel *Start*, console `start`) begins from a
clean slate: all ET processes are ended first. Rotation and the panel use
`/switch`, which reuses the running ET. Do not run a second ET by hand on the
stream PC — the agent ends it.

**ET is killed by PID, never blindly by name.** Live and replay ET share one
executable name; every WolfTV client keeps its control pipe listening for its
whole life, so the agent identifies an instance — also one it did not start —
by the process listening on its pipe port (`/proc` on Linux,
`GetExtendedTcpTable` on Windows). Only if that lookup fails does it fall back
to a name sweep that spares the replay PID.

## Headless Linux server (no screen, no OBS) — `setup` and Docker

The agent and the WolfTV client run on a Linux server without a monitor or
GPU: the client draws into a virtual X screen (Xvfb, software OpenGL via
Mesa), and the agent streams that screen itself with **ffmpeg** (x264 →
RTMP/Twitch) — OBS would cost too much CPU there. No scenes and no overlay in
this mode; the sound is the game's own (see [Game sound](#game-sound-without-obs)).

### Game sound without OBS

A server has no sound card, so the agent brings one: a private **PulseAudio**
with one virtual sound card (null sink `wolftv`, socket `pulse/native` next
to `config.json`). The live ET plays into it (`SDL_AUDIODRIVER=pulseaudio`,
`s_initsound 1` — set by the agent at launch, whatever `et_args` say), ffmpeg
records its monitor and encodes AAC 160 kbit/s. PulseAudio is started
detached, so like ET and ffmpeg it keeps running through agent restarts and
updates. The replay ET stays silent (replays are not in an ffmpeg stream).
`setup` and the Docker image install PulseAudio; without it the stream gets a
silent track and `/status` → `stream.audio` says why.

On **Windows** ffmpeg records the virtual cable of the OBS setup: ET plays to
*CABLE Input*, ffmpeg records the DirectShow device whose name contains
`audio_input` (default `CABLE Output`).

### Scenes, overlay and replays without OBS

What OBS scenes and the browser overlay do, the agent does itself (Linux and
Docker, `obs_enabled: false` with `stream_url`):

- **Scenes.** The live ET, the replay ET and a **standby picture** all sit on
  the rectangle ffmpeg records (top left of the virtual screen). Xvfb has no
  window manager, so the agent raises the window that should be on air
  (X protocol, every 0.4 s). `POST /scene {"scene":"live|replay|standby"}`
  and the replay director work as with OBS; `GET /scene` answers
  `{"scene":"live","on_air":"standby"}`.
- **Standby** is on air whenever the live picture is not worth showing: the
  broadcast is stopped, ET is connecting / downloading / disconnected or not
  running, or `standby` was chosen. Default picture: the WolfTV logo on a dark
  background; put your own **`standby.png`** (any size, scaled to cover) next
  to `config.json`.
- **Overlay.** ffmpeg draws two text lines: top left the server name and map
  (`REPLAY` during a replay, `Switching server ...` / `Back soon` on standby),
  bottom left the followed player; top right the logo. The agent writes the
  texts to `overlay/top.txt` and `overlay/bottom.txt`, ffmpeg re-reads them
  every frame. Own logo: **`logo.png`**; own font: **`font.ttf`** (both next
  to `config.json`; default DejaVu Sans Bold — `setup` and the Docker image
  install it). Panel → System → Stream quality switches text and logo on/off
  (`stream.json` keys `overlay`, `logo`: `on|off`; the stream restarts).
- **Replays** play in the replay ET (window `replay_title`), which the agent
  puts on air for the replay and takes off afterwards; the help box of demo
  playback is switched off (`demo_infoWindow 0`). The replay itself is
  silent, the live game sound keeps playing underneath. A replay needs a
  second ET: `setup` sets `replay_enabled` to `true` only when it finds a GPU
  — on a CPU-only box both ETs share the cores.

On **Windows without OBS** ffmpeg records one window by its title: the
overlay works, standby and replays are not switched (use OBS for those).

### Stream target from the panel

**System → Stream target** (or `POST /stream/target`) sets where the stream
goes, without editing `config.json`:

| service | server | key |
|---|---|---|
| Twitch | `rtmp://live.twitch.tv/app` (default) | twitch.tv dashboard → Settings → Stream |
| YouTube | `rtmp://a.rtmp.youtube.com/live2` (default) | YouTube Studio → Go live → Stream |
| Kick | from the Kick dashboard (`rtmps://….live-video.net:443/app/`) | Kick dashboard → Settings → Stream URL & Key |
| custom | any `rtmp://` / `rtmps://` URL | optional (without a key the URL must be complete) |

```json
POST /stream/target {"service":"youtube","key":"abcd-efgh-ijkl"}
POST /stream/target {"service":"youtube"}        // no key: keep the stored one
POST /stream/target {"clear":true}               // back to config.json's stream_url
```

It is stored in `stream-target.json` (0600). The key never comes back out:
`GET` answers `key_set`, logs and `/status` show the URL with `****`.
Without OBS a running ffmpeg restarts on the new target (a few seconds gap);
with OBS the target is written into OBS (*Settings → Stream*, custom server)
and used from its next stream start.

### Preview and sound level without OBS

- **Preview.** `GET /preview` grabs one frame of exactly what ffmpeg streams
  (same rectangle or window, same overlay) and returns a JPEG — the panel's
  *Preview* page shows it every few seconds. At most one grab at a time; a
  picture younger than a second is served again. Works also on a camera that
  never streamed (no `stream_url`), e.g. a second camera of the panel.
- **Sound level.** ffmpeg measures the peak level of the sound it sends five
  times a second (`astats`). `/status` → `audio` shows it (`level`, `db`,
  `silent_sec`, `ok`), the panel shows a meter. Below −80 dB for
  `audio_silence_sec` (30 s) is silence: logged, alert *no audio on the
  stream* after `alert_grace_sec`, and with `audio_autofix` ET gets
  `snd_restart` (at most every 5 min). A silent track (no sound source found)
  is not measured.
- ffmpeg writes its log to `overlay/ffmpeg.log` (a file, so ffmpeg survives an
  agent restart and the next agent keeps measuring); it is emptied at 512 KB.
  When ffmpeg exits, its last warning/error is the reason in `/status` →
  `stream.last_error`.
- A stream that should run but does not (ffmpeg keeps failing) raises the
  *stream is NOT live* alert as with OBS.

### One command: `wolftv-agent setup`

```sh
curl -fsSLO https://github.com/wolffileseu/WolfTV_Agent/releases/latest/download/wolftv-agent
chmod +x wolftv-agent && ./wolftv-agent setup
```

It asks a few questions (every one has a flag, `-yes` takes the defaults) and

1. installs **Xvfb, Mesa (software OpenGL), ffmpeg** with the distro's package
   manager — apt, dnf, yum, zypper, pacman or apk (sudo, asked first);
   With a GPU it also installs **VirtualGL** and the **VA-API** drivers
   ([GPU](#stream-quality-and-gpu));
2. downloads the **latest WolfTV client** for the CPU (x86_64, aarch64,
   i386), checks it, unpacks it and runs its `wolftv-setup.sh` for the client
   libraries;
3. finds and copies the **ET game data** (`pak0.pk3 pak1.pk3 pak2.pk3`, not
   freely distributable — `-paks DIR`);
4. writes **`config.json`** (random token, `obs_enabled: false`, your
   Twitch stream key, 720p, CPU-friendly ET settings) — an existing one is
   never touched;
5. installs and starts **systemd services** `wolftv-xvfb` (a 3840×2160
   virtual screen, so every resolution can be chosen later) and `wolftv-agent`
   (in the `video`/`render` groups for the GPU)
   (`KillMode=process`: restarting or updating the agent leaves ET and ffmpeg
   running, the new agent adopts both). Without systemd it writes `start.sh`.

At the end it prints the agent URL and token for the panel. Tested in fresh
containers of Debian 13, Ubuntu 24.04, Fedora 42, Arch and openSUSE
Tumbleweed. Alpine (musl) gets `gcompat`, but use Docker there. ffmpeg on
RHEL/Alma/Rocky needs RPM Fusion.

Flags: `-dir` (default `/opt/wolftv` as root, `~/wolftv` otherwise), `-paks`,
`-resolution 480p…2160p`, `-stream-key`, `-stream-url`, `-token`, `-display`, `-listen`,
`-yes`, `-no-packages`, `-no-service`, `-no-client-download`, `-docker`.

### Docker

[`deploy/docker/`](deploy/docker) has a Dockerfile (Debian, Xvfb, Mesa,
VirtualGL, VA-API drivers, ffmpeg, the latest agent release verified against
`SHA256SUMS`) and a compose file. The **complete package** — camera, web
panel and database in one compose file — is in the guide repository:
[wolffileseu/WolfTV `docker/`](https://github.com/wolffileseu/WolfTV/tree/main/docker).
Camera only:

```sh
cd deploy/docker
mkdir paks && cp /path/to/etmain/pak?.pk3 paks/
# set TWITCH_STREAM_KEY in docker-compose.yml, then
docker compose up -d --build
docker compose logs | grep token     # agent token for the panel
```

The first start downloads the client into `./data` and writes
`./data/agent/config.json`; later starts update the client when there is a
newer release and keep the config. Agent updates (`update install`) land in
the volume too. Environment: `WOLFTV_RESOLUTION` (first start),
`TWITCH_STREAM_KEY` or `WOLFTV_STREAM_URL`, `WOLFTV_TOKEN` /
`WOLFTV_TOKEN_FILE`.

### How much CPU — measured

Software rendering is the bottleneck. On 4 cores (Intel i7-8700, Debian 13,
llvmpipe), real client, spectating:

| ET at | default graphics | CPU-friendly settings (what setup writes) | with x264 stream running |
|---|---|---|---|
| 1080p | 6 fps | 17 fps | — (not usable) |
| 720p | — | 30 fps | **26–28 fps, stream 30 fps**, ~2.9 cores, ~800 MB RAM |

So: **720p works on 4 vCPU, 1080p does not** without a GPU. A VPS vCPU is
often slower than a desktop core — expect a little less. For 1080p give the
box a GPU (an iGPU is enough) — see [Stream quality and GPU](#stream-quality-and-gpu).

Setup caps ET at `com_maxfps 30`. A server can raise that: mods enforce
`sv_cvar` / forcecvar ranges on every client (ET:Legacy's default configs
`com_maxfps IN 40 125`, silEnT's `default.cfg` `IN 43 125`), and the mod
sets the value back each frame. On such a server the camera renders 40–43
fps and costs about 40 % more CPU; the stream itself stays at `stream_fps`
(ffmpeg `-r`). Nothing in WolfTV can refuse that -- on a CPU-only box pick
servers that leave `com_maxfps` alone, or give it more cores.

### Streaming without OBS — keys

| key | default | |
|---|---|---|
| `obs_enabled` | `true` | `false` = no OBS: the agent switches live/replay/standby itself when it streams ([above](#scenes-overlay-and-replays-without-obs)), `/preview` shows its picture, no OBS alerts |
| `stream_url` | — | with `obs_enabled: false`: ffmpeg streams the ET screen here, e.g. `rtmp://live.twitch.tv/app/<stream key>` (kept out of logs and `/status`). A target set in the panel ([below](#stream-target-from-the-panel)) wins |
| `stream_bitrate_kbps` | `3500` | video bitrate (6000 for 1080p) |
| `stream_fps` | `30` | stream frame rate |
| `stream_preset` | `veryfast` | x264 preset (`superfast`/`ultrafast` = less CPU, worse picture) |
| `stream_encoder` | `auto` | `x264` `nvenc` `vaapi` `qsv` `amf` — see [GPU](#stream-quality-and-gpu) |
| `gpu_render` | `auto` | ET through VirtualGL on a real GPU (Linux): `auto` / `on` / `off` |
| `ffmpeg_path` | `ffmpeg` | |

All of them can be changed live from the panel (`stream.json`, the target
in `stream-target.json`).

`/start` starts ET and the stream, `/stop` ends both; ffmpeg is restarted if
it drops (`/status` → `stream`). The agent screen is `$DISPLAY`; ffmpeg grabs
the stream size from ET's window position (`r_windowLocation` in `et_args`,
setup writes `0,1,1` — top-left of the larger virtual screen; without it 0,0). Agent restarts under systemd or
Docker set `WTV_SUPERVISOR`: the agent exits and the supervisor starts the
next one, instead of spawning it itself.

To look at the screen: `xwd -display :140 -root > shot.xwd`, or
`x11vnc -display :140 -localhost` plus an SSH tunnel.

## Reliability

The box runs unattended for weeks. The agent is built so that no single
wedged component — the game client, OBS, a slow HTTP client, a disk, even the
console window — can take the whole agent down silently.

### Hang protection

| layer | protection |
|---|---|
| **ET pipe** | every write goes through a queue drained by one writer with a `pipe_timeout_sec` deadline — no caller, and no lock holder, ever touches the socket. Reads run on deadlines; the client sends status every 5 s, so `tele_timeout_sec` of silence means its frame loop is dead. A write timeout, a full queue or silence marks the client **hung** → ET is killed by PID (an adopted ET by the PID listening on its pipe port; the replay instance is never hit) → the watchdog relaunches it immediately. TCP keepalive `pipe_keepalive_sec`. |
| **Locks** | no mutex is held across network I/O. Server probes run before the state lock is taken, deploys are serialised separately, the Twitch hook runs outside the pipeline lock. |
| **HTTP** | `ReadHeaderTimeout` 5 s, `ReadTimeout` 30 s, `WriteTimeout`, `IdleTimeout`, and a per-route handler timeout. `/status` serves a lock-bounded snapshot (or the cached one, flagged `stale`) and OBS state from a background poller; `/players` comes from a background-refreshed cache. |
| **OBS** | 3 s dial, 5 s handshake, 5 s per request; the audio monitor drops a half-open websocket after 30 s without events. |
| **External commands** | `taskkill`, `pkill`, `powershell`, `nvidia-smi` all run with timeouts. |
| **Console window** | Windows *QuickEdit* is switched off at startup — a click into the window used to freeze every console write, and with it the log. Console output is additionally decoupled: the log file is written first, the console through a non-blocking queue that drops (and counts) lines rather than wait. |

### Liveness watchdog

The director (main loop), both pipeline loops, the watchdog and the alert watcher tick a
heartbeat at least every few seconds. If any of them is silent for
`liveness_stall_sec` (default 60 s), the agent

1. writes **`hang-<timestamp>.log`** with every goroutine's stack, including
   what it is blocked on and for how long (`[IO wait, 47 minutes]`),
2. adds a line to `crashes.log`,
3. exits with **code 3** so the supervisor restarts it.

Every one of these steps is time-bounded, so the exit happens even if logging
or the disk is wedged. Current heartbeat ages are on `/status` → `liveness`.

### Crash reporting & auto-restart

Every long-lived goroutine runs under `guard()`: a panic writes a detailed
**`crash-<timestamp>.log`** (panic, stack, and a runtime snapshot — server,
map, mod, replay phase, both pipeline states, director state, the last ~20
feed events, OBS scene, goroutines, memory), appends to `crashes.log`, and
re-execs the agent, which re-adopts the live ET. More than 5 crashes in 2
minutes trips a **crash-loop breaker** and stops auto-restart. The last crash
is shown on `/status` → `last_crash`.

`recover()` cannot catch fatal runtime errors (`concurrent map writes`, OOM)
or `os.Exit`; for those the autostart task captures stderr into
`crash-stderr.log` and restarts the process.

### Why did the agent stop? (`agent-run.json`, `crash-fatal.log`)

Since v1.13.0 every run is recorded, however it ends:

- **`agent-run.json`**: this run's pid, version, start, last sign of life
  (every 30 s, with heap, memory from the OS and goroutine count) and, on
  every orderly exit, the reason -- `signal terminated (Ctrl+C, console window
  closed, service stop or system shutdown)`, `re-exec (restart / update to
  vX / crash)`, `panic, exit code 2`, `liveness stall ...`, `http server
  stopped ...`. Every exit also logs an `exit: <reason>` line.
- **`crash-fatal.log`**: the Go runtime writes its dying words here
  (`fatal error: concurrent map writes`, out of memory, a panic outside the
  guarded goroutines), with **every goroutine's stack** -- they used to go only
  to the console window and were gone when it closed. Any start appends a
  `=== agent <version> pid <n> started ... ===` line; the file is rotated to
  `.old` past 8 MB.
- **On the next start** the agent logs `runlog: previous agent run (...)` --
  *ended normally* with the reason, *DIED of a Go runtime error* with the
  failing place (e.g. `Go runtime error in internal/runtime/maps.fatal (a map
  used by two goroutines at once), from main.(*x).y`), or *ENDED WITHOUT A
  WORD* (stopped from outside: console window closed hard, Task Manager,
  PC shutdown or sleep, the OS ending it) with the last memory figures -- and
  sends the last two as a Discord alert (`agent-exit`).
- Every 10 minutes a `health:` line: uptime, heap, memory from the OS,
  goroutines, ET / pipe state and server -- a growing figure shows a leak.

Send `crash-fatal.log` and the agent log when the agent stopped on its own.

The OBS library [goobs](https://github.com/andreykaipov/goobs) is built from
a patched copy in `third_party/goobs` (see `WOLFTV-PATCH.md` there): the
original v1.9.0 (and the latest v1.11.1) panics with `send on closed channel`
in its own reader goroutine when OBS sends a message just as a connection is
closed -- no recover can catch that, and it ended the agent after hours of
picture-in-picture syncs (found with `crash-fatal.log`, fixed in v1.13.2).

### Autostart (Windows Task Scheduler)

The machine auto-logs in, the Task Scheduler starts the agent in the
interactive session, and **restarts it whenever it exits non-zero** (every
30 s, up to 1000 times). Deliberately **not a Windows service**: ET and OBS
need a desktop and GPU, which session 0 does not have.

From an elevated PowerShell in [`deploy/`](deploy):

```powershell
.\install-autostart.ps1 -InstallDir C:\wolffiles_agent -User $env:USERNAME
```

`wolftv-agent.exe` and `config.json` must already be in `InstallDir`. The task
runs

```
cmd /c "cd /d <InstallDir> && wolftv-agent.exe config.json 2>> crash-stderr.log"
```

Verify the safety net:

```powershell
Stop-Process -Name wolftv-agent -Force
# ~30 s later:
Get-Process wolftv-agent   # back; /status shows adopted: true, broadcast never dropped
```

### Backup and restore

The panel (*Backup* page, or `php backup.php` in a shell) saves the agent's
settings together with its own database in one zip, also every night.
`GET /backup` returns a tar.gz of the settings files next to `config.json`
that exist: `config.json`, `director.json`, `chat.json`, `stream.json`,
`stream-target.json`, `twitch-auth.json`, `clips.json`, `logo.png`,
`standby.png`, `font.ttf` (plus a small manifest). Never logs, demos, crash
dumps or `live-state.json`. It holds secrets (token, OBS password, Twitch
tokens, stream key).

`POST /backup/restore` takes such an archive (max 40 MB), checks it (only the
names above, JSON files must parse, `config.json` must have a valid token)
and writes the files back atomically (secret files 0600). The agent **keeps
its own `token` and `listen`** in the restored `config.json`, so the panel
can still reach it — a new install has a new token. It also keeps this
machine's **programs and paths** (`et_path`, `et_exe_name`, `et_args`,
`obs_path`, `ffmpeg_path`, `log_file`, `live_homepath`, `replay_homepath`,
`rotate_pk3_homepath`, `disk_path`): a backup never makes the agent start a
different program or write or delete somewhere else. `?config=0` leaves
`config.json` alone (another machine: Windows and Linux/Docker paths
differ). The files it replaces are saved first as
`backup-before-restore-<time>.tar.gz`. Then it restarts like `/restart`
(ET keeps running); refused (409) while a replay is in flight.

### Files the agent writes

All next to the binary / `config.json`, all git-ignored:

| file | content |
|---|---|
| `wolffiles-agent.log` | the log (`log_file`); rotated to `.1` … `.5` at 20 MB |
| `live-state.json` | server pool / password / overlay for re-adoption (0600) |
| `director.json` | auto-director settings changed via the API |
| `chat.json` | chat bridge settings changed via the panel |
| `stream.json` | stream quality set in the panel (resolution, fps, bitrate, encoder, GPU rendering, overlay, logo) |
| `stream-target.json` | stream service, server and key set in the panel (0600) |
| `overlay/` | without OBS: overlay texts, font, logo, `ffmpeg.log` (0600) |
| `twitch-auth.json` | Twitch app + token from *Connect with Twitch* / `twitch login` (0600) |
| `clips.json` | automatic clip settings and the last 100 clips |
| `angles.json` | camera angle settings from the panel |
| `pipe-token` | the secret the ETs' control pipes expect (created once, 0600) |
| `angles/a2` … | the angle ETs' own homepaths (own etkey and mod keys; the live pk3s hard-linked in, no extra disk space); `.wtv-pid` = the ET running there |
| `backup-before-restore-<ts>.tar.gz` | the settings files a restore replaced (0600) |
| `crash-<ts>.log` | one per panic |
| `hang-<ts>.log` | goroutine dump of a liveness stall |
| `crashes.log` | one line per crash or stall |
| `crash-stderr.log` | fatal runtime errors (from the autostart redirect) |
| `agent-run.json` | this run: pid, start, last sign of life, memory, exit reason -- read on the next start to report how it ended |
| `crash-fatal.log` | fatal Go runtime errors with every goroutine's stack (also when no stderr redirect is set up) |
| `wolftv-agent.exe.old` | previous binary after a Windows self-update (removed on the next start) |

## Alerts (Discord)

Set `alert_webhook_url` to a Discord channel webhook (*Channel settings →
Integrations → Webhooks → New webhook → Copy URL*) and the agent reports to
that channel — handy on the phone. `alert test` in the console (or
`POST /alerts/test`) checks the setup.

| when | message |
|---|---|
| agent started | 🟢 with the reason: `restart`, `crash`, `update to vX.Y.Z` |
| crash / liveness stall | 💥 / 🧊 before the agent restarts itself |
| hung ET, ET relaunched by the watchdog | 🧊 / 🔄 |
| stream not live, OBS unreachable, ET/pipeline down, no stream audio | 🔴 / 🔇 once the problem has lasted `alert_grace_sec` (60 s), ✅ / 🔊 when it recovers |
| update available / installed / failed | 📦 / ⬆️ / ⚠️ |
| midnight | 📊 daily summary, if `alert_daily_summary` is on |

The same alert goes out at most once per `alert_cooldown_sec` (300 s); a
deliberately stopped broadcast raises nothing. Alerts never slow the agent
down: they are queued and posted by their own goroutine with a 10 s timeout,
and `@everyone` in a message never pings. `alert_name` labels each message
(default: host name), so several agents can share one channel.

The **daily summary** is written to the log at local midnight whether or not
a webhook is set: agent uptime and how many crashes, ET hangs, ET relaunches
and stream/OBS/audio outages happened in the last 24 h.

## Self-update

The agent checks the [latest release](https://github.com/wolffileseu/WolfTV_Agent/releases/latest)
2 minutes after start and then every `update_check_hours` (6 h):

- `update_mode: "notify"` (default) — reports a newer version in the log,
  `/status` → `update`, the window and an alert; installing is up to you.
- `update_mode: "auto"` — installs it straight away.
- `update_mode: "off"` — no checks on its own; `update` still works.

`update install` (console) or `POST /update/install` (panel):

1. downloads the binary for this OS and the release's `SHA256SUMS`;
2. refuses unless the SHA-256 matches — **no checksum, no install**;
3. runs the new binary once and requires it to report exactly the release tag;
4. swaps it in (Linux: atomic rename; Windows: the running exe becomes
   `wolftv-agent.exe.old`, rolled back if anything fails);
5. restarts like `/restart` — **the live ET keeps running** and is adopted.

Refused while a replay is on air. Builds without a release tag (`dev`) are
never updated automatically. Releases from v1.2.0 on carry `SHA256SUMS`;
updating *to* an older release without one is refused.

## Camera angles

One broadcast, several cameras: next to the live ET (angle 1) the agent starts
up to three more WolfTV clients on the **same server** (angle 2..4), each a
spectator following its own player. Exactly one angle is on air; a cut is a
hard cut to a camera that is already on its player — no camera flight.

Set it in the panel (**Show → Angles**): number of cameras, *Director cuts*,
picture in picture. The page shows every angle small (multiview), cuts one on
air, shows one small or points an angle at a player. Kept in `angles.json`,
applied live.

- **Director cuts** (auto): when the director picks a new player it cuts to
  the angle that already follows that player; otherwise it points a free angle there
  and cuts as soon as that camera is there (≤ 5 s). The angles that are off air
  are kept on the next-hottest players the program angle is not on.
  Off = the panel cuts, the director moves only the camera on air.
- **Picture in picture**: a second angle small in a corner (20–45 % wide).
  Agent's own stream (Linux): shown and hidden live through ffmpeg filter
  commands — no gap in the stream. OBS (v1.12+): the agent adds the small
  angle's window capture (the lowest window/game/X capture source of its
  scene, e.g. `WolfTV-A2` in `Live 2`) to the scene on air as a second item of
  the same source, sizes it into the corner, puts it below the overlay browser
  source and switches it on and off; nothing to build in OBS. With *director shows a second hot player* it comes up
  when a second player is hot and goes after a quiet spell.
- **OBS**: one scene per angle — `scene_live` for angle 1, `scene_angles`
  (default `Live 2`, `Live 3`, `Live 4`) each with a window capture of
  `WolfTV-A2`, `WolfTV-A3`, `WolfTV-A4`. Add the sound source (`audio_input`)
  and the overlay to every angle scene too (*Add Existing*) — only angle 1 has
  sound. A replay cuts back to the angle on air.
- **Without OBS** (Linux, Xvfb): every angle window has its own place on the
  large virtual screen; the one on air is moved onto the recorded rectangle,
  the picture-in-picture one onto a second place. With a 4K screen that is 9
  places at 720p, 4 at 1080p. Windows without OBS: not supported (ffmpeg
  records one window).
- Servers refuse a second client with the same identity: ET:Legacy by the
  **etkey**, mods by their own key files in the homepath's mod folder
  (silEnT: "duplicate guid", N!tmod: "Duplicate NGUID"; mods may not read the
  etkey). So each angle runs from its own homepath (`angles/a<k>` next to
  `config.json`) with every pk3 of the live homepath hard-linked in (symbolic
  links across disks), so it needs no download. Without `live_homepath` /
  `fs_homepath` in `et_args` the agent uses ET:Legacy's default
  (`Documents\ETLegacy`, also under OneDrive; `~/.etlegacy`). (Agent
  v1.11.1–v1.12.1 shared the live homepath with `cl_wtvEtkey`; mods then
  kicked the camera or an angle. v1.12.2 restarts such angles once with their
  own homepath; leftover `etmain/etkey-a<k>` files in the live homepath can be
  deleted.) Do not copy the live homepath's mod folders into `angles/a<k>`:
  before every angle start the agent removes key files there (`etkey`,
  `nkey.dat`, names with `key`/`guid`, `.dat`) that are identical to the live
  camera's or a lower angle's, so the game makes its own (log `angles: angle k
  had a copy of … -- removed`).
- An angle the server drops right after joining (within about a minute) is
  started again after 15 s, 30 s, 1 min … at most every 10 min, not every
  25 s; the count starts over on another server.
- Lowering the number of angles while a removed one is on air (or shown
  small) cuts back to angle 1 first — the OBS scene too.
- If a server drops the **live camera** within 45 s of an angle joining, twice
  in a row (a mod that still refuses a second client of this PC: key, IP
  limit, ...), the angles stay off on that server for 6 hours instead of
  kicking the live camera every minute. Log line and Discord alert
  `angles-blocked`; `GET /angles` shows it in `note`. An agent restart clears
  it.
- **Connections per IP:** many mods refuse more clients from one IP than they
  allow: N!tmod 3 by default (`ip_max_clients`, "Only 3 connections per IP are
  allowed on this server!"), NoQuarter 3 (`ip_max_clients`), ETrun 3, ETPub /
  etmod 4 (`g_maxConnsPerIP`, "Too many connections from your IP."), silEnT
  the same check. Every camera counts, and so does anyone else playing from
  the stream PC's address. **Live + 2 angles (3 cameras) is the safe
  default.** When the disconnect reason an angle reports is such a refusal,
  that angle (only that one) stays off on that server for 6 hours instead of
  retrying; log line and Discord alert `angles-blocked`. An agent restart
  clears it. The block needs the refusal text in the angle's disconnect
  reason: WolfTV clients up to 1.7.3 / RTCW 1.0.3 send an empty reason when a
  server refuses the connect, so with them a refused angle keeps retrying.
- The director and the angles leave out players of a team the server locks
  from spectators (`speclock`, reported by WolfTV clients newer than 1.7.3 /
  RTCW 1.0.3 while the camera is in free cam) until the map changes or the
  camera changes server (a team unlocked mid-map stays out until then; the
  heat-spike early cut skips a leader of a locked team), prefer humans over
  bots (`"bot":true` in the client's player list) without excluding bots, and
  never follow by slot number while the client reports `slots_reliable:false`
  (the director follows the player's name then, the angles hold).
- Only angle 1 has sound and records demos. Angles never write chat or
  events. Every angle takes a player slot on the server and costs about as
  much CPU/GPU as the live ET.
- Angles survive an agent restart like the live ET (taken over by their pipe
  port, `angle_pipe_base`, when `angles/a<k>/.wtv-pid` names that ET). An angle the server dropped is restarted after
  20 s.

## RTCW

The agent also drives the **WolfTV RTCW client**
([WolfTV_Client_RTCW](https://github.com/wolffileseu/WolfTV_Client_RTCW),
iortcw based): same pipe protocol, so director, rotation, chat bridge,
`/players`, `on_air`, demo segments and replays work the same way. Set
`"game": "rtcw"` and point `et_path` / `et_exe_name` at `wolftv-rtcw.x86.exe`
(Windows, 32-bit for the mods' DLLs) or `wolftv-rtcw.x86_64` (Linux);
`fs_basepath` is the RTCW folder with `main/` (the 1.41 paks).

- One agent runs one game. For an ET and an RTCW stream on **one PC** run two
  agents, each from its own folder (own `config.json`, pipe token, logs) with
  its own `listen` port (8788 / 8789), `pipe_addr`, `replay_pipe_addr`,
  `angle_pipe_base`, `et_exe_name` and stream target, under the same Windows
  user. The agents find their game by `et_exe_name`, so they never close each
  other's game.
- Two Twitch channels need two OBS: copy the OBS folder for the second one
  (e.g. `C:\OBS-RTCW`), so it keeps its own scenes, profile and websocket
  port, and give that agent `"obs_path": "C:\\OBS-RTCW\\bin\\64bit\\obs64.exe"`,
  `"obs_args": ["--multi", "--portable"]`, `"obs_addr": "localhost:4456"`
  (set 4456 in that OBS under Tools → WebSocket Server Settings). The first
  agent's OBS gets `"obs_args": ["--multi"]` too. Sound: both games play on
  the same device, so use an *Application Audio Capture* source per OBS
  (the game's exe) instead of desktop audio. NVENC: current NVIDIA drivers
  allow several encodes at once on GeForce cards (two streams are fine).
- After `team s` the agent also sends `CloseLimboMenu`: RTCW opens its limbo
  menu (team selection) for a spectator, over the whole picture.
- `/flag` serves no images for RTCW (its own flags are period flags with a
  swastika); the panel draws its own flag.
- `resolution` works (`r_mode -1` + `r_customwidth/height`; iortcw draws the HUD
  for widescreen). `cl_profile` and `r_windowLocation` are ET:Legacy cvars:
  harmless but without effect on RTCW (headless ffmpeg capture uses 0,0).
- `/status` reports `game`.
- Tested 2026-12-28 on Linux against a local iortcw server with a second
  client as player: start, spectator + limbo menu closed, director followed the
  player, `on_air` with name and team. Not yet on Windows/OBS.

### TrueCombat:Elite (and a third camera on the same PC)

TrueCombat:Elite (TC:E 0.49, mod folder `tcetest`) is an ET mod: its camera
is the WolfTV ET client (1.7.1+ reports TC:E's kills and hides its spectator
lines), with `"game": "et"`. Tested 2026-12-30 on Linux with a TC:E server
(spectate, follow, chat, kills, demo segments, replay).

- The agent closes every process named `et_exe_name` that is not one of its
  own instances (stray ET). An ET agent and a TC:E agent on one PC would
  therefore close each other's `wolftv.exe`: give the TC:E camera a **renamed
  copy** of the client, e.g. `C:\Stream\TCE\WolfTV\wolftv-tce.exe`
  (`"et_exe_name": "wolftv-tce.exe"`), with `etmain/` (pak0-2), `legacy/`
  and TC:E's `tcetest/` next to it. The exe name is matched exactly, so the
  agents never touch each other's game; the OBS audio capture can tell the
  games apart by it too.
- TC:E's game modules are 32-bit: use the Windows (Win32) or Linux i386 client.
- Ports next to ET (8788, pipes 8790/8791) and RTCW (8789, 8890/8891), e.g.
  `"listen": "0.0.0.0:8787"`, `"pipe_addr": "127.0.0.1:8990"`,
  `"replay_pipe_addr": "127.0.0.1:8991"`, `"angle_pipe_base": 9000`,
  a third portable OBS with `"obs_args": ["--multi", "--portable"]`,
  `"obs_addr": "localhost:4457"`; `et_args` with its own `fs_homepath`,
  `+set fs_game tcetest`, `+set cl_wtvPort 8990`, `+set cl_wtvTitle WolfTV-TCE`.
- A Linux TC:E *server* needs the 32-bit `libstdc++.so.5` (Debian package
  `libstdc++5`, i386) for TC:E's `qagame.mp.i386.so`.

## TV servers (ETLTV)

ET:Legacy (2.83+) can relay a match through a **TV server**: the TV server
joins the game server as one slave (`ETLTV`) and receives the whole game;
any number of spectators then join the TV server instead of the game server.
The broadcast and all camera angles work there like on a normal server —
`/start` or `/switch` to the TV server's `ip:port` (panel: *Control → Manual
switch* or an event). On the game server only the one TV slot is taken, however many cameras
run.

Setting up a TV server (by whoever runs the game server):

```
# game server (server.cfg)
set sv_etltv_maxslaves 1
set sv_etltv_password "<secret>"

# TV server: ET:Legacy etlded with tvgame.mp.<arch>.so in the mod folder
etlded +set net_port 27961 +set fs_game legacy +tv connect <gameserver:port> <secret>
```

Passwords: if the game server has a `g_password`, give it to the TV server as
the third argument — `+tv connect <gameserver:port> <secret> <g_password>`.
A TV server can have its own viewer password (`+set g_password …` on the TV
server); WolfTV joins with it like with any password-protected server
(`/start` / `/switch` with `"password"`, panel: the server's stored password).
Tested: game server with `g_password` + TV server with its own viewer
password, live camera and two angles, fresh start, switch and watchdog
relaunch.

Tested with ET:Legacy 2.86.2 (game + TV server) and WolfTV 1.5.0: the
cameras follow the players, report `following_slot`, the director and the
angle cuts work, the game chat reaches the chat bridge. Differences to a game
server: the TV server shows its own HUD (both teams, player panels); what the
agent says into the game (watch page, Twitch `!say`) reaches only the TV
server's spectators, not the players; a server query of the TV server lists
its spectators (the cameras), not the players. Both servers need the ET:Legacy
engine; the TV server runs the `legacy` mod's `tvgame` — game servers with
other mods (silEnT, NoQuarter, …) are untested.

## Replay cinema

The agent runs **two ET instances** that share no mutable state:

| | **live** | **replay** |
|---|---|---|
| homepath | your live homepath | **the same one** (it holds the pk3s the demos need) |
| ET profile | yours | `replay_profile` (default `wolftv-replay`) |
| `fs_game` | the server's mod | **the mod that recorded the demo** |
| pipeline | `pipe_addr` | `replay_pipe_addr` |
| streaming / recording / audio | yes / yes / yes | no / no / no |
| camera | auto-director | the replay orchestrator |
| lifetime | always on | on demand, stopped after `replay_idle_stop_sec` idle |

**The live broadcast is never disrupted.** Every replay failure — instance
won't start, demo missing, pipeline dead, OBS switch fails, operator abort —
ends in one exit path that stops touching the replay and puts OBS back on the
live scene. Replayed demos never feed the live highlight timeline. Only one
replay at a time (`409` otherwise).

### Replay flow

1. Make sure the replay instance runs **the demo's mod** (a warm instance is
   never reused across mods), wait for its pipeline hello.
2. Load the demo with `wtvdemo <mod>/<file>`.
3. Force the stream resolution over the pipeline and wait for the renderer.
4. Seek with a high `timescale`, drop to slow motion shortly before the window.
5. **Cut OBS to the replay scene** — only after the seek succeeded.
6. Play `replay_pre_sec` before to `replay_post_sec` after the highlight at
   `replay_speed`.
7. Cut back to live; keep the instance warm for back-to-back replays.

<details>
<summary><b>Why the resolution is forced, and how seeking is estimated</b></summary>

The launch args carry the right resolution, but each mod's cgame loads last,
applies its own persisted video cvars (often `r_mode 6` = 720p) and does its
own `vid_restart` — so the mod wins. The agent is the only thing that can run
*after* the mod, so it re-sends `r_mode -1` / `r_customwidth` /
`r_customheight` / `vid_restart` and waits for the re-init before the cut.
Fixing it in the profile config is a dead end: every mod has its own
`<mod>/profiles/<replay_profile>/etconfig.cfg`. If the force fails, the replay
carries on (a 720p replay beats one stranded on the replay scene). If the
replay instance logs `couldn't load profiles/<replay_profile>/etconfig.cfg`
(e.g. saved as UTF-16 by PowerShell), delete that profile directory.

The WTV status protocol does not report the client's server time, so elapsed
demo time while seeking is estimated as `wall_time × timescale`. This biases
toward **undershoot** (arriving early is safe, overshooting is not) and a
safety margin widens it. `replay_seek_mode: "fastforward"` uses the client's
parse-level `fastforward` command instead — accurate and near-instant, but
still pending a live A/B (default `timescale`).
</details>

### Replay API

```
GET  /replay/segments
  -> {"segments":[{"file","path","map","mod","mod_source","seg_start_svtime",
                   "seg_end_svtime",
                   "highlights":[{"kind","player","score","svtime",
                                  "offset_ms","label","replayable"}]}]}   # newest first

POST /replay
  {"file":"wtv_supply_123456.dm_84","svtime":130000}     # around a highlight
  or {"file":"...","offset_ms":45000}                    # explicit offset
  optional: "pre_sec","post_sec","speed"
  -> 200 {"ok":true,"file","path","mod","mod_source",
          "instance_action":"reuse|start|restart","offset_ms","eta_sec"}
  -> 409 replay already running · 400 unknown file / offset / undeterminable mod

POST /replay/stop      -> abort, cut back to live immediately
GET  /replay/status    -> {"active","phase":"idle|starting|loading|seeking|prepared|
                           playing|returning","file","mod","offset_ms","started_at",
                           "instance_up","instance_mod"}
```

### Automatic replay director

A demo only records what the live camera followed, so **a highlight is
replayable only if the camera was on the player who made it** — every
highlight carries `replayable`, the panel greys out the rest.

- **Camera by heat** — each kill weighs `0.5^(age/half-life)`; the camera
  follows the hottest player, a heat spike cuts early past `dir_min_sec`.
- **Cut on a lull** — replays air after `lull_sec` without kills/objectives,
  never mid map change or with the live pipeline down, spaced by
  `min_interval_sec`, capped per map.
- **Prepared ahead** — the warm replay instance loads, seeks and **holds**, so
  the cut is instant instead of a ~40 s cold start.

Off by default. Settings live in **`director.json`** (never in the
hand-maintained `config.json`) and are changed live:

```
GET  /director/config
POST /director/config  {"auto_replay":true,"lull_sec":8}   # partial, applied + persisted
GET  /director/status  -> ranked candidates, last/next replay, quiet time, prepared clip
```

```json
{ "auto_replay": false,
  "heat_window_sec": 30, "heat_half_life_sec": 8, "heat_spike_factor": 2.0,
  "lull_sec": 6, "min_interval_sec": 180, "min_highlight_age_sec": 60,
  "per_map_cap": 3, "pre_sec": 8, "post_sec": 5, "speed": 0.4 }
```

> **Hold caveat:** preparation holds the seeked demo at `timescale 0`. If a
> prepared replay starts late, disable `auto_replay`; the manual path is
> unaffected.

<details>
<summary><b>Where demos live and how the mod is determined</b></summary>

The client writes demos into one root under `fs_homepath` (`cl_wtvDemoPath`,
mirrored by `replay_demo_dir`, default `wtvdemos`), one sub-directory per mod:

```
<live_homepath>/<replay_demo_dir>/<mod>/wtv_<map>_<svtime>.dm_84
```

`live_homepath` is auto-detected from `+set fs_homepath` in `et_args`. A demo
can only be played by the mod that recorded it; the agent takes the mod from
the segment's `mod` field, else from the directory of its path, else the
segment is reported with `mod_source: "unknown"` and rejected. Nothing is
parsed from the filename — mod and map names can both contain underscores.
</details>

<details>
<summary><b>Sharing one homepath safely</b></summary>

| shared thing | guard on the replay instance |
|---|---|
| `profiles/<x>/profile.pid` | `+set cl_profile <replay_profile>` and an explicit `com_pidfile` |
| audio device | `+set s_initsound 0` |
| `etl.db` | `+set db_mode 1` (in-memory) |
| `etconsole.log` | `+set logfile 0` (ET truncates it on open) |
| demo files | `+set cl_wtvDemo 0` |
| downloads | never connects (`+connect` stripped) |
| `etconfig.cfg` | **not solvable from the agent** — see below |

`cl_profile` is `CVAR_ROM` and is reset after `CL_Init`, so both instances end
up writing the same `<fs_homepath>/<fs_game>/etconfig.cfg`. The practical
guard: **pin every cvar the live instance depends on in `et_args`** —
command-line `+set` is applied after the config is exec'd. The agent logs
which forced cvars are not pinned.
</details>

### Dry run

`dry_run: true` (or `-dry-run`) runs the **entire** replay orchestration —
mod resolution, instance start, `wtvdemo`, seek, both OBS cuts, the waits —
without spawning ET or touching OBS, logging every step instead.

```sh
./wolftv-agent -dry-run
curl -H 'Authorization: Bearer <token>' \
     -d '{"file":"wtv_supply_1.dm_84","offset_ms":45000}' http://127.0.0.1:8788/replay
```

## PK3 cleanup on rotation

With `rotate_pk3_clear`, every rotation (`/switch` and watchdog redeploys)
sweeps auto-downloaded pk3s out of the shared homepath, per folder:

```json
"rotate_pk3_clear": true,
"rotate_pk3_homepath": "",
"rotate_pk3_rules": [
  { "folder": "dlcache", "mode": "blacklist", "list": [] },
  { "folder": "silent",  "mode": "whitelist", "list": ["silent-0.9.0.pk3", "zzz_merged_v1.pk3"] }
]
```

- **whitelist** — keep the listed files, delete every other `*.pk3`
  (empty list = clear the folder, loudly logged).
- **blacklist** — delete only the listed files.

Sequence: rotation → **both ET instances shut down** → rules run → ET starts on
the new server. This forces the kill+start path (~10–15 s black between
servers) instead of the seamless pipeline `connect`.

**Hard safety rules:** `etmain` is never touched (refused at load and guarded
again at delete), `wolftv_assets.pk3` and base paks are protected, only
`*.pk3` directly in the folder, symlink/`..` escapes refused, every deletion
logged. All three keys are hot-reloadable.

## Twitch integration

Optional and isolated: a Twitch failure never disturbs the broadcast. When
`twitch_enabled`, the agent sets the channel **title** on every server switch
and drops **stream markers** when a replay airs.

**Connect Twitch — the easy way.** Create an app once at
[dev.twitch.tv/console/apps](https://dev.twitch.tv/console/apps) (category
*Broadcaster Suite* or *Other*) with these **OAuth Redirect URLs**:
`https://<your panel>/twitch-connect.php` (the panel shows the exact URL) and
`http://localhost:3000`. Then either

- **panel → System → Twitch**: enter Client ID and Secret, click **Connect
  with Twitch**, log in as the channel account, *Authorize* — done; or
- type **`twitch login`** in the agent window on the stream PC: the browser
  opens, *Authorize*, done.

The agent exchanges the code itself, checks the scopes
(`channel:manage:broadcast chat:read chat:edit clips:edit`), stores the token in
**`twitch-auth.json`** next to `config.json` (mode 0600, git-ignored; its
values win over the `twitch_*` keys, `config.json` is never rewritten) and
applies it **live** — no restart. A stored token switches the Twitch
integration on even with `twitch_enabled: false`. Reconnect the same way
whenever the token is revoked or scopes are missing.

<details>
<summary><b>By hand (curl), if you prefer config.json</b></summary>

1. Register an app at [dev.twitch.tv/console/apps](https://dev.twitch.tv/console/apps)
   with redirect URL `http://localhost:3000`; note the **Client ID**, create a
   **Client Secret**.
2. Open, logged in as the channel account:
   ```
   https://id.twitch.tv/oauth2/authorize?client_id=CLIENT_ID&redirect_uri=http://localhost:3000&response_type=code&scope=channel:manage:broadcast+chat:read+chat:edit+clips:edit
   ```
   Approve and copy `code` from the (non-loading) redirect URL.
3. Exchange it within a few minutes:
   ```sh
   curl -s -X POST https://id.twitch.tv/oauth2/token \
     -d client_id=CLIENT_ID -d client_secret=CLIENT_SECRET \
     -d code=AUTH_CODE -d grant_type=authorization_code \
     -d redirect_uri=http://localhost:3000
   ```
   Keep the `refresh_token`; the agent mints its own access tokens.
4. In `config.json`:
   ```json
   "twitch_enabled": true,
   "twitch_client_id": "…",
   "twitch_client_secret": "…",
   "twitch_refresh_token": "…",
   "twitch_broadcaster_id": "",
   "twitch_title_template": "Wolffiles.eu 24/7 ET | {map} @ {server} | /connect {serverip}"
   ```

`twitch_broadcaster_id` is resolved from the token if blank. A rejected
refresh token disables Twitch for the session with one clear log line.
</details>

**Title** — placeholders `{map}`, `{server}` (colour codes stripped),
`{serverip}`, `{mod}`, `{players}`; capped at 140 characters on a word
boundary, dropping the whole `/connect` tail rather than half an IP. Only sent
when it actually changes.

**Markers** — `twitch_markers_enabled` marks every aired replay
(`Replay: Triple kill by Rambo on goldrush`); `twitch_marker_highlights` also
marks triple kills and up without a replay. Rate-limited, only while live.

**Viewers** — every 60 s the agent asks Twitch whether the channel is live and
how many viewers it has (`/twitch/status`: `live`, `viewers`,
`live_since`); the panel records it for its statistics page.

### Automatic clips

A highlight **the camera was on** (multikill, dynamite, objective) with at
least `min_score` becomes a **Twitch clip** — 8 s after the moment, so the
stream delay has passed and the clip shows it. A triple kill right after a
double kill only gives the pending clip the better label; while a replay is
on air no clip is made. 15 s later the agent checks that Twitch published it
and, with `to_chat`, posts `🎬 Triple kill by Rambo (goldrush) https://clips.twitch.tv/…`
in the Twitch chat (needs the chat bridge with write access).

```json
POST /twitch/clips {"enabled":true,"min_score":9,"min_interval_sec":120,"to_chat":true}
```

| key | default | |
|---|---|---|
| `enabled` | `false` | switch (panel: *Stats → Twitch clips*) |
| `min_score` | `9` | 6 double kill, 8 dynamite, 9 triple kill, 12 quad kill, 15 5+ kills |
| `min_interval_sec` | `120` | at most one clip per … (30–3600) |
| `to_chat` | `true` | post the link in the Twitch chat |

Stored with the last 100 clips (`id`, `url`, `edit_url`, `label`, `map`,
`status` pending/ok/failed) in **`clips.json`**. Needs the token scope
`clips:edit`: tokens from before agent 1.9 lack it — **Connect with Twitch
once more**; `GET /twitch/clips` → `scope_ok` tells.

### Viewer vote

The panel lets the viewers choose the next server before a rotation is due
(*Rotation → Viewer vote*); the agent runs the vote:

```json
POST /vote      {"title":"Next server","seconds":180,
                 "options":[{"label":"Alpha | oasis | 12 players","key":"1.2.3.4:27960"}, ...]}
GET  /vote      {"id","open","title","options":[{"n","label","key","votes"}],"total","ends_in_sec","winner"}
POST /vote/cast {"voter":"<anonymous id>","n":2}       // the panel's watch page
POST /vote/end  {}                                      // closes it, answers with "winner"
```

In the **Twitch chat** viewers type `!vote 2` (`!vote` alone shows the
choices and counts, at most every 30 s). One ballot per Twitch login or web
visitor; a later one replaces the earlier. The agent announces the vote, a
reminder one minute before the end and the winner. Most votes wins, a tie goes
to the earlier option (the panel lists the fullest server first). `!vote`
messages are counted, not shown in the chat. Needs the chat bridge with a
Twitch channel; posting the announcements needs a token with `chat:edit`.

## Chat bridge

Mirrors the in-game chat to the panel and Twitch, and says panel and Twitch
messages back into the game. Needs the **WolfTV client 1.4.0+** (it forwards
the chat lines, `{"ev":"chat"}`); off until enabled in the panel (*Chat*
page), which writes **`chat.json`** next to `config.json` through
`POST /chat/config` — applied live, no restart.

| direction | how |
|---|---|
| game → panel | every chat line of the live server lands in the ring (`GET /chat`); the replay instance is ignored |
| panel → game | `POST /chat/say` → `say "[Web] name: text"` from the camera client |
| Twitch → game | `!say text` in the Twitch chat; who may use it: `twitch_say` = `off` / `mods` / `vips` / `subs` / `everyone`, per-user cooldown (mods exempt) |
| game → Twitch | `et_to_twitch`: public game chat is posted as `🎮 name: text`; server messages (spree records, banners, `console:`) as `📢 [Server] text` -- off with `et_server_to_twitch: false` |
| Twitch → panel | every Twitch chat line is in the ring too, so the panel shows one merged chat |

The agent log shows both ends of every message it says into the game:
`chat: twitch -> game: say "..."` (what was sent) and `chat: game echoed our
say (team false): "..."` (what the server sent back). A changed text or a
second echo there comes from the game server (a chat relay or filter of the
mod), not from WolfTV.

| `chat.json` key | default | |
|---|---|---|
| `enabled` | `false` | master switch for anything said into the game |
| `web_to_et` | `true` | accept panel messages |
| `twitch_channel` | — | channel login to join (read anonymously without a chat token) |
| `twitch_say`, `twitch_command`, `twitch_cooldown_sec` | `mods`, `!say`, 30 | Twitch → game |
| `et_to_twitch` | `false` | game → Twitch (needs `chat:read chat:edit` on the Twitch token) |
| `et_server_to_twitch` | `true` | with `et_to_twitch`: also server messages (lines without a player) |
| `say_interval_ms` | 2500 | minimum gap between two messages said into the game (≥ 1000) — protects the server's flood limit |
| `max_len` | 100 | message length cap (≤ 120) |
| `blocked_words` | — | case-insensitive substrings; a matching message is dropped |
| `server_default`, `allowed_servers`, `blocked_servers` | `allow`, —, — | per-server switch for anything said into the game (`ip:port`; blocked wins, otherwise the default). On a blocked server `/chat/say` answers `423`, Twitch `!say` gets a short reply in the Twitch chat (if the agent can post), `GET /chat` reports `server_chat: false` |

**Safety.** Every message goes through one queue at `say_interval_ms`; a
full queue answers `429`. Text is sanitised before it reaches the client's
command buffer — `"` → `'`, `;` → `,`, `\` → `/`, `%` and control
characters dropped — so a viewer can never run a console command. Lines the
camera itself said come back with `self` and are not echoed.

**Private messages** (`/m`, `/pm`, `/tell`, ... to the camera, or one it only
sees) arrive with `"private":true` from WolfTV clients newer than 1.7.3 / RTCW 1.0.3: the
agent drops them -- never in the panel chat, never on Twitch -- and logs only
`chat: private message dropped`. **TV servers:** a viewer's line on an
ET:Legacy TV server (`^1TV^7: name^7: text`) comes with `"tv":true`; the
agent shows it under the viewer's name (`tv: true` in `GET /chat`), not under
a game player's.

**Posting into Twitch chat** uses the agent's Twitch token (see
[Twitch integration](#twitch-integration)) and needs the scopes
`chat:read chat:edit` — authorize once more with the URL above if your token
was made for `channel:manage:broadcast` only. Without them the agent joins
the channel anonymously: reading and `!say` work, posting does not
(`GET /chat` → `twitch.can_write`, reason in `twitch.note`). Messages are posted as the channel
account.

## Building & releasing

```sh
go build -o wolftv-agent .                                  # native
GOOS=windows GOARCH=amd64 go build -o wolftv-agent.exe .    # cross-compile
go vet ./... && go test ./...                               # also green under -race
```

The version (`--version`, startup log, `/status` → `agent_version`) comes from
the **git tag**, injected with `-ldflags "-X main.version=<tag>"`; untagged
builds report `dev`.

**SemVer:** PATCH `v1.0.x` = fixes, MINOR `v1.x.0` = new features with the old
`config.json` still working, MAJOR = `config.json` or the deploy setup must
change.

```sh
git tag -a vX.Y.Z -m "vX.Y.Z: <summary>"
git push origin vX.Y.Z
```

The [release workflow](.github/workflows/release.yml) builds Linux and
Windows binaries for every `v*` tag and attaches them, with a `SHA256SUMS`
file, to a GitHub release. The self-update refuses a release without it.

## Platform notes

- `platform_windows.go` / `platform_linux.go` — process control (`taskkill` /
  `pkill`), console handling and title, default disk volume.
- The Windows icon is `rsrc_windows_amd64.syso` (committed, linked
  automatically), generated from `docs/assets/wolftv-icon.png` by the
  stdlib-only [`tools/winicon`](tools/winicon) — `go generate ./...` after
  changing the icon.
- System stats via [gopsutil](https://github.com/shirou/gopsutil), cross-platform.
- The audio **silence** monitor reads OBS levels and works on both; the
  default-playback-**device** check is Windows-only (Linux stub).

## Security

The control port can drive the stream and run client console commands.
**Firewall it to the panel host** and use a long random `token`; never expose
it to the internet with the example token.

- The API speaks plain HTTP: the token travels in clear text. Keep the panel
  and the agent on one machine, a LAN or a VPN (WireGuard, Tailscale), or put
  a TLS reverse proxy in front of the agent.
- The token is compared in constant time; every route needs it (the Twitch
  login callback listens on 127.0.0.1 only, during `twitch login`).
- Text that reaches the game console (`say`, chat names) is cleaned (`;`,
  quotes, `\`, `%`, control characters); text that goes to Twitch chat has
  control characters removed, so a player name from a game server cannot
  inject IRC commands.
- `GET /stream/target` never shows a stream key: a full custom URL is shown
  masked (`…/****`); sending the masked value back keeps the stored URL.
- A backup restore keeps this machine's token, listen address, programs and
  paths (see Backup and restore).
- Self-update checks the SHA256 from the release and runs `--version` on the
  new binary before it swaps; `update_mode` defaults to `notify`.

## License

MIT — see [LICENSE](LICENSE). Part of the WolfTV project by
[wahke](https://wahke.lu) / [Wolffiles.eu](https://wolffiles.eu); the panel and
the patched ET client live in separate repositories.

<p align="center">
  <a href="https://wolffiles.eu"><img src="docs/assets/powered-by-wolffiles.png" alt="Powered by Wolffiles.eu" width="320"></a>
</p>
