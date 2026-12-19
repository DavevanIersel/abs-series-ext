# abs-series-ext

A **Missing & Upcoming** block for Audiobookshelf series pages — it tells you which
volumes of a series you own, which ones exist on Audible that you do not own, and
which ones are still coming.

```
┌──────────┐    ┌───────────┐    ┌────────────────┐    ┌────────────────┐
│ browser  │───▶│ abs-theme │───▶│ abs-series-ext │───▶│ audiobookshelf │
└──────────┘    └───────────┘    └────────────────┘    └────────────────┘
                                     injects a script
                                     + proxies everything
```

It is a **sidecar**: it never patches, rebuilds, inspects the database of, or writes
to Audiobookshelf. Update ABS as often as you like — this container keeps working.
Removing it puts you back exactly where you started.

## What you get

On a series page the missing volumes appear as **dimmed cards interleaved with your own
books in volume order** — #1, #2, **#3**, **#4**, #5, … — rendered by Audiobookshelf
itself:
- **Not in library** — released volumes you do not own appear as dimmed cards with a
  dashed outline and a `Not in library` label
- **Coming &lt;date&gt;** — announced/pre-order volumes appear (less dimmed) with the
  release date both on the card label and under the title
- Clicking a missing/upcoming card opens that book on **Audible** in a new tab (ABS has
  no page for a book you don't own); the card shows an `Audible ↗` badge on hover.
  Links use `?ipRedirectOverride=true` so Audible does not bounce visitors outside the
  store's country to their local storefront's home page, and the storefront follows
  `AUDIBLE_REGION` (`audible.com`, `.co.uk`, `.de`, …) — ASINs differ per marketplace,
  so set this to the store you actually buy from
- Cards keep the same size, corner radius and typography as your own cards and carry
  the volume badge (`#3`) and author
- Your real book cards stay real book cards: clicking, hover controls, context menus
  and progress all keep working
- English editions only; omnibus/box-sets and other-language editions are filtered out
- Series where you own every volume are **left completely untouched** — the grid is only
  re-laid out when there is something to interleave
- Series are re-checked by the background worker (or on demand when you open them); there is no extra button in the UI
- Results are cached per series (default 24 h) and the rest of the library is warmed in
  the background after anyone opens one series

Nothing is stored in ABS. The cards are informational (missing ones simply link out to
Audible) and only visible in the **web UI** (the phone apps render their own native
screens and are unaffected).

## Requirements

- Audiobookshelf **2.36+** (tested on 2.36.0; the UI hooks are version-tolerant)
- Outbound HTTPS access to `api.audible.com` (or your regional host)
- Only the web UI is affected — NanoHive/abs-theme is supported and recommended but not required

## Run it (compose)

Add the service and point your existing proxy at it:

```yaml
services:
  abs-series-ext:
    image: ghcr.io/davevaniersel/abs-series-ext:latest   # or: build: ./abs-series-ext
    container_name: abs-series-ext
    restart: unless-stopped
    environment:
      ABS_UPSTREAM: "http://audiobookshelf:80"
      AUDIBLE_REGION: "com"          # com, de, co.uk, ca, au, in, es, fr, it
      CACHE_TTL_HOURS: "24"
      INJECT: "true"                 # false = proxy only, no UI change
      ABS_API_TOKEN: "${ABS_API_TOKEN:-}"   # ABS API key: enables the background worker
      NOTIFY: "true"                 # notifications (needs the ntfy block below)
      NTFY_URL: "http://ntfy:80"
      NTFY_TOPIC: "${NTFY_TOPIC:-absx}"
      NTFY_TOKEN: "${NTFY_TOKEN:-}"  # write-only token from ntfy
      NOTIFY_MIN_PROGRESS: "0.10"
      NOTIFY_MAX_PER_DAY: "5"
      NOTIFY_QUIET_HOURS: "23:00-07:00"
      ABS_PUBLIC_URL: "${ABS_PUBLIC_URL:-}"   # enables the "Audiobookshelf" button
      TZ: "Europe/Amsterdam"
    volumes:
      - ./series-ext:/data           # cache + downloaded covers
    networks: [internal]
    expose: ["80"]
    depends_on: [audiobookshelf]

  abs-theme:
    # ...
    environment:
      ABS_UPSTREAM: "http://abs-series-ext:80"   # was http://audiobookshelf:80

  ntfy:
    image: binwiederhier/ntfy:latest
    container_name: ntfy
    restart: unless-stopped
    command: serve
    environment:
      NTFY_BASE_URL: "${NTFY_BASE_URL:-http://localhost:8085}"
      NTFY_BEHIND_PROXY: "${NTFY_BEHIND_PROXY:-false}"
      TZ: "Europe/Amsterdam"
    volumes:
      - ./ntfy/server.yml:/etc/ntfy/server.yml:ro   # auth config, see Notifications
      - ./ntfy/data:/var/cache/ntfy                 # users, tokens, message cache
    ports:
      - 8085:80
    networks: [internal]
```

Build and start:

```bash
docker compose build abs-series-ext
docker compose up -d
```

## Deploying on a Synology NAS (Container Manager)

The image is published to GitHub Container Registry on every push to `main`
(`linux/amd64` + `linux/arm64`), so the NAS needs nothing but the image name.

The NAS stack keeps `audiobookshelf` exactly as it is — only `abs-theme`'s upstream
changes, so ABS keeps updating normally.

1. Add the `abs-series-ext` service from the snippet above to the stack's
   `docker-compose.yml` and change `abs-theme`'s `ABS_UPSTREAM` to
   `http://abs-series-ext:80`. Add `abs-series-ext` to `abs-theme`'s `depends_on`.
2. Start the extension **before** switching traffic, so ABS stays reachable throughout:

   ```bash
   sudo docker compose pull abs-series-ext
   sudo docker compose up -d abs-series-ext
   sudo docker ps --filter name=abs-series-ext      # wait for (healthy)
   ```

3. Cut over, then verify:

   ```bash
   sudo docker compose up -d abs-theme
   sudo docker exec abs-series-ext wget -qO- http://127.0.0.1:80/series-ext/api/health
   ```

4. Open any series page through your usual URL - the gaps appear on their own (opening a series re-checks it if the stored data is older than `CACHE_TTL_HOURS`).
5. Notifications are optional and additive — add the `ntfy` service, create the two
   tokens, add the `ntfy.example.com` public hostname to the existing tunnel, and put
   `ABS_API_TOKEN`, `NTFY_TOPIC`, `NTFY_TOKEN`, `NTFY_BASE_URL`, `NTFY_BEHIND_PROXY` in
   the stack's `.env` (see *Self-hosted ntfy behind the Cloudflare tunnel*). Synology's
   Container Manager only accepts env vars for standalone containers, not for compose
   projects, so those values belong in `.env` next to `docker-compose.yml`, not in the
   project's web UI.

Building from source on the NAS also works (`build: ./abs-series-ext` with the source
copied into the project folder) — useful only when testing unreleased changes.

> **Synology project names.** Container Manager names a project after its folder in
> snake_case (`audiobookshelf_with_libation`), while the `docker compose` CLI derives it from
> the folder name without separators (`audiobookshelfwithlibation`). A CLI command from that
> folder then looks for its own project, finds no such container and reports
> `service "x" is not running` — even though the container is up. Either use Container
> Manager's UI, or pass the name explicitly:
> `sudo docker compose -p audiobookshelf_with_libation up -d abs-series-ext`. For one-off
> commands, `docker exec <container> …` sidesteps the whole question.

Undo the cutover at any time by pointing `abs-theme` back at `http://audiobookshelf:80`
and running `sudo docker compose up -d abs-theme` — that is a ~2 second container
recreate and leaves the extension running but unused.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `ABS_UPSTREAM` | `http://audiobookshelf:80` | Where ABS actually listens |
| `ABS_API_TOKEN` | *(unset)* | ABS API key. Enables the **background worker** (unattended syncing); without it the extension still works on demand when you browse |
| `WORKER` | `true` | Run the background sync loop at all |
| `REFRESH_INTERVAL_HOURS` | `12` | How often the worker looks for stale series |
| `MAX_REFRESH_PER_RUN` | `40` | Cap on series re-checked per worker cycle (Audible is throttled ~0.7 s/request) |
| `AUDIBLE_REGION` | `com` | Marketplace: `com`, `de`, `co.uk`, `ca`, `au`, `in`, `es`, `fr`, `it`. Must match the store you buy from — each marketplace has its own ASINs, so changing it needs `docker compose exec abs-series-ext rm -rf /data/series` (or wait for the TTL) to re-resolve |
| `AUDIBLE_API_HOST` | *(unset)* | Override the host entirely |
| `CACHE_TTL_HOURS` | `24` | How long a series result is considered fresh |
| `INJECT` | `true` | `false` disables the UI injection (proxy keeps working) |
| `NOTIFY` | `true` | Send push notifications when `NTFY_URL` + `NTFY_TOPIC` are set |
| `NTFY_URL` | *(unset)* | e.g. `http://ntfy:80` (self-hosted) or `https://ntfy.sh` |
| `NTFY_TOPIC` | *(unset)* | Topic to publish to; subscribe to it in the phone app |
| `NTFY_TOKEN` | *(unset)* | Bearer token when the topic is protected |
| `NOTIFY_USER` | *(token owner)* | ABS username/id whose listening progress decides "invested" |
| `NOTIFY_MIN_PROGRESS` | `0.10` | Progress (0–1) needed in at least one volume of a series |
| `NOTIFY_MAX_PER_DAY` | `5` | Daily push cap |
| `NOTIFY_QUIET_HOURS` | `23:00-07:00` | No pushes in this window; they queue and go out after it |
| `ABS_PUBLIC_URL` | *(unset)* | Public base URL of Audiobookshelf incl. base path, e.g. `https://abs.example/audiobookshelf`. Adds an "Audiobookshelf" button next to "Audible" that opens the series page |
| `NOTIFY_ICON_URL` | *(unset)* | Optional PNG/JPEG shown as the notification's large icon (the cover already goes in `attach`) |
| `NOTIFY_AUDIBLE_LINK` | `direct` | `direct` links straight to `audible.<tld>/pd/<ASIN>`; `ext` links to `<ABS_PUBLIC_URL>/series-ext/go/<ASIN>`, which redirects there. Use `ext` when tapping opens the Audible **app** and it claims the title is "not available in your country" — the app resolves ASINs against the device's store, while a browser follows the redirect to the right marketplace. Requires `ABS_PUBLIC_URL` |
| `MCP_TOKEN` | *(unset)* | Bearer token for the built-in MCP endpoint at `/series-ext/mcp`. Unset = the endpoint is disabled (404). It can be the same value as the `abs-mcp` bearer token: `MCP_TOKEN: ${ABS_AUTH_TOKEN}` in compose |
| `PREFETCH` | `true` | Warm the rest of the library after a series is opened |
| `PREFETCH_MIN_INTERVAL_HOURS` | `6` | Don't re-walk a library more often than this |
| `MAX_PREFETCH_PER_RUN` | `60` | Cap on series warmed per run |
| `DATA_DIR` | `/data` | Cache location |
| `LISTEN_ADDR` | `:80` | Listen address |
| `LOG_REQUESTS` | `false` | Verbose logging |

### Background syncing

A tested preset for a library of ~80 series: `CACHE_TTL_HOURS=24` (each series re-checked
once a day), `REFRESH_INTERVAL_HOURS=6` (four short cycles instead of one long one),
`MAX_REFRESH_PER_RUN=40`. Keep `CACHE_TTL_HOURS` above `0` in normal operation — `0` means
"always stale", so every cycle and every page view re-queries Audible.

With `ABS_API_TOKEN` set (ABS -> **Settings -> API Keys**), a worker keeps the database
current without anyone opening a page: it discovers every series in every book library
and re-checks whatever is older than `CACHE_TTL_HOURS`, `MAX_REFRESH_PER_RUN` series per
cycle, every `REFRESH_INTERVAL_HOURS`. The token stays inside the container and is only
used for read-only API calls.

Without a token nothing breaks: the extension still refreshes the series you actually
open (the pre-worker behaviour) and serves everything already stored.

### Notifications

Set `NTFY_URL` + `NTFY_TOPIC` and the worker pushes to **ntfy** (install the phone app and
subscribe to the topic). A push is sent only when both hold:

1. **You are invested in the series** — at least one volume has `NOTIFY_MIN_PROGRESS`
   (default 10%) listening progress for `NOTIFY_USER` (default: the user the API token
   belongs to).
2. **Something changed** since the previous check:

| Kind | Meaning |
|---|---|
| `new_release` | a released volume that was not in the previous snapshot |
| `new_upcoming` | a pre-order / announced volume newly discovered |
| `date_change` | an upcoming volume's release date moved |
| `release_day` | a volume reached its release date |

Deliveries are one push per volume — a grouped message would carry one cover, one date
range and one ambiguous link for several different books. Each volume/kind pair notifies
**once** (a ledger lives in SQLite), `NOTIFY_MAX_PER_DAY` caps the pushes per day, and
anything generated during `NOTIFY_QUIET_HOURS` waits and goes out on the next flush (the
worker retries every 15 minutes). The first scan of a series never notifies — it only
records a baseline. Two flushes never run concurrently, so a manual refresh racing the
worker cannot deliver the same volume twice or leave one behind.

What a push contains:

| Field | Value |
|---|---|
| title | the volume's own title (`The Land: Catacombs`); a bare "Book 7" falls back to `Chaos Seeds #7` |
| body | the series context in bold — **only if the title does not already contain it** — then released/upcoming date, runtime, or `old → new date (+99 days)` for a move |
| attachment | the Audible cover (external URL, downloaded by the phone; ntfy needs `attachment-cache-dir`) |
| emoji | 📚🆕 new volume, 📅 pre-order, ⏳ date moved, 🎉 out today |
| priority | 3 · 2 · 2 · 4, so only "out today" pops over |
| buttons | `Audible`, plus `Audiobookshelf` when `ABS_PUBLIC_URL` is set |
| tap | opens the Audible product page (or `/series-ext/go/<ASIN>`, see `NOTIFY_AUDIBLE_LINK`) |

The queue is durable: if ntfy is down or restarting, messages stay pending and are retried.
Flushes are serialised, so a manual refresh racing the worker cannot deliver a push twice.


### Self-hosted ntfy behind the Cloudflare tunnel

The compose block above runs ntfy with `./ntfy/server.yml`, which turns authentication on
and denies everything by default — the container is reachable from the internet, so that
matters:

```yaml
base-url: "http://localhost:8085"   # override with NTFY_BASE_URL (https://ntfy.example.com)
listen-http: ":80"
cache-file: "/var/cache/ntfy/cache.db"
cache-duration: "24h"
attachment-cache-dir: "/var/cache/ntfy/attachments"   # required for cover images
auth-file: "/var/cache/ntfy/user.db"
auth-default-access: "deny-all"
enable-login: true                  # web UI at /, handy to read what was sent
keepalive-interval: "45s"           # stays under Cloudflare's idle cutoff for SSE
behind-proxy: false                 # true on the NAS (cloudflared in front)
```

Two users, one token each: `publisher` may only **write** to the topic (the sidecar) and
your own user may **read**. Create them once — they are stored in `./ntfy/data/user.db`,
so they survive container updates:

```bash
docker compose exec -e NTFY_PASSWORD='choose-a-long-password' ntfy ntfy user add --role=user publisher
docker compose exec -e NTFY_PASSWORD='choose-a-long-password' ntfy ntfy user add --role=user dave
docker compose exec ntfy ntfy access publisher absx write-only
docker compose exec ntfy ntfy access dave absx read-write
docker compose exec ntfy ntfy token add --label=sidecar publisher   # -> tk_... for NTFY_TOKEN
docker compose exec ntfy ntfy token add --label=phone dave          # -> tk_... for the phone app
```

Put the `sidecar` token in `.env` as `NTFY_TOKEN=` (plus `NTFY_TOPIC=absx`) and
`docker compose up -d abs-series-ext`.

Expose it through the **existing** tunnel (no new container, no new credentials): the
tunnel is remotely managed, so in the Cloudflare dashboard add a public hostname —
Zero Trust → Networks → Tunnels → your tunnel → Public Hostname:

| Public hostname | Path | Service |
|---|---|---|
| `ntfy.example.com` | *(empty)* | `http://ntfy:80` |

Then set in `.env` on the NAS and recreate ntfy:

```
NTFY_BASE_URL=https://ntfy.example.com
NTFY_BEHIND_PROXY=true
```

`cloudflared` must share the `internal` network with `ntfy` (it already does if it is in
the same compose file). Do **not** put Cloudflare Access in front of this hostname — the
phone app cannot authenticate to it. ntfy's own tokens are the access control.
`keepalive-interval: 45s` keeps the app's stream under Cloudflare's ~100 s idle cutoff.

Phone: install the ntfy app → *Add subscription* → server `https://ntfy.example.com`,
topic `absx`, and paste the `phone` token under *Settings → Access token*. Tapping a
notification opens the Audible page for that volume.

> Instant delivery when the app is closed relies on Android keeping the connection.
> If your phone is aggressive about background apps, enable ntfy's upstream
> (`NTFY_UPSTREAM_BASE_URL: "https://ntfy.sh"`) so it can use Firebase, or set the app's
> subscription to *Instant* and exclude it from battery optimisation.

Revert notifications without touching anything else: set `NOTIFY: "false"` (or drop the
`NOTIFY_*`/`NTFY_*` vars) and `docker compose up -d abs-series-ext`. Removing the `ntfy`
service afterwards is safe — nothing else references it.
### MCP server

The same container also serves an **MCP** (Model Context Protocol) endpoint over
Streamable HTTP, so an AI client can ask which Audible volumes exist for the series in the
library - the gap data Audiobookshelf itself does not have.

| | |
|---|---|
| Endpoint | `https://<abs-host><base-path>/series-ext/mcp`, or `https://<mcp-host>/mcp` when a hostname points straight at this container |
| Auth | `Authorization: Bearer <MCP_TOKEN>`; an unset `MCP_TOKEN` disables the endpoint (404). Reusing the `abs-mcp` token is fine: `MCP_TOKEN: ${ABS_AUTH_TOKEN}` |
| Transport | Streamable HTTP, JSON-RPC 2.0. `initialize` returns `Mcp-Session-Id`; send that header on every later request. Notifications get `202`, `GET` is `405` (no SSE stream), `DELETE` ends the session |
| Health | `/series-ext/api/health` shows `"mcp": true` when enabled |

Tools (all read-only except `refresh_series`, which re-checks Audible):

| Tool | What it answers |
|---|---|
| `series_list` (`query?`, `limit?`) | every series with owned / missing / upcoming counts |
| `series_gaps` (`series`) | one series in full: owned, missing (release date, runtime, narrators, ASIN, Audible link), upcoming |
| `upcoming_volumes` (`days?`, `limit?`) | announced volumes across all series, soonest first, with days until release |
| `missing_volumes` (`query?`, `limit?`) | everything that exists on Audible but is not in the library |
| `recent_notifications` (`limit?`) | what the notification worker has pushed |
| `refresh_series` (`series`) | re-check one series against Audible now, then return its gaps |
| `extension_status` | version, index size, worker last run |

`series` accepts a series name (case-insensitive, partial when unique) or the
Audiobookshelf series id.

Quick check (`initialize`, `tools/list`, `tools/call`):

```bash
T=<MCP_TOKEN>; U=https://<abs-host><base-path>/series-ext/mcp
curl -si -X POST "$U" -H "Authorization: Bearer $T" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"0"}}}'
SID=<Mcp-Session-Id from the response>
curl -s -X POST "$U" -H "Authorization: Bearer $T" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -H "Mcp-Session-Id: $SID" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"series_gaps","arguments":{"series":"Chaos Seeds"}}}'
```

**Exposing it on the NAS.** Two options, both over the tunnel that is already in the stack:

* *No dashboard change*: the URL above (`.../series-ext/mcp` on the Audiobookshelf hostname)
  already reaches the extension. That hostname is publicly reachable, so `MCP_TOKEN` is the
  only guard; use a long random value.
* *Recommended, same shape as `abs-mcp`*: add a tunnel **Public Hostname** (for example
  `absmcp-ext.your-zone`) with service `http://abs-series-ext:80`, put a Cloudflare
  **Access** application in front of it with a **Service Auth** policy (service token), and
  set `MCP_TOKEN` in `.env`. The client then sends `CF-Access-Client-Id`,
  `CF-Access-Client-Secret` and `Authorization: Bearer <MCP_TOKEN>`; the root README section
  *Read-only MCP server (abs-mcp)* walks through the same steps.

VS Code (`.mcp.json`):

```json
{
  "mcpServers": {
    "abs-series-ext": {
      "type": "http",
      "url": "https://absmcp-ext.<your-zone>/mcp",
      "headers": {
        "Authorization": "Bearer ${SERIES_EXT_MCP_TOKEN}",
        "CF-Access-Client-Id": "${CF_ACCESS_CLIENT_ID}",
        "CF-Access-Client-Secret": "${CF_ACCESS_CLIENT_SECRET}"
      },
      "tools": ["*"]
    }
  }
}
```

### Data

Everything the extension knows lives in SQLite at `/data/absx.db`:

| Table | Contents |
|---|---|
| `series` | one row per series: name, author, status, timestamps, serialised payload |
| `volumes` | one row per missing/upcoming volume: ASIN, sequence, title, release date, narrators, cover URL, `first_seen` / `last_seen` (the basis for notifications) |

Covers are JPEGs in `/data/covers`; the JSON files from older versions are imported once
(when the database is empty) and then ignored. Nothing is written to Audiobookshelf.

The database uses the rollback journal (`journal_mode=DELETE`, `synchronous=FULL`) rather
than WAL on purpose: WAL silently lost writes on Docker Desktop bind mounts, and the
volume here is tiny enough that the difference is unmeasurable.
## Turning it off / reverting

| Goal | Do this |
|---|---|
| Hide the block, keep the proxy | `INJECT: "false"` (or `docker compose stop abs-series-ext` after pointing `abs-theme` back) |
| Remove completely | Delete the `abs-series-ext` service and set `abs-theme` `ABS_UPSTREAM` back to `http://audiobookshelf:80` |
| Remove cached data | Delete the `./series-ext` folder |

None of these touch ABS, your library, or its database.

## How matching works

1. The series name and author come from the ABS API using **your own session token**
   (the extension validates the browser's ABS token against `/api/me`; it never
   stores credentials and has no login of its own).
2. Audible is queried by `title` + `author` (falling back to `title`, then `keywords`).
3. Results are grouped by Audible's series title and matched against the ABS name
   after normalisation (`The Divine Dungeon` ≈ `Divine Dungeon`, `Frostworld Series` ≈
   `Frostworld`). An ambiguous or author-less result is treated as "no match" and the
   block stays hidden — it never guesses.
4. Your owned sequence numbers come from ABS (`series.sequence`); the injected UI
   matches rendered cards to that list by title, so hovering/selection effects cannot
   disturb the ordering.
5. Filters: English only, no omnibus/box-sets/`1-3` ranges, no foreign-language editions.
   Multiple editions of the same volume collapse to one card, preferring the edition
   whose narrator matches the volumes you already own.

### How the gap cards are rendered

The gap volumes are merged into Audiobookshelf's own API response for the series page
(`/api/libraries/<lib>/items?filter=series.<id>`) as synthetic library items
(`absx-<ASIN>`). ABS then sorts, paginates, virtualises and styles them exactly like your
own books - the extension never repositions a card, so there is nothing to race with the
bookshelf's virtualiser.

* A series with nothing to add gets a **byte-identical** response: the extension is
  invisible there.
* The stored result for a series that is missing, unmatched or older than
  `CACHE_TTL_HOURS` is re-checked on the spot before the page is answered, so a series page
  never loses a gap to a stale or failed refresh.
* A lookup that comes back partial (or not at all) cannot remove a volume an earlier check
  already found — unless its sequence is owned now.
* `Cache-Control: no-store` and `X-Series-Ext: merged` are set on merged responses.
* Owned items are read from ABS once per page (briefly cached) and the merged list is
  sliced for whatever `page`/`limit` ABS asked for, so paging stays consistent.
* Covers come from `/api/items/absx-<ASIN>/cover`, served from the local cache (no
  hotlinking to Amazon from the browser). `/item/absx-<ASIN>` redirects to Audible, so
  middle-click and "open in new tab" work too.
* `app.js` is decoration only: dimming, the `Not in library` / `Coming <date>` tag, the
  `Audible ↗` hint.
* The series header counts the volumes shown (yours + the gaps), because ABS derives that
  counter from the merged list.
* One guard is not decoration: ABS positions cards from the width it measured for one card.
  If that measurement is missed (resize/theme rebuild race on a narrow window) it measures
  0 and stacks every card in a single shelf, a few pixels apart. `app.js` spots the stacked
  cards and asks ABS to measure and rebuild once, so the grid heals itself.

Audible's catalogue API is unofficial but has been stable for years. Requests are spaced
out (~0.7 s) and cached for 24 h.
## Updating Audiobookshelf

- **Nothing to rebuild or patch.** Pull the new ABS image and restart;
  `abs-series-ext` keeps proxying and injecting.
- ABS 2.37+ renders the series page as a virtualised, paged bookshelf
  (`LazyBookshelf`): rows show skeleton cards first and real cards are mounted
  afterwards, and cards are re-mounted while scrolling. The extension waits for
  card geometry to settle before touching the grid, and does nothing at all on a
  series that has no gap to show.
- If a future ABS release changes the series-page DOM, the block may stop appearing.
  The script uses structural detection (book cards + sequence badges) with fallbacks,
  so minor changes are tolerated; a major redesign would need an update to `web/app.js`.

## Updating abs-series-ext itself

`ghcr.io/davevaniersel/abs-series-ext` is rebuilt from `main` by GitHub Actions
(multi-arch). On the NAS:

```bash
sudo docker compose pull abs-series-ext
sudo docker compose up -d abs-series-ext
```

The cache format is versioned (`v` in each cached JSON), so stale files are ignored and
rebuilt automatically after an upgrade.

## Troubleshooting

| Symptom | Check |
|---|---|
| No block on any series | `curl http://<host>/series-ext/api/health` through the proxy; check `INJECT`, and that the extension is between the browser and ABS |
| Block on some series only | Those series are unmatched, or you own every volume (nothing to show) |
| Cards piled up / overlapping | Fixed in 1.1: the grid is only re-laid out when there is a gap to show, and never before ABS has sized its cards. Update the image, then hard-reload once |
| Covers are blank | Outbound access to `m.media-amazon.com`; see container logs |
| `401` in the browser console | The ABS access token changed mid-request — the script retries; a hard reload fixes the rest |
| Wrong books listed | Set `CACHE_TTL_HOURS` lower, or `curl -X POST -H "Authorization: Bearer <token>" <abs>/series-ext/api/series/<id>/refresh` (internal, no UI button); wrong *series* matches are a matching bug, please report |
| Page scrolls back to the top on its own | Fixed in 1.1; make sure you run the current image. Append `?absx-debug=1` to a series URL and watch the console for `[absx] layout …` / `[absx] reclaim scroll …` lines to see what is happening |
| Cards stacked on top of each other (narrow window / after a resize) | ABS measured a card as 0 px wide and piled every card into one shelf. Since 2.3 the injected script detects that and asks ABS to re-measure and rebuild once; if you still see it, hard-reload (older image) |
| A gap card is missing that Audible clearly has | Since 2.4 the merged page re-checks a series whose stored result is missing, unmatched or older than `CACHE_TTL_HOURS`, and a partial Audible answer can no longer drop a volume an earlier check found. Check the response header `X-Series-Ext: merged` in DevTools; without it the merge did not run for that request (look at the extension log) |
| No notifications, `invested` is `0` everywhere | Rows written by an older build keep `0` for the new `invested`/`max_progress` columns until each series is re-checked, and the worker skips series younger than `CACHE_TTL_HOURS`. Do one forced pass: `CACHE_TTL_HOURS: "0"` + `MAX_REFRESH_PER_RUN: "100"`, restart, wait for `worker cycle finished`, then set both back |
| Notifications queued but never sent | `NTFY_URL`/`NTFY_TOPIC`/`NTFY_TOKEN` must all be set — with any of them empty the queue just grows. Check `docker logs` for `push failed …`, and that `NOTIFY` is `true` |
| Silence although a volume was added | The series has no listening progress for `NOTIFY_USER` (default: the API token's owner) above `NOTIFY_MIN_PROGRESS`; the first scan of a series only records a baseline |
| Tapping a push opens the Audible app and says "not available in your country or region" | The app looks the ASIN up in the device's marketplace. Set `NOTIFY_AUDIBLE_LINK=ext` so the link goes through `/series-ext/go/<ASIN>` and opens in a browser instead. The real fix, if you buy from a non-`.com` store, is `AUDIBLE_REGION` — see below |

### Testing the notification chain without waiting for a real release

Delete one volume row (and its ledger entry) and refresh that series — the diff treats it
as newly discovered and pushes:

```bash
# pick a series id and an unowned volume ASIN
sqlite3 ./series-ext/absx.db "select series_id, asin, title from volumes where kind='missing' limit 5;"
sqlite3 ./series-ext/absx.db "delete from volumes where asin='<ASIN>'; delete from notifications where asin='<ASIN>';"

curl -H "Authorization: Bearer <ABS API key>" \
     http://<host>/series-ext/api/series/<series id>/refresh
docker logs --tail 20 abs-series-ext | grep -i notify   # -> [notify] pushed "..."
```

Add `NOTIFY_DEBUG=1` to see `queued …` lines without publishing anything.
A manual refresh also flushes the queue immediately, so no 15-minute wait.

## Development

```bash
docker compose build abs-series-ext
docker compose up -d abs-series-ext
curl http://localhost:13378/series-ext/api/health
```

Layout: `main.go` (wiring), `proxy.go` (transparent proxy + HTML injection),
`handlers.go` (API, auth, covers, prefetch/nightly), `absclient.go` (ABS API),
`audible.go` (catalogue), `match.go` (normalisation + matching), `store.go` (cache),
`web/app.js` (injected UI).
