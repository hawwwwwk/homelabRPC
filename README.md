# homelabRPC

shows your Jellyfin and Plex activity as Discord rich presence on your account. runs entirely on your server as a docker container, no desktop client needed!

movies and shows show up as *Watching*, music as *Listening*, with cover art,episode info, and elapsed time.

## how it works

- Polls the jellyfin `/sessions` and plex `/status/sessions` apis for what you're watching
- When both servers report playback at once, the configurable priority order breaks the tie.
- You log in once through Discord's device authorization flow: a user code and qr, no browser redirect needed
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

open the dashboard and click **sign in with discord**. a user code and a qr code show up. open the link on any device (your phone works great), log in to Discord and approve. the page updates on its own once you're linked.

the container should only need outbound internet access. this is Discord's device authorization flow (RFC 8628), the same one consoles use.

> note: media server urls must be reachable *from the container*.
> cover art also needs to be reachable by Discord's media proxy without server credentials. if your jellyfin instance is only local to your network, you'll need to use litterbox as an art relay. 
> playback details still work when artwork is unavailable.

#### BYODA (bring your own discord app, duh) (optional)

in the [Discord Developer Portal](https://discord.com/developers/applications), enable the Social SDK for your app.
set `DISCORD_CLIENT_ID` in `.env` to your app's Application ID.
a bot token isn't used for Discord account linking.

the device sign in needs no redirect registration and works with a public client, no secret. the older browser-redirect fallback still needs a callback: add `http://localhost:8097/auth/discord/callback` under **OAuth2 → Redirects**, set `DISCORD_REDIRECT_URI` to it, and open the web ui at that callback's origin. if you keep your app confidential, set its `DISCORD_CLIENT_SECRET` in `.env`.

## configuration

use the dashboard to connect your media servers and tweak presence. the **general** panel also lets you reorder playback priority. settings saved in the dashboard persist in `settings.json` and take precedence over the corresponding environment variables.

with Docker Compose, use `.env` for variables already referenced in `docker-compose.yml`. to set any other variable below, add it under the `homelabrpc` service's `environment:` section.

### Discord

the shared homelabRPC app works with the defaults.

| env var | default | what it does |
|---|---|---|
| `DISCORD_CLIENT_ID` | `1579962581974646997` | Discord Application ID |
| `DISCORD_CLIENT_SECRET` | unset | OAuth client secret for a confidential Discord app |
| `DISCORD_REDIRECT_URI` | `http://localhost:8097/auth/discord/callback` | callback for the browser-redirect fallback only. the default uses the port from `LISTEN_ADDR` |
| `DISCORD_SCOPES` | `openid sdk.social_layer_presence` | OAuth scopes requested when linking Discord |
| `DISCORD_DEBUG` | `0` | set to `1` for verbose Discord gateway logging |

### media servers

for Jellyfin, supply the URL and an API key. 
for Plex, use **plex → connection → sign in with plex** to discover and select your servers, or set the URL and token manually. 
*media server URLs must be reachable from the container.*

| env var | default | what it does |
|---|---|---|
| `JELLYFIN_URL` | unset | Jellyfin base URL |
| `JELLYFIN_API_KEY` | unset | API key from the Jellyfin dashboard |
| `JELLYFIN_USERNAME` | unset | only track this Jellyfin user when set |
| `PLEX_URL` | unset | Plex base URL, or a comma-separated list of server URLs (this gets automatically set when signing in) |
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
| `PRESENCE_STATUS` | `online` | status published with the activity: `online`, `dnd`, or `idle`. discord requires one on every update, so the dashboard lets you pick it live |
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
| `ENABLED` | `1` | master switch. set to `0` to stop all presence work: no media server polling, no discord presence. the dashboard toggle controls this live |
| `POLL_INTERVAL_SECONDS` | `5` | seconds between media server checks, minimum `1` |
| `LISTEN_ADDR` | `:8097` | address and port the web server listens on inside the container |
| `DATA_DIR` | `/data` | directory for saved settings and Discord tokens. the supplied Compose file mounts a volume at `/data` |
| `AUTH_PASSWORD` | unset | dashboard login password. unset keeps the dashboard open, see [dashboard auth](#dashboard-auth) |
| `AUTH_PASSWORD_FILE` | unset | path to a file holding the password, for docker secrets. set this or `AUTH_PASSWORD`, not both |

### dashboard auth

by default the dashboard has no login: anyone who can reach the port can view the status page, change settings and unlink your discord account. if the port is lan-only and that's fine for you, leave it be. the startup log warns loudly when auth is off. otherwise set a password:

```
AUTH_PASSWORD=some-long-passphrase
```

with docker secrets this is nicer, because the password then stays out of `docker inspect` and your shell history:

```yaml
services:
  homelabrpc:
    environment:
      AUTH_PASSWORD_FILE: /run/secrets/dashboard_password
    secrets:
      - dashboard_password
secrets:
  dashboard_password:
    file: ./dashboard_password.txt
```

what turns on with a password:

- a login page at `/login` matching the dashboard. sessions last 7 days and slide forward while you keep using them, and they're stored in `/data/sessions.json` so restarting the container does not kick you back to the login page
- the session cookie is httponly and samesite lax, and gets the secure flag when the request arrives over https, either directly or through a reverse proxy sending `X-Forwarded-Proto: https`
- csrf protection on every mutating request, so a foreign page can't drive your session
- login rate limiting: 5 wrong guesses per ip per 10 minutes
- the artwork endpoints and the discord oauth callback stay public, because discord has to fetch those unauthenticated

the password only comes from the environment or the secret file, never from settings.json, and it's never logged or echoed back to the browser. changing it means restarting the container, and it also drops every stored session, so browsers have to sign in again.

## caveats

- tokens in `/data/tokens.json` and sessions in `/data/sessions.json` are sensitive. the volume is local to your server.
- with dashboard auth disabled (the default) the whole dashboard is open to anyone who can reach the port. set `AUTH_PASSWORD` or `AUTH_PASSWORD_FILE` if that's not what you want.

## project layout

```
cmd/server/        entrypoint, poll loop, media server -> activity mapping
internal/auth/     dashboard login: sessions, csrf, login rate limiting
internal/config/   env config
internal/discord/  oauth + gateway websocket client
internal/sources/  jellyfin + plex sessions pollers
internal/tokens/   json token persistence
internal/web/      7.css status page + oauth + device flow endpoints
```

Uses [7.css](https://github.com/khang-nd/7.css) components for the ui. The stylesheet is bundled with the Go server in `internal/web/assets/7.css`.

## to-do
- Dashboard authentication or security documentation
- Optional idle disconnection
- Gateway protocol stability
- Option for extra/custom litterbox endpoint

## AI disclosure
this project was heavily AI assisted. tools used were Codex & Qwen 4. everything has been tested by hand and all executive decisions were made by maintainers. all docs and code were examined and scrutinised before publishing.
