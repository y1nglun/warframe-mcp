package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"unicode"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"warframe-mcp/internal/alecaframe"
	"warframe-mcp/internal/arsenyx"
	"warframe-mcp/internal/buildanalysis"
	"warframe-mcp/internal/config"
	"warframe-mcp/internal/craft"
	"warframe-mcp/internal/dropdata"
	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
	"warframe-mcp/internal/market"
	"warframe-mcp/internal/mastery"
	"warframe-mcp/internal/moddata"
	"warframe-mcp/internal/recommender"
	"warframe-mcp/internal/riven"
	"warframe-mcp/internal/valuation"
	"warframe-mcp/internal/worldstate"
)

// namedItem pairs a localinventory.Item with its resolved display name.
type namedItem struct {
	ItemType    string `json:"itemType"`
	DisplayName string `json:"displayName"`
	XP          int64  `json:"xp,omitempty"`
}

func resolveItems(ctx context.Context, names *itemnames.Client, items []localinventory.Item) []namedItem {
	out := make([]namedItem, 0, len(items))
	for _, it := range items {
		out = append(out, namedItem{
			ItemType:    it.ItemType,
			DisplayName: names.Lookup(ctx, it.ItemType),
			XP:          it.XP,
		})
	}
	return out
}

// syndicateNames maps DE's internal syndicate Tag to its display name.
var syndicateNames = map[string]string{
	"CetusSyndicate":         "Ostron",
	"LibrarySyndicate":       "Cavia",
	"CephalonSudaSyndicate":  "Cephalon Suda",
	"ArbitersSyndicate":      "Arbiters of Hexis",
	"NewLokaSyndicate":       "New Loka",
	"PerrinSyndicate":        "The Perrin Sequence",
	"RedVeilSyndicate":       "Red Veil",
	"QuillsSyndicate":        "The Quills",
	"ConclaveSyndicate":      "Conclave",
	"VentKidsSyndicate":      "Ventkids",
	"EntratiSyndicate":       "Entrati",
	"EntratiLabSyndicate":    "Entrati Lab (The Man in the Wall's Cavia research)",
	"SolarisSyndicate":       "Solaris United",
	"VoxSyndicate":           "Vox Solaris",
	"ZarimanSyndicate":       "The Holdfasts",
	"NecraloidSyndicate":     "Necraloid",
	"KahlSyndicate":          "Kahl's Garrison",
	"HexSyndicate":           "The Hex",
	"SteelMeridianSyndicate": "Steel Meridian",
}

func syndicateName(tag string) string {
	if name, ok := syndicateNames[tag]; ok {
		return name
	}
	if strings.HasPrefix(tag, "RadioLegion") {
		return "Nightwave (archived season): " + tag
	}
	return tag
}

// focusSchoolNames maps Focus's internal school codes to their display names.
var focusSchoolNames = map[string]string{
	"AP_ATTACK":  "Madurai",
	"AP_WARD":    "Vazarin",
	"AP_TACTIC":  "Naramon",
	"AP_POWER":   "Zenurik",
	"AP_DEFENSE": "Unairu",
}

func focusSchoolName(code string) string {
	if name, ok := focusSchoolNames[code]; ok {
		return name
	}
	return code
}

func activeSchoolFromAbility(abilityPath string) string {
	switch {
	case strings.Contains(abilityPath, "/Focus/Attack/"):
		return "AP_ATTACK"
	case strings.Contains(abilityPath, "/Focus/Ward/"):
		return "AP_WARD"
	case strings.Contains(abilityPath, "/Focus/Tactic/"):
		return "AP_TACTIC"
	case strings.Contains(abilityPath, "/Focus/Power/"):
		return "AP_POWER"
	case strings.Contains(abilityPath, "/Focus/Defense/"):
		return "AP_DEFENSE"
	default:
		return ""
	}
}

func resolveXPInfo(ctx context.Context, names *itemnames.Client, entries []localinventory.XPEntry) []namedItem {
	out := make([]namedItem, 0, len(entries))
	for _, e := range entries {
		out = append(out, namedItem{
			ItemType:    e.ItemType,
			DisplayName: names.Lookup(ctx, e.ItemType),
			XP:          e.XP,
		})
	}
	return out
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// resolveQueryEN translates Chinese queries into English names using
// Warframe Market's bilingual item catalog and riven weapons catalog.
func resolveQueryEN(ctx context.Context, mkt *market.Client, rivenWeapons *riven.WeaponsClient, query string, stripSet bool) (enQuery, zhMatched, gameRef string) {
	if !containsCJK(query) {
		return query, "", ""
	}
	if en, zh, ref, ok := mkt.ResolveName(ctx, query, stripSet); ok && en != "" {
		return en, zh, ref
	}
	if w, ok := rivenWeapons.FindByName(ctx, query); ok {
		return w.Name("en"), w.Name("zh-hans"), w.GameRef
	}
	return query, "", ""
}

// topIngameOrders returns up to limit visible orders, prioritizing in-game
// online players ("ingame") first, falling back to all visible orders if none
// are currently in-game.
func topOrders(orders []market.Order, limit int, ingameOnly bool) (sells, buys []market.Order) {
	for _, o := range orders {
		if !o.Visible {
			continue
		}
		if ingameOnly && !strings.EqualFold(o.User.Status, "ingame") {
			continue
		}
		switch strings.ToLower(o.Type) {
		case "sell":
			sells = append(sells, o)
		case "buy":
			buys = append(buys, o)
		}
	}
	sort.Slice(sells, func(i, j int) bool { return sells[i].Platinum < sells[j].Platinum })
	sort.Slice(buys, func(i, j int) bool { return buys[i].Platinum > buys[j].Platinum })
	if len(sells) > limit {
		sells = sells[:limit]
	}
	if len(buys) > limit {
		buys = buys[:limit]
	}
	return sells, buys
}

func main() {
	initSystemProxy()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("warframe-mcp: %v", err)
	}

	var alecaClient *alecaframe.Client
	if cfg.HasAlecaFrame() {
		alecaClient = alecaframe.NewClient(cfg.AlecaFrame.UserHash, cfg.AlecaFrame.PublicToken)
	}
	worldClient := worldstate.NewClient("pc", cfg.Cache.WorldStateTTL)
	marketClient := market.NewClient(cfg.Cache.MarketDataTTL)
	dropClient := dropdata.NewClient(24 * 60 * 60)
	valuationCalc := valuation.New(dropClient, marketClient)
	rec := recommender.New(alecaClient, worldClient, marketClient, valuationCalc)
	nameClient := itemnames.NewClient(24 * 60 * 60)
	modClient := moddata.NewClient(24 * 60 * 60)
	analyzer := buildanalysis.New(nameClient, modClient)
	fodderFinder := mastery.New(nameClient)
	rivenClient := riven.NewClient(24 * 60 * 60)
	rivenWeapons := riven.NewWeaponsClient(24 * 60 * 60)
	craftChecker := craft.New(nameClient)
	arsenyxClient := arsenyx.NewClient(10 * 60)

	s := server.NewMCPServer(
		"warframe-mcp",
		"1.2.0",
		server.WithToolCapabilities(false),
	)

	s.AddTool(
		mcp.NewTool("get_worldstate",
			mcp.WithDescription("Get current Warframe worldstate: open-world cycles, alerts, invasions, and void fissures"),
			mcp.WithString("platform", mcp.Description("Platform: pc, ps4, xb1, or switch (default pc)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ws, err := worldClient.GetWorldstate(ctx)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch worldstate", err), nil
			}
			return jsonResult(ws)
		},
	)

	s.AddTool(
		mcp.NewTool("lookup_item",
			mcp.WithDescription("Warframe Encyclopedia lookup: get item details, mastery requirement, vaulted status, riven disposition, crafting components & credits/time, description, wiki link, and drop hints. Supports Chinese or English item names."),
			mcp.WithString("query", mcp.Required(), mcp.Description("Item name in Chinese or English, e.g. '绝路 Prime', 'Rubico Prime', 'Volt Prime', '赋能·充沛'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := req.RequireString("query")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			enQuery, zhName, gameRef := resolveQueryEN(ctx, marketClient, rivenWeapons, query, true)
			var info *itemnames.ItemInfo
			var ok bool
			if gameRef != "" {
				info, ok = nameClient.LookupInfo(ctx, gameRef)
			}
			if !ok {
				info, ok = nameClient.LookupInfo(ctx, enQuery)
			}
			if !ok {
				return mcp.NewToolResultText(fmt.Sprintf("No encyclopedia entry found matching %q (resolved: %q)", query, enQuery)), nil
			}
			return jsonResult(map[string]any{
				"query":        query,
				"resolvedName": enQuery,
				"nameZh":       zhName,
				"item":         info,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("search_drops",
			mcp.WithDescription("Search ALL official Warframe drop tables (missions A/B/C rotations, Void Relics with Intact/Radiant chances, Cetus/Fortuna/Deimos/Zariman/Entrati Lab/1999 Hex bounties, enemy/boss drops, Sorties, Arbitrations/activities) for where to farm an item, part, mod, arcane, or relic. Supports Chinese or English queries."),
			mcp.WithString("query", mcp.Required(), mcp.Description("Item/part/mod/arcane/relic name in Chinese or English, e.g. '绝路 Prime 蓝图', 'Adaptation', '盲怒', 'Axi', 'Gauss'")),
			mcp.WithNumber("limit", mcp.Description("Max number of drop locations to return (default 30, max 60)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := req.RequireString("query")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			limit := req.GetInt("limit", 30)
			enQuery, zhName, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, query, true)
			drops, total, err := dropClient.SearchDrops(ctx, enQuery, limit)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to search drop tables", err), nil
			}
			return jsonResult(map[string]any{
				"query":          query,
				"resolvedQuery":  enQuery,
				"nameZh":         zhName,
				"totalMatches":   total,
				"returned":       len(drops),
				"dropLocations":  drops,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_relic_rewards",
			mcp.WithDescription("Get the full reward table for a Void Relic (item names, rarity, and drop chance at each refinement state: Intact/Exceptional/Flawless/Radiant)"),
			mcp.WithString("tier", mcp.Required(), mcp.Description("Relic tier: Lith, Meso, Neo, Axi, or Requiem")),
			mcp.WithString("relicName", mcp.Required(), mcp.Description("Relic name/code, e.g. 'V7' for a relic like 'Neo V7'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			tier, err := req.RequireString("tier")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			relicName, err := req.RequireString("relicName")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			sets, err := dropClient.GetRelicRewards(ctx, tier, relicName)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch relic rewards", err), nil
			}
			return jsonResult(sets)
		},
	)

	s.AddTool(
		mcp.NewTool("get_relic_value",
			mcp.WithDescription("Compute a Void Relic's expected platinum value at each refinement state (Intact/Exceptional/Flawless/Radiant) by combining its reward table with live Warframe Market sell prices"),
			mcp.WithString("tier", mcp.Required(), mcp.Description("Relic tier: Lith, Meso, Neo, Axi, or Requiem")),
			mcp.WithString("relicName", mcp.Required(), mcp.Description("Relic name/code, e.g. 'V7' for a relic like 'Neo V7'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			tier, err := req.RequireString("tier")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			relicName, err := req.RequireString("relicName")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			values, err := valuationCalc.RelicValue(ctx, tier, relicName)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to compute relic value", err), nil
			}
			return jsonResult(values)
		},
	)

	s.AddTool(
		mcp.NewTool("get_void_trader",
			mcp.WithDescription("Get Baro Ki'Teer (the Void Trader)'s current or next visit: location, arrival window, and inventory with ducat/credit prices"),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			vt, err := worldClient.GetVoidTrader(ctx)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch void trader", err), nil
			}
			return jsonResult(map[string]any{
				"character":  vt.Character,
				"location":   vt.Location,
				"activation": vt.Activation,
				"expiry":     vt.Expiry,
				"active":     vt.Active(),
				"inventory":  vt.Inventory,
				"schedule":   vt.Schedule,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_simaris_target",
			mcp.WithDescription("Get the current Sanctuary synthesis target (Simaris bounty) — a global daily rotation, same for all players"),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			st, err := worldClient.GetSimaris(ctx)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch simaris target", err), nil
			}
			return jsonResult(st)
		},
	)

	s.AddTool(
		mcp.NewTool("get_owned_inventory",
			mcp.WithDescription("Get the actual owned Warframes, weapons, companions, and mastery progress (with display names) by reading AlecaFrame's local cache file. Requires AlecaFrame installed and run at least once on this machine."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory (is AlecaFrame installed and run at least once?)", err), nil
			}
			return jsonResult(map[string]any{
				"playerLevel":     inv.PlayerLevel,
				"regularCredits":  inv.RegularCredits,
				"suits":           resolveItems(ctx, nameClient, inv.Suits),
				"longGuns":        resolveItems(ctx, nameClient, inv.LongGuns),
				"pistols":         resolveItems(ctx, nameClient, inv.Pistols),
				"melee":           resolveItems(ctx, nameClient, inv.Melee),
				"sentinels":       resolveItems(ctx, nameClient, inv.Sentinels),
				"sentinelWeapons": resolveItems(ctx, nameClient, inv.SentinelWeapons),
				"mechSuits":       resolveItems(ctx, nameClient, inv.MechSuits),
				"spaceSuits":      resolveItems(ctx, nameClient, inv.SpaceSuits),
				"spaceGuns":       resolveItems(ctx, nameClient, inv.SpaceGuns),
				"spaceMelee":      resolveItems(ctx, nameClient, inv.SpaceMelee),
				"xpInfo":          resolveXPInfo(ctx, nameClient, inv.XPInfo),
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_focus_progress",
			mcp.WithDescription("Get Focus school XP/progress, the active school, unlocked Focus tree nodes, and owned Operator Amps. Reads AlecaFrame's local cache."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			schoolXP := map[string]int64{}
			for code, xp := range inv.FocusXP {
				schoolXP[focusSchoolName(code)] = xp
			}
			var upgrades []namedItem
			for _, u := range inv.FocusUpgrades {
				upgrades = append(upgrades, namedItem{
					ItemType:    u.ItemType,
					DisplayName: nameClient.Lookup(ctx, u.ItemType),
					XP:          int64(u.Level),
				})
			}
			return jsonResult(map[string]any{
				"schoolXP":         schoolXP,
				"activeSchool":     focusSchoolName(activeSchoolFromAbility(inv.FocusAbility)),
				"activeAbility":    nameClient.Lookup(ctx, inv.FocusAbility),
				"unlockedUpgrades": upgrades,
				"operatorAmps":     resolveItems(ctx, nameClient, inv.OperatorAmps),
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_syndicate_standings",
			mcp.WithDescription("Get standing and rank with every syndicate/faction the player has engaged with. Reads AlecaFrame's local cache."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			var standings []map[string]any
			for _, a := range inv.Affiliations {
				standings = append(standings, map[string]any{
					"syndicate": syndicateName(a.Tag),
					"tag":       a.Tag,
					"standing":  a.Standing,
					"title":     a.Title,
					"initiated": a.Initiated,
				})
			}
			return jsonResult(standings)
		},
	)

	s.AddTool(
		mcp.NewTool("get_frame_build",
			mcp.WithDescription("Read the equipped mod loadout (all configs A/B/C) for a specific owned Warframe or weapon, with resolved mod names, polarities, and ranks. Supports Chinese or English names. Reads AlecaFrame's local cache."),
			mcp.WithString("item", mcp.Required(), mcp.Description("Warframe or weapon name in Chinese or English, e.g. '伏特', 'Volt', '绝路 Prime', 'Rubico Prime'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			item, err := req.RequireString("item")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			enItem, _, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, item, true)
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			build, err := analyzer.GetBuild(ctx, inv, enItem)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to read build", err), nil
			}
			return jsonResult(build)
		},
	)

	s.AddTool(
		mcp.NewTool("analyze_build",
			mcp.WithDescription("Analyze a specific owned Warframe's build: shows its equipped mods and checks a curated list of staple mods, reporting which are equipped, owned-but-not-equipped, or not owned. Warframes only. Supports Chinese or English names. Reads AlecaFrame's local cache."),
			mcp.WithString("frame", mcp.Required(), mcp.Description("Warframe name in Chinese or English, e.g. 'Volt' or 'Excalibur Umbra'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			frame, err := req.RequireString("frame")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			enFrame, _, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, frame, true)
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			analysis, err := analyzer.Analyze(ctx, inv, enFrame)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to analyze build", err), nil
			}
			return jsonResult(analysis)
		},
	)

	s.AddTool(
		mcp.NewTool("search_market_item",
			mcp.WithDescription("Look up an item on Warframe Market (supports Chinese or English queries) and return live in-game online sell/buy orders, bid/ask spread, top-5 median sell price, and rank-0 vs max-rank upgrade premium for mods/arcanes."),
			mcp.WithString("query", mcp.Required(), mcp.Description("Item name in Chinese or English, e.g. '赋能·充沛', '绝路 Prime 一套', 'Blind Rage', 'Nikana Prime Blueprint'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := req.RequireString("query")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			items, err := marketClient.SearchItem(ctx, query)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to search items", err), nil
			}
			if len(items) == 0 {
				return mcp.NewToolResultText(fmt.Sprintf("No items found matching %q", query)), nil
			}
			top := items[0]
			orders, err := marketClient.GetOrders(ctx, top.Slug)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch orders", err), nil
			}
			summary := market.SummarizeOrders(orders, top.MaxRank)
			sells, buys := topOrders(orders, 5, true)
			if len(sells) == 0 && len(buys) == 0 {
				sells, buys = topOrders(orders, 5, false)
			}
			return jsonResult(map[string]any{
				"item":             top,
				"priceSummary":     summary,
				"otherMatches":     items[1:min(len(items), 6)],
				"lowestSells":      sells,
				"highestBuys":      buys,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("compare_set_vs_parts",
			mcp.WithDescription("Compare Warframe Market live in-game prices of a full Prime/weapon/Warframe Set vs buying or selling all its individual parts separately (calculates set-vs-parts arbitrage spread). Supports Chinese or English queries."),
			mcp.WithString("query", mcp.Required(), mcp.Description("Set or item name in Chinese or English, e.g. '绝路 Prime', 'Gauss Prime', 'Wisp Prime Set'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := req.RequireString("query")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			comp, err := marketClient.CompareSetVsParts(ctx, query)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to compare set vs parts", err), nil
			}
			return jsonResult(comp)
		},
	)

	s.AddTool(
		mcp.NewTool("get_alecaframe_inventory",
			mcp.WithDescription("Get the user's Warframe account summary (MR, Platinum, Credits, Endo) and full Void Relic inventory (tier, code, refinement, count, vaulted status, rewards). Uses AlecaFrame public token if configured in config.json, and automatically falls back to decrypting AlecaFrame's local cache file when no token is configured."),
			mcp.WithString("tier", mcp.Description("Optional relic tier filter: Lith, Meso, Neo, Axi, or Requiem")),
			mcp.WithString("search", mcp.Description("Optional filter matching relic name (e.g. 'Neo A4') or reward item name (e.g. 'Mesa', 'Wisp')")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			tierFilter := strings.TrimSpace(req.GetString("tier", ""))
			searchFilter := strings.ToLower(strings.TrimSpace(req.GetString("search", "")))

			if alecaClient == nil {
				inv, err := localinventory.Load()
				if err != nil {
					return mcp.NewToolResultErrorFromErr("failed to load local AlecaFrame cache (is AlecaFrame installed and run at least once?)", err), nil
				}
				relicDB, dbErr := nameClient.LoadRelics(ctx)

				type localRelicEntry struct {
					Type       string                  `json:"type"`
					Name       string                  `json:"name"`
					Refinement string                  `json:"refinement"`
					FullName   string                  `json:"fullName"`
					Count      int                     `json:"count"`
					Vaulted    bool                    `json:"vaulted"`
					Rewards    []itemnames.RelicReward `json:"rewards,omitempty"`
				}

				rawRelics := inv.Relics()
				countsByTier := map[string]int{}
				totalRelics := 0
				vaultedRelics := 0
				entries := make([]localRelicEntry, 0, len(rawRelics))

				for _, m := range rawRelics {
					entry := localRelicEntry{
						Type:       "Unknown",
						Name:       m.ItemType,
						Refinement: "Intact",
						FullName:   m.ItemType,
						Count:      m.ItemCount,
					}
					if dbErr == nil {
						if info, ok := relicDB[m.ItemType]; ok {
							entry.Type = info.Tier
							entry.Name = info.Code
							entry.Refinement = info.Refinement
							entry.FullName = info.FullName
							entry.Vaulted = info.Vaulted
							entry.Rewards = info.Rewards
						}
					}

					countsByTier[entry.Type] += entry.Count
					totalRelics += entry.Count
					if entry.Vaulted {
						vaultedRelics += entry.Count
					}

					if tierFilter != "" && !strings.EqualFold(entry.Type, tierFilter) {
						continue
					}
					if searchFilter != "" {
						matched := strings.Contains(strings.ToLower(entry.FullName), searchFilter)
						if !matched {
							for _, rw := range entry.Rewards {
								if strings.Contains(strings.ToLower(rw.ItemName), searchFilter) {
									matched = true
									break
								}
							}
						}
						if !matched {
							continue
						}
					}
					entries = append(entries, entry)
				}

				tierRank := map[string]int{"Lith": 1, "Meso": 2, "Neo": 3, "Axi": 4, "Requiem": 5}
				sort.Slice(entries, func(i, j int) bool {
					ri, rj := tierRank[entries[i].Type], tierRank[entries[j].Type]
					if ri == 0 {
						ri = 99
					}
					if rj == 0 {
						rj = 99
					}
					if ri != rj {
						return ri < rj
					}
					if entries[i].Count != entries[j].Count {
						return entries[i].Count > entries[j].Count
					}
					return entries[i].FullName < entries[j].FullName
				})

				res := map[string]any{
					"source": "local_alecaframe_cache",
					"account": map[string]any{
						"masteryRank": inv.PlayerLevel,
						"credits":     inv.RegularCredits,
						"platinum":    inv.PremiumCredits,
						"endo":        inv.FusionPoints,
					},
					"summary": map[string]any{
						"totalStacks":   len(rawRelics),
						"matchedStacks": len(entries),
						"totalRelics":   totalRelics,
						"vaultedRelics": vaultedRelics,
						"countsByTier":  countsByTier,
					},
					"relics": entries,
				}
				if dbErr != nil {
					res["relicMetadataWarning"] = dbErr.Error()
				}
				return jsonResult(res)
			}

			stats, statsErr := alecaClient.GetPlayerStats(ctx)
			relics, relicsErr := alecaClient.GetRelicInventory(ctx)
			if statsErr != nil && relicsErr != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch AlecaFrame data", statsErr), nil
			}
			result := map[string]any{"source": "alecaframe_public_api"}
			if statsErr == nil {
				const maxDataPoints = 10
				const maxTrades = 20
				gdp := stats.GeneralDataPoints
				if len(gdp) > maxDataPoints {
					gdp = gdp[len(gdp)-maxDataPoints:]
				}
				trades := stats.Trades
				if len(trades) > maxTrades {
					trades = trades[len(trades)-maxTrades:]
				}
				result["stats"] = map[string]any{
					"generalDataPoints":     gdp,
					"totalDataPointsOnFile": len(stats.GeneralDataPoints),
					"trades":                trades,
					"totalTradesOnFile":     len(stats.Trades),
					"lastUpdate":            stats.LastUpdate,
					"userHash":              stats.UserHash,
					"username":              stats.Username,
				}
			} else {
				result["statsError"] = statsErr.Error()
			}
			if relicsErr == nil {
				result["relics"] = relics
			} else {
				result["relicsError"] = relicsErr.Error()
			}
			return jsonResult(result)
		},
	)

	s.AddTool(
		mcp.NewTool("get_farming_recommendation",
			mcp.WithDescription("Cross-reference AlecaFrame inventory (optional), live worldstate fissures/cycles, and Warframe Market data to suggest what to farm or sell right now"),
			mcp.WithString("marketItem", mcp.Description("Optional item name (Chinese or English) to include a live market price check for")),
			mcp.WithBoolean("valueRelics", mcp.Description("If true and AlecaFrame token is configured, compute radiant platinum value of your best relic per active fissure tier")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			marketItem := req.GetString("marketItem", "")
			valueRelics := req.GetBool("valueRelics", false)
			out, err := rec.Generate(ctx, marketItem, valueRelics)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to generate recommendation", err), nil
			}
			return jsonResult(out)
		},
	)

	s.AddTool(
		mcp.NewTool("get_mastery_fodder",
			mcp.WithDescription("List masterable Warframes/weapons/companions you have never leveled (guaranteed un-mastered), to raise Mastery Rank. Sorted by category then mastery requirement. Reads AlecaFrame's local cache."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			report, err := fodderFinder.Find(ctx, inv)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to compute mastery fodder", err), nil
			}
			return jsonResult(report)
		},
	)

	s.AddTool(
		mcp.NewTool("get_riven_mods",
			mcp.WithDescription("List owned Riven mods with decoded real stat percentages (not the raw obfuscated values DE stores). Reads AlecaFrame's local cache."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			var rivens []map[string]any
			for _, u := range inv.Upgrades {
				rivenType := riven.RivenTypeFromItemType(u.ItemType)
				if rivenType == "" {
					continue
				}
				fp, err := riven.ParseFingerprint(u.UpgradeFingerprint)
				if err != nil {
					continue
				}
				entry := map[string]any{
					"weapon":          nameClient.Lookup(ctx, fp.Compat),
					"rivenType":       rivenType,
					"rank":            fp.Lvl,
					"masteryRequired": fp.LvlReq,
					"rawPolarity":     fp.Pol,
				}
				disposition, ok := nameClient.Disposition(ctx, fp.Compat)
				if !ok {
					entry["statsUnavailable"] = true
					entry["note"] = "weapon disposition not found (possibly a modular weapon) — stats cannot be reliably decoded"
					rivens = append(rivens, entry)
					continue
				}
				entry["disposition"] = disposition
				stats, ok := rivenClient.Decode(ctx, rivenType, fp, disposition)
				if !ok {
					entry["statsUnavailable"] = true
					entry["note"] = "one or more stat tags not found in the riven tag table"
				} else {
					entry["stats"] = stats
				}
				rivens = append(rivens, entry)
			}
			return jsonResult(rivens)
		},
	)

	s.AddTool(
		mcp.NewTool("get_riven_auctions",
			mcp.WithDescription("Get live Warframe Market riven auction listings for a weapon, sorted by lowest asking price. Supports Chinese or English weapon names. Use alongside get_riven_mods and wfsim builder_rivens_read to evaluate rivens."),
			mcp.WithString("weapon", mcp.Required(), mcp.Description("Weapon name in Chinese or English, e.g. '绝路', '托里德', 'Torid', 'Rubico'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			weapon, err := req.RequireString("weapon")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			var slug, weaponEN, weaponZH string
			var disp float64
			if rec, ok := rivenWeapons.FindByName(ctx, weapon); ok {
				slug = rec.Slug
				weaponEN = rec.Name("en")
				weaponZH = rec.Name("zh-hans")
				disp = rec.Disposition
			} else {
				enWeapon, _, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, weapon, true)
				gameRef, ok := nameClient.FindByName(ctx, enWeapon)
				if !ok {
					return mcp.NewToolResultError(fmt.Sprintf("no weapon found matching %q", weapon)), nil
				}
				s2, ok := rivenWeapons.Slug(ctx, gameRef)
				if !ok {
					return mcp.NewToolResultError(fmt.Sprintf("%q isn't in the riven-compatible weapons list", nameClient.Lookup(ctx, gameRef))), nil
				}
				slug = s2
				weaponEN = nameClient.Lookup(ctx, gameRef)
			}
			auctions, total, err := rivenClient.SearchAuctions(ctx, slug, 10)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch riven auctions", err), nil
			}
			return jsonResult(map[string]any{
				"weapon":           weaponEN,
				"weaponZh":         weaponZH,
				"slug":             slug,
				"disposition":      disp,
				"totalListings":    total,
				"cheapestListings": auctions,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("search_community_builds",
			mcp.WithDescription("Search real, up-to-date community Warframe and weapon builds on Arsenyx (https://arsenyx.com, open-source Overframe alternative). Returns ranked builds with slug, URL, author, likes, views, forma count, and update time. Supports Chinese or English item names. Follow up with get_community_build to read full mods/arcanes/helminth/shards and check against local AlecaFrame inventory."),
			mcp.WithString("query", mcp.Required(), mcp.Description("Warframe or weapon name in Chinese or English, e.g. 'Xaku Prime', 'Wisp Prime', 'Dante', '托里德', 'Torid'")),
			mcp.WithString("sort", mcp.Description("Sort order: 'popular' (default, likes/bookmarks/views), 'trending', or 'updated'")),
			mcp.WithNumber("limit", mcp.Description("Max number of builds to return (default 8, max 20)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := req.RequireString("query")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			sortBy := req.GetString("sort", "popular")
			limit := req.GetInt("limit", 8)

			enQuery, zhName, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, query, true)
			uniqueName, _ := nameClient.FindByName(ctx, enQuery)

			builds, total, err := arsenyxClient.SearchBuilds(ctx, enQuery, uniqueName, sortBy, limit)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to search Arsenyx community builds", err), nil
			}
			return jsonResult(map[string]any{
				"source":        "arsenyx.com",
				"query":         query,
				"resolvedQuery": enQuery,
				"nameZh":        zhName,
				"matchedItem":   uniqueName,
				"sort":          sortBy,
				"totalMatches":  total,
				"returned":      len(builds),
				"builds":        builds,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_community_build",
			mcp.WithDescription("Fetch a full community build from Arsenyx (slots/mods, arcanes, Helminth subsume, Archon Shards, author guide) by slug OR by Warframe/weapon name (auto-picks top build). By default cross-references every Mod and Arcane against the user's local AlecaFrame inventory cache (reporting owned maxed, owned underleveled, and missing items) and fetches live Warframe Market PC in-game platinum prices for missing tradeable pieces."),
			mcp.WithString("slug", mcp.Description("Arsenyx build slug or URL (e.g. 'XBiUt7Aksq'). Provide either slug or query.")),
			mcp.WithString("query", mcp.Description("Warframe or weapon name in Chinese or English if slug is omitted (auto-selects top matching build).")),
			mcp.WithString("sort", mcp.Description("When using query instead of slug: 'popular' (default), 'trending', or 'updated'")),
			mcp.WithBoolean("checkInventory", mcp.Description("Cross-reference mods & arcanes against local AlecaFrame inventory cache (default true)")),
			mcp.WithBoolean("priceMissing", mcp.Description("Look up live Warframe Market PC in-game prices for missing tradeable mods/arcanes (default true)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			slug := strings.TrimSpace(req.GetString("slug", ""))
			query := strings.TrimSpace(req.GetString("query", ""))
			sortBy := req.GetString("sort", "popular")
			checkInv := req.GetBool("checkInventory", true)
			priceMissing := req.GetBool("priceMissing", true)

			if slug == "" && query == "" {
				return mcp.NewToolResultError("provide either 'slug' or 'query'"), nil
			}
			if slug == "" {
				enQuery, _, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, query, true)
				uniqueName, _ := nameClient.FindByName(ctx, enQuery)
				list, _, err := arsenyxClient.SearchBuilds(ctx, enQuery, uniqueName, sortBy, 1)
				if err != nil {
					return mcp.NewToolResultErrorFromErr("failed to search Arsenyx builds", err), nil
				}
				if len(list) == 0 {
					return mcp.NewToolResultText(fmt.Sprintf("No Arsenyx community builds found for %q (resolved: %q)", query, enQuery)), nil
				}
				slug = list[0].Slug
			}

			detail, err := arsenyxClient.GetBuild(ctx, slug)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch Arsenyx build", err), nil
			}

			resp := map[string]any{
				"source": "arsenyx.com",
				"build":  detail,
			}
			if checkInv {
				resp["inventoryAudit"] = arsenyx.AuditBuild(ctx, detail, nameClient, modClient, marketClient, priceMissing)
			}
			return jsonResult(resp)
		},
	)

	s.AddTool(
		mcp.NewTool("can_craft",
			mcp.WithDescription("Check whether an item can be built right now: compares its Blueprint + resource requirements against owned resources and blueprints in AlecaFrame's local cache. Supports Chinese or English item names."),
			mcp.WithString("item", mcp.Required(), mcp.Description("Item name in Chinese or English, e.g. '绝路 Prime', 'Rhino', 'Braton Prime'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			item, err := req.RequireString("item")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			enItem, _, _ := resolveQueryEN(ctx, marketClient, rivenWeapons, item, true)
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			report, err := craftChecker.Check(ctx, inv, enItem)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to check craftability", err), nil
			}
			return jsonResult(report)
		},
	)

	if err := server.ServeStdio(s); err != nil {
		log.Fatalf("warframe-mcp: server error: %v", err)
	}
}

func jsonResult(v any) (*mcp.CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultErrorFromErr("failed to marshal result", err), nil
	}
	return mcp.NewToolResultText(string(b)), nil
}
