# homelabRPC

Publishes your jellyfin and plex activity as Discord rich presence on your own
account. Runs entirely on your server as a docker container, no desktop client
needed.

Movies and shows show up as **Watching**, music as **Listening**, with cover art,
episode info, and elapsed time. Both servers can run at once.

## how it works

- Polls the jellyfin `/sessions` and plex `/status/sessions` apis for what
  you're watching
- When both servers report playback at once, the configurable priority order
  (general settings in the web ui) picks the winner: actively playing beats
  paused, priority breaks ties between jellyfin watching, jellyfin listening,
  plex watching and plex listening
- A small "please fix" panel beside the page flags first-run issues with a
  jump to the setting that resolves them: linking discord, connecting a media
  server, adding your jellyfin api key, pinning your username when the server
  lists several users, and a nudge to play something once everything is set up
- You log in once through Discord's OAuth (a link button on a tiny web page)
- The app then connects to Discord's gateway as you and pushes a presence update
- Tokens are stored on a docker volume, so a restart doesn't need a re-login

## setup

### get your media server credentials

- **jellyfin**: dashboard → **Advanced** → **API Keys** → add a new key.
- **plex**: once the web ui is up, open **plex → connection** and hit
  **sign in with plex**, then pick which of your servers to track from the list
  it discovers. (`PLEX_URL`/`PLEX_TOKEN` env vars still work
  as a headless override. the token is the same `X-Plex-Token` value, see the
  [official guide](https://support.plex.tv/articles/204059436-finding-your-plex-token/).)

### configure and run

```bash
cp .env.example .env
docker compose up -d --build
```

then open <http://localhost:8097> and hit **connect discord**.
the default uses the homelabRPC Discord app, so you only need to approve access
to your Discord account.

if Docker runs on a different machine, run this from the machine with your
browser, then open the same localhost URL to link Discord:

```bash
ssh -N -L 8097:127.0.0.1:8097 user@homelab
```

you can close the tunnel after linking. the container refreshes the Discord
tokens itself.

> note: media server urls must be reachable *from the container*.
> cover art also needs to be reachable by Discord's media proxy without server
> credentials.
> playback details still work when artwork is unavailable.

#### use your own Discord app (optional)

in the [Discord Developer Portal](https://discord.com/developers/applications),
enable the Social SDK for your app and add
`http://localhost:8097/auth/discord/callback` under **OAuth2 → Redirects**.
set `DISCORD_CLIENT_ID` in `.env` to your app's Application ID.
a bot token isn't used for Discord account linking.

enable **Public Client** to use it without a secret. if you keep your app
confidential, set its `DISCORD_CLIENT_SECRET` in `.env`. for a different URL,
register the exact callback in Discord, set `DISCORD_REDIRECT_URI` to it, and
open the web ui at that callback's origin. if switching apps, unlink Discord,
recreate the container with the new settings, and connect again.

## configuration

| env var | required | default | what |
|---|---|---|---|
| `DISCORD_CLIENT_SECRET` | only for a confidential app | none | client secret for your own confidential Discord app |
| `JELLYFIN_URL` | no | none | jellyfin base url |
| `JELLYFIN_API_KEY` | no | none | jellyfin api key |
| `PLEX_URL` | no | (via ui) | plex base url, comma-separated for multiple servers, normally set by the web ui sign-in |
| `PLEX_TOKEN` | no | (via ui) | plex token, normally set by the web ui sign-in |
| `DISCORD_CLIENT_ID` | no | `1579962581974646997` | override for your own Discord app |
| `DISCORD_REDIRECT_URI` | no | `http://localhost:8097/auth/discord/callback` | must match the app's redirect |
| `JELLYFIN_USERNAME` | no | (all users) | only track this jellyfin user |
| `PLEX_USERNAME` | no | (all users) | only track this plex user |
| `ACTIVITY_NAME` | no | (blank) | global override for every activity name, blank uses the per-source names |
| `JELLYFIN_WATCHING_NAME` | no | `Jellyfin` | activity name while watching jellyfin video |
| `JELLYFIN_LISTENING_NAME` | no | `Jellyfin` | activity name while listening to jellyfin audio |
| `PLEX_WATCHING_NAME` | no | `Plex` | activity name while watching plex video |
| `PLEX_LISTENING_NAME` | no | `Plexamp` | activity name while listening to plex audio |
| `PAUSE_ICON_URL` | no | pause icon from this repo | public image url shown as the small image badge while paused |
| `PLAY_ICON_URL` | no | play icon from this repo | public image url shown as the small image badge while playing in play/pause badge mode |
| `JELLYFIN_ICON_URL` | no | jellyfin icon from this repo | public image url for the jellyfin logo badge |
| `PLEX_ICON_URL` | no | plex icon from this repo | public image url for the plex logo badge |
| `PUBLIC_ART_URL` | no | (blank) | public base url of this server, enables padded square artwork proxied through it |
| `ART_RELAY` | no | `off` | where artwork from lan-only servers is uploaded for discord to fetch: `litterbox` or `off` |
| `SHOW_PROGRESS` | no | `1` | include the playback progress bar in the presence |
| `SHOW_PAUSED` | no | `1` | keep the presence visible while paused, `0` clears it instead |
| `LISTEN_ART` | no | `album` | listening artwork: `album` cover or `artist` photo (needs artist images in jellyfin) |
| `LISTEN_HOVER` | no | `off` | cover hover / third line on listening cards: `off`, `title` or `album` (discord uses one field for both) |
| `POLL_INTERVAL_SECONDS` | no | `5` | how often to check the media servers |
| `LISTEN_ADDR` | no | `:8097` | web ui listen address |
| `DATA_DIR` | no | `/data` | where tokens.json lives |
| `DISCORD_DEBUG` | no | `0` | `1` for verbose gateway logging |

## caveats

- presence is tied to your own account. it replaces your real client's presence
  while active.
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

Use [7.css](https://github.com/khang-nd/7.css) components for new web UI.
The stylesheet is bundled with the Go server in `internal/web/assets/7.css`.
