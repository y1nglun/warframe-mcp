# warframe-mcp

An MCP server that gives Claude Desktop live Warframe tools:

- **AlecaFrame** account inventory, relics, and progress
- **WarframeStat.us** live worldstate (cycles, alerts, invasions, fissures, sortie, nightwave, archon hunt, arbitration, void trader)
- **Warframe Market v2** item prices/orders
- **WFCD drop-data** (mirror of DE's Public Export) for full relic reward tables by refinement state
- **Local AlecaFrame cache** — actual owned Warframes/weapons/mastery, decrypted from AlecaFrame's own local data file (no network call; see caveat below)
- **WFCD warframe-items** for display names, masterable-gear lists, and (via `Mods.json`) mod stats/polarities — powering build analysis and mastery suggestions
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
| `get_farming_recommendation` | Cross-references inventory + worldstate + market into a suggestion; optional `valueRelics` ranks fissure tiers by radiant platinum value |

### `get_owned_inventory` caveats

This reads `%LOCALAPPDATA%\AlecaFrame\lastData.dat` and decrypts it locally
(AES-128-CBC-PKCS7, static key/IV published by
[Sainan/alecaframe-inventory-parser](https://github.com/Sainan/alecaframe-inventory-parser)).
No network call, no game-process access — the decrypted data never leaves
the machine. Requirements/limitations:

- AlecaFrame must be installed and have run at least once
- Display names come from WFCD's `warframe-items` dataset (~12MB, fetched
  once and cached); items it doesn't cover (e.g. Zaw/modular weapon
  placeholders) fall back to the raw internal identifier
- This is an unofficial local file format; if AlecaFrame changes it, this
  tool breaks until the key/format is re-verified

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
