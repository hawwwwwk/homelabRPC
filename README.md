this will be de-slopped soon i promise :sob:

# homelabRPC

Publishes your jellyfin and plex activity as Discord rich presence on your own
account. Runs entirely on your server as a docker container, no desktop client
needed.

Movies and shows show up as **Watching**, music as **Listening**, with cover art,
episode info, and elapsed time. Both servers can run at once. whichever one is
actively playing wins the presence.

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

### 1. get the discord client secret

the discord application ships with the container (client id
`1579962581974646997`), you just need its client secret:

1. go to <https://discord.com/developers/applications> → open the **homelab rpc**
   application
2. under **OAuth2 → General**, copy the **Client Secret**
3. make sure the redirect `http://localhost:8097/auth/discord/callback` is listed
   (adjust if you expose the web ui differently)

### 2. get your media server credentials

at least one server is required, both can be configured at once:

- **jellyfin**: dashboard → **Advanced** → **API Keys** → add a new key.
- **plex**: nothing to set up here. once the web ui is up, open
  **plex → connection** and hit **sign in with plex**: you get a short code to
  approve at plex.tv, then pick which of your servers to track from the list it
  discovers (multiple servers can be picked, whatever is playing wins). no
  token digging through devtools. (`PLEX_URL`/`PLEX_TOKEN` env vars still work
  as a headless override. the token is the same `X-Plex-Token` value, see the
  [official guide](https://support.plex.tv/articles/204059436-finding-your-plex-token/).)

### 3. configure and run

```bash
cp .env.example .env
# fill in DISCORD_CLIENT_SECRET plus JELLYFIN_URL/JELLYFIN_API_KEY
# (plex is added from the web ui afterwards, no env needed)
docker compose up -d --build
```

then open <http://localhost:8097> and hit **connect discord**.

> note: media server urls must be reachable *from the container*. if jellyfin or
> plex runs in another container, use its container name (e.g.
> `http://jellyfin:8096`, `http://plex:32400`) or `http://host.docker.internal`
> depending on your setup.
> cover art also needs to be reachable by Discord's media proxy without server
> credentials. set `PUBLIC_ART_URL` to the public address of this container and
> artwork gets proxied through it (padded square, no credentials exposed).
> playback details still work when artwork is unavailable.

## configuration

| env var | required | default | what |
|---|---|---|---|
| `DISCORD_CLIENT_SECRET` | yes | none | client secret of the shipped discord app |
| `JELLYFIN_URL` | yes* | none | jellyfin base url, no trailing slash |
| `JELLYFIN_API_KEY` | yes* | none | jellyfin api key |
| `PLEX_URL` | no | (via ui) | plex base url, comma-separated for multiple servers, normally set by the web ui sign-in |
| `PLEX_TOKEN` | no | (via ui) | plex token, normally set by the web ui sign-in |
| `DISCORD_CLIENT_ID` | no | `1579962581974646997` | shipped app, override for your own |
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

\* required unless plex is configured. at least one media server has to be set
up before the rpc polls anything: jellyfin via these env vars, or plex via the
web ui sign-in. running both is fine.

## caveats

- the `sdk.social_layer_presence` scope requires Discord approval via the Social
  SDK form. the shipped app already has this, but if you override with your own
  application you'll need to request it.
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
