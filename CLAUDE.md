# warframe-mcp

Go MCP server exposing Warframe data/tools to Claude Desktop. Registered in
`%APPDATA%\Claude\claude_desktop_config.json` as `mcpServers.warframe`,
pointing at the built `warframe-mcp.exe` in this directory.

## Build & test

```bash
go build -o warframe-mcp.exe .
go vet ./...
```

No test suite exists — verification is manual, by running the built binary
over stdio and sending JSON-RPC `tools/call` requests (see "Manual testing"
below). Always rebuild and smoke-test after changes; don't assume it compiles.

## Architecture

`main.go` wires everything and registers all MCP tools. Each `internal/`
package owns one data source or capability:

| Package | Source | Notes |
|---|---|---|
| `alecaframe` | AlecaFrame public stats API | Only 3 endpoints exist total (`/stats/{userHash}`, `/stats/public`, `/stats/public/getRelicInventory`) — no inventory endpoint |
| `worldstate` | WarframeStat.us | Cycles, fissures, sortie, nightwave, archon hunt, void trader, simaris |
| `market` | Warframe Market v2 | Item search/orders. Rate-limited 3 req/s |
| `dropdata` | WFCD warframe-drop-data | Relic reward tables per refinement state |
| `itemnames` | WFCD warframe-items | Display names, masterable flags, riven dispositions, crafting components — all from the same fetched category files |
| `moddata` | WFCD warframe-items `Mods.json` | Mod stats/polarity, ~7MB, lookup-only (never returned raw) |
| `localinventory` | **Local file**, not an API | Decrypts AlecaFrame's own cache — see below |
| `buildanalysis` | derived | Equipped-mod readout + staple-mod gap check (Warframes only) |
| `mastery` | derived | Never-leveled masterable gear |
| `craft` | derived | Buildability check (Blueprint + resources vs owned) |
| `riven` | calamity-inc/warframe-riven-info + Market v1/v2 | Stat decoding + live auction pricing |
| `valuation` | derived | dropdata × market → relic expected platinum value |
| `recommender` | derived | Cross-references several sources into farming suggestions |

## The local inventory hack (read before touching `localinventory`)

There is **no official or public API for a player's owned inventory**
(Warframes/weapons/mods/mastery). This was researched exhaustively — DE has
no third-party API, and the Twitch Arsenal extension endpoint requires a
Bearer JWT normally minted by Twitch for a channel with the extension
installed (confirmed via direct test: hard 401 without it).

The working solution: AlecaFrame (a third-party companion app) caches the
player's decrypted inventory locally at `%LOCALAPPDATA%\AlecaFrame\lastData.dat`.
The AES-128-CBC-PKCS7 key/IV were published by the open-source tool
`github.com/Sainan/alecaframe-inventory-parser` (security-reviewed before
use — no exfiltration, reputable author, plausible non-backdoored crypto).
`internal/localinventory` reimplements that decryption natively in Go,
reading only the local file — no network call, no game-process access.

**This is fragile by nature — an unofficial, unversioned file format:**
- It already changed shape once during development: older versions wrap the
  inventory as a JSON string under an `InventoryJson` key; newer versions
  store the inventory object directly. `Load()` detects and handles both.
  If tools relying on `Load()` start failing with a decode error, **check
  this first** — the format may have changed again.
- AlecaFrame rewrites the file periodically while running, so a read can
  race a write. `Load()` retries once (150ms delay) before giving up.
- Item paths in the decrypted data have legacy vs. reworked duplicates in
  WFCD's dataset (both map to the same display name). Match by **display
  name**, not by raw `uniqueName`/`ItemType` path, when comparing against a
  curated list (see `buildanalysis/staples.go`).

## Verify obscure formulas before trusting them

Riven stat decoding (`internal/riven/decode.go`) is ported line-by-line from
`calamity-inc/warframe-riven-info`'s `RivenParser.js` — the literal
reference implementation, not a paraphrase. This mattered: an early
assumption (that the fingerprint's `lvlReq` field was the riven's rank) was
wrong — it's actually the Mastery Rank *requirement*; the real rank field is
a separate `lvl`, absent (=0) when the riven is unranked. Getting a formula
like this wrong produces confidently-wrong-looking-real numbers, not a
crash — worse than not having the feature. If extending riven logic or
porting another obscure game-data formula, fetch and verify against the
primary source, then validate against real decrypted account data before
shipping.

Similarly, weapon-name-to-market-slug resolution for riven auctions
(`internal/riven/weapons.go`) uses the authoritative `v2/riven/weapons` list,
not a guessed slugify — a naive lowercase-underscore approach silently
produces wrong slugs for weapons like "Ack & Brunt" (real: `ack_and_brunt`).

## Response size limits

MCP tool results have a hard size ceiling (~80k chars observed to fail).
Several tools already hit this and had to be capped:
- `get_alecaframe_inventory` caps trades/data-points to the most recent N
- `search_market_item` / `get_riven_auctions` cap to top-N cheapest results
- `moddata`/`itemnames` datasets are multi-MB and must only ever be exposed
  via lookup, never returned raw

Keep this in mind for any new tool that returns a list sourced from a live
API or a large decrypted array (`XPInfo`, `Upgrades`, `Trades`, etc. are all
hundreds of entries).

## Concurrency

Several clients (`itemnames`, `dropdata`, `moddata`) fetch multi-MB datasets
once and cache them with a TTL. Use the established double-checked-lock +
serializing `loading sync.Mutex` pattern (see any of those three files) —
without it, concurrent tool calls each trigger a redundant full re-fetch.

## Secrets and scratch hygiene

- `config.json` (real AlecaFrame `userHash`/`publicToken`) and built
  binaries are gitignored — never remove those entries or commit `config.json`.
- When decrypting the local cache for debugging/schema verification, clean
  up any scratch files containing decrypted personal data afterward.

## Manual testing pattern

```bash
{
  printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoketest","version":"0.0.1"}}}'
  printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  printf '%s\n' '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"<tool>","arguments":{}}}'
  sleep 30
} | timeout 45 ./warframe-mcp.exe
```

First calls to tools backed by `itemnames`/`moddata`/`dropdata` take longer
(fetching multi-MB datasets); allow 25-35s in test sleeps.

## Commit conventions

Only commit when explicitly asked. Two commits exist so far: the initial
9-tool server, and a second expanding to 17 tools. Not yet pushed to a
remote — that's a separate, explicit ask.
