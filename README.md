# homelabRPC

Publishes your jellyfin activity as Discord rich presence on your own account.
Runs entirely on your server as a docker container — no desktop client needed.

Movies and shows show up as **Watching**, music as **Listening**, with cover art,
episode info, and elapsed time. Plex support planned for later.

## how it works

- Polls the jellyfin `/sessions` api for what you're watching
- You log in once through Discord's OAuth (a link button on a tiny web page)
- The app then connects to Discord's gateway as you and pushes a presence update
- Tokens are stored on a docker volume, so a restart doesn't need a re-login

## setup

### 1. create a discord application

1. go to <https://discord.com/developers/applications> → **New Application**
2. under **Rich Presence → Social SDK**, fill out the form requesting
   `sdk.social_layer_presence` scope. you need Discord to enable this for your
   app before the presence part works.
3. under **OAuth2 → General**:
   - copy the **Client ID** and **Client Secret**
   - add a redirect: `http://localhost:8097/auth/discord/callback`
     (adjust if you expose the web ui differently)

### 2. get a jellyfin api key

jellyfin dashboard → **Advanced** → **API Keys** → add a new key.

### 3. configure and run

```bash
cp .env.example .env
# fill in DISCORD_CLIENT_ID, DISCORD_CLIENT_SECRET, JELLYFIN_URL, JELLYFIN_API_KEY
docker compose up -d --build
```

then open <http://localhost:8097> and hit **connect discord**.

> note: `JELLYFIN_URL` must be reachable *from the container*. if jellyfin runs
> in another container, use its container name (e.g. `http://jellyfin:8096`) or
> `http://host.docker.internal:8096` depending on your setup.
> cover art also needs to be reachable by Discord's media proxy without Jellyfin
> credentials. playback details still work when artwork is unavailable.

## configuration

| env var | required | default | what |
|---|---|---|---|
| `DISCORD_CLIENT_ID` | yes | — | from the discord app |
| `DISCORD_CLIENT_SECRET` | yes | — | from the discord app |
| `JELLYFIN_URL` | yes | — | jellyfin base url, no trailing slash |
| `JELLYFIN_API_KEY` | yes | — | jellyfin api key |
| `DISCORD_REDIRECT_URI` | no | `http://localhost:8097/auth/discord/callback` | must match the app's redirect |
| `JELLYFIN_USERNAME` | no | (all users) | only track this jellyfin user |
| `ACTIVITY_NAME` | no | `Jellyfin` | the activity title line |
| `POLL_INTERVAL_SECONDS` | no | `5` | how often to check jellyfin |
| `LISTEN_ADDR` | no | `:8097` | web ui listen address |
| `DATA_DIR` | no | `/data` | where tokens.json lives |
| `DISCORD_DEBUG` | no | `0` | `1` for verbose gateway logging |

## caveats

- the `sdk.social_layer_presence` scope requires Discord to approve your app via
  the Social SDK form — without it, login works but presence won't.
- presence is tied to your own account. it replaces your real client's presence
  while active.
- tokens in `/data/tokens.json` are sensitive — the volume is local to your server.

## project layout

```
cmd/server/        entrypoint, poll loop, jellyfin -> activity mapping
internal/config/   env config
internal/discord/  oauth + gateway websocket client
internal/sources/  jellyfin sessions poller
internal/tokens/   json token persistence
internal/web/      7.css status page + oauth callback endpoints
```

Use [7.css](https://github.com/khang-nd/7.css) components for new web UI.
The stylesheet is bundled with the Go server in `internal/web/assets/7.css`.
