# homelabRPC

shows your Jellyfin and Plex activity as Discord rich presence on your account. runs entirely on your server as a docker container, no desktop client needed!

movies and shows show up as *Watching*, music as *Listening*, with cover art,episode info, and elapsed time.

## how it works

- Polls the jellyfin `/sessions` and plex `/status/sessions` apis for what you're watching
- When both servers report playback at once, the configurable priority order breaks the tie.
- You log in once through Discord's OAuth
- The app then connects to Discord's gateway as you and pushes a presence update
- Tokens are stored on a docker volume, so a restart doesn't need a re-login

## setup

### configure and run

```bash
cp .env.example .env
docker compose up -d --build
```

open `http://<docker-host-ip>:8097` in your browser to use the dashboard.

#### link Discord

the shared Discord app has a registered `localhost` callback (pre-registered, nothing I can do about it). Discord only accepts *registered callbacks*, so use <http://localhost:8097> for the one-time link and click *connect discord* there.

say Docker and your browser are on different machine. Open a terminal *on your browser machine* and run the command below. replace `user` with the SSH username you use to log into the Docker machine, and `192.168.1.50 with the NAS's IP:

```bash
ssh -N -L 8097:127.0.0.1:8097 user@192.168.1.50
```

leave that terminal open while you visit <http://localhost:8097> in your laptop's browser and click *connect discord*. once Discord is linked, press `Ctrl+C` in the terminal and go back to the dashboard at the host's IP. the container refreshes the Discord tokens itself.

^^ this sucks a lot. I'm working on reducing the friction here, but Discord is very limiting and my options are horrible.

> note: media server urls must be reachable *from the container*.
> cover art also needs to be reachable by Discord's media proxy without server credentials.
> playback details still work when artwork is unavailable.

#### use your own Discord app (optional)

in the [Discord Developer Portal](https://discord.com/developers/applications), enable the Social SDK for your app and add `http://localhost:8097/auth/discord/callback` under **OAuth2 → Redirects**.
set `DISCORD_CLIENT_ID` in `.env` to your app's Application ID.
a bot token isn't used for Discord account linking.

enable **Public Client** to use it without a secret. if you keep your app confidential, set its `DISCORD_CLIENT_SECRET` in `.env`. for a different URL, register the exact callback in Discord, set `DISCORD_REDIRECT_URI` to it, and open the web ui at that callback's origin. if switching apps, unlink Discord, recreate the container with the new settings, and connect again.

## configuration

use the dashboard to connect your media servers and tweak presence. the **general**
panel also lets you reorder playback priority. settings saved in the dashboard
persist in `settings.json` and take precedence over the corresponding environment
variables.

with Docker Compose, use `.env` for variables already referenced in
`docker-compose.yml`. to set any other variable below, add it under the
`homelabrpc` service's `environment:` section.

### Discord

the shared homelabRPC app works with the defaults. set an application ID to use
your own app, and add a secret only if your app is confidential.

| env var | default | what it does |
|---|---|---|
| `DISCORD_CLIENT_ID` | `1579962581974646997` | Discord Application ID |
| `DISCORD_CLIENT_SECRET` | unset | OAuth client secret for a confidential Discord app |
| `DISCORD_REDIRECT_URI` | `http://localhost:8097/auth/discord/callback` | callback registered in the Discord app. the default uses the port from `LISTEN_ADDR` |
| `DISCORD_SCOPES` | `openid sdk.social_layer_presence` | OAuth scopes requested when linking Discord |
| `DISCORD_DEBUG` | `0` | set to `1` for verbose Discord gateway logging |

### media servers

for Jellyfin, supply the URL and an API key. for Plex, use **plex → connection → sign in with plex** to discover and select your servers, or set the URL and token manually. media server URLs must be reachable from the container.

| env var | default | what it does |
|---|---|---|
| `JELLYFIN_URL` | unset | Jellyfin base URL |
| `JELLYFIN_API_KEY` | unset | API key from the Jellyfin dashboard |
| `JELLYFIN_USERNAME` | unset | only track this Jellyfin user when set |
| `PLEX_URL` | unset | Plex base URL, or a comma-separated list of server URLs |
| `PLEX_TOKEN` | unset | Plex account token for manual setup |
| `PLEX_USERNAME` | unset | only track this Plex user when set |

### presence and artwork

| env var | default | what it does |
|---|---|---|
| `ACTIVITY_NAME` | unset | override all activity names. leave unset to use the per-source names below |
| `JELLYFIN_WATCHING_NAME` | `Jellyfin` | activity name for Jellyfin video |
| `JELLYFIN_LISTENING_NAME` | `Jellyfin` | activity name for Jellyfin audio |
| `PLEX_WATCHING_NAME` | `Plex` | activity name for Plex video |
| `PLEX_LISTENING_NAME` | `Plexamp` | activity name for Plex audio |
| `SHOW_PROGRESS` | `1` | include playback timestamps and progress in the presence |
| `SHOW_PAUSED` | `1` | keep presence visible while paused. set to `0` to clear it |
| `BADGE_MODE` | `pause` | cover badge: `off`, `logo`, `pause`, or `playpause` |
| `PAUSE_ICON_URL` | repo pause icon | public URL for the paused badge |
| `PLAY_ICON_URL` | repo play icon | public URL for the playing badge in `playpause` mode |
| `JELLYFIN_ICON_URL` | repo Jellyfin icon | public URL for the Jellyfin logo badge |
| `PLEX_ICON_URL` | repo Plex icon | public URL for the Plex logo badge |
| `LISTEN_ART` | `album` | Jellyfin audio artwork: `album` cover or `artist` photo when available |
| `LISTEN_HOVER` | `off` | listening cover hover text, also shown as the third line: `off`, `title`, or `album` |
| `PUBLIC_ART_URL` | unset | public base URL of homelabRPC for proxied cover art |
| `ART_RELAY` | `off` | set to `litterbox` to upload artwork from LAN-only Plex servers to a temporary public host |

### server

| env var | default | what it does |
|---|---|---|
| `POLL_INTERVAL_SECONDS` | `5` | seconds between media server checks, minimum `1` |
| `LISTEN_ADDR` | `:8097` | address and port the web server listens on inside the container |
| `DATA_DIR` | `/data` | directory for saved settings and Discord tokens. the supplied Compose file mounts a volume at `/data` |

## caveats

- presence is tied to your own account. it replaces your real client's presence while active!
- tokens in `/data/tokens.json` are sensitive. the volume is local to your server.

## project layout

```
cmd/server/        entrypoint, poll loop, media server -> activity mapping
internal/config/   env config
internal/discord/  oauth + gateway websocket client
internal/sources/  jellyfin + plex sessions pollers
internal/tokens/   json token persistence
internal/web/      7.css status page + oauth callback endpoints
```

Uses [7.css](https://github.com/khang-nd/7.css) components for the ui. The stylesheet is bundled with the Go server in `internal/web/assets/7.css`.
