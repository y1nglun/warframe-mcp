# warframe-mcp

An MCP server that gives Claude Desktop live Warframe tools:

- **AlecaFrame** account inventory, relics, and progress
- **WarframeStat.us** live worldstate (cycles, alerts, invasions, fissures, sortie, nightwave, archon hunt, arbitration, void trader)
- **Warframe Market v2** item prices/orders
- **WFCD drop-data** (mirror of DE's Public Export) for full relic reward tables by refinement state
- **Local AlecaFrame cache** — actual owned Warframes/weapons/mastery, decrypted from AlecaFrame's own local data file (no network call; see caveat below)
- **WFCD warframe-items** for display names, masterable-gear lists, mod stats/polarities, riven weapon dispositions, and crafting components
- **calamity-inc/warframe-riven-info** for the verified Riven stat decode formula and per-tag base value table
- A recommender that cross-references inventory + worldstate + market into farming/trading suggestions

## Config

Copy `config.example.json` to one of these paths and fill in your values:

- `./config.json` (same folder as the built binary)
- `~/.config/warframe-mcp/config.json`
- `/etc/warframe-mcp/config.json`

```json
{
  "alecaframe": {
    "userHash": "...",
    "publicToken": "..."
  },
  "cache": {
    "worldStateTTL": 300,
    "marketDataTTL": 600
  }
}
```

Get `userHash` and `publicToken` from AlecaFrame's **Stats** tab: "Create Public
Link" → check **relics** → "Generate token". Don't share `userHash` directly —
it's meant to stay private; the `publicToken` is the shareable credential.

## Build

```bash
go build -o warframe-mcp .
```

## Tools exposed

| Tool | Description |
|---|---|
| `get_worldstate` | Current cycles, alerts, invasions, fissures, sortie, nightwave, archon hunt, arbitration, void trader (platform defaults to `pc`) |
| `search_market_item` | Look up an item on Warframe Market, return top sell/buy orders |
| `get_alecaframe_inventory` | Authenticated user's account progress + relic inventory via AlecaFrame |
| `get_relic_rewards` | Full reward table (item, rarity, chance) for a relic at each refinement state |
| `get_relic_value` | Expected platinum value of a relic at each refinement state (reward table × live market prices) |
| `get_void_trader` | Baro Ki'Teer's current/next visit: location, arrival window, inventory with ducat/credit prices |
| `get_owned_inventory` | Actual owned Warframes/weapons/companions + mastery XP, with display names, read from AlecaFrame's local cache |
| `get_frame_build` | Equipped mod loadout (all configs) for a specific owned Warframe/weapon: mod names, polarities, ranks |
| `analyze_build` | A Warframe's build vs a curated staple-mod list: equipped / owned-but-not-equipped / not owned |
| `get_mastery_fodder` | Masterable gear you've never leveled (guaranteed un-mastered), sorted by category + MR requirement |
| `get_focus_progress` | Focus school XP/active school, unlocked Focus tree nodes, owned Operator Amps |
| `get_riven_mods` | Owned Rivens with decoded real stat percentages (not DE's raw obfuscated values) — see caveat below |
| `get_riven_auctions` | Live Warframe Market riven auction listings for a weapon, cheapest first — compare against `get_riven_mods` |
| `can_craft` | Whether an item can be built right now: Blueprint + resource requirements vs owned resources/blueprints |
| `get_simaris_target` | Current Sanctuary synthesis target (global daily rotation, same for all players) |
| `get_syndicate_standings` | Standing and rank with every syndicate/faction the player has engaged with |
| `get_farming_recommendation` | Cross-references inventory + worldstate + market into a suggestion; optional `valueRelics` ranks fissure tiers by radiant platinum value |

### `get_owned_inventory` caveats

This reads `%LOCALAPPDATA%\AlecaFrame\lastData.dat` and decrypts it locally
(AES-128-CBC-PKCS7, static key/IV published by
[Sainan/alecaframe-inventory-parser](https://github.com/Sainan/alecaframe-inventory-parser)).
No network call, no game-process access — the decrypted data never leaves
the machine. Requirements/limitations:

- AlecaFrame must be installed and have run at least once
- Display names (including Arcanes) come from WFCD's `warframe-items`
  dataset (~12MB, fetched once and cached); items it doesn't cover (e.g.
  Zaw/modular weapon placeholders) fall back to the raw internal identifier
- This is an unofficial, unversioned local file format. It has already
  changed once during this project's development — from wrapping the
  inventory as a JSON string under an `InventoryJson` key, to storing the
  inventory object directly. `Load()` handles both known shapes, but a
  future change could break it again until re-verified. AlecaFrame also
  rewrites this file periodically while running, so a read can occasionally
  race a write; if `get_owned_inventory` (or any tool that calls `Load()`)
  errors with a JSON decode failure, just retry

### `get_riven_mods` caveats

Riven stats are stored by DE as obfuscated packed integers, not plain
percentages. This tool ports the exact decode formula from
[calamity-inc/warframe-riven-info](https://github.com/calamity-inc/warframe-riven-info)'s
`RivenParser.js` (Opus-reviewed and validated against real fingerprint
samples before implementation — maxed vs unranked values scaled exactly 9x
as expected). Two things can make stats unavailable rather than wrong:

- If the riven's weapon isn't in WFCD's disposition dataset (e.g. a modular
  Zaw/Kitgun/amp with no single canonical entry), stats are reported
  unavailable rather than guessed
- The tag/base-value table is scraped from a JS file via string markers
  (`const riven_tags = ` ... `function rivenIntToFloat`); if that file's
  structure changes, extraction fails loudly rather than silently

### `get_riven_auctions` notes

Uses Warframe Market's **v1** API (`v1/auctions/search`) — v2 hasn't migrated
riven auctions yet (verified: no working v2 auctions endpoint exists).
Resolving a weapon name to the auction API's `weapon_url_name` slug uses
`v2/riven/weapons` (an authoritative gameRef→slug mapping), not a guessed
slugify — verified necessary, since naive lowercase/underscore slugification
silently produces wrong-but-plausible slugs for weapons like "Ack & Brunt"
(correct: `ack_and_brunt`) and "Rubico Prime".

## Claude Desktop setup

Add to your Claude Desktop config (Windows: `%APPDATA%\Claude\claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "warframe": {
      "command": "C:\\absolute\\path\\to\\warframe-mcp.exe",
      "args": []
    }
  }
}
```

Restart Claude Desktop, then try: "What should I farm in Warframe right now?"
