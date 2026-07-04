package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"warframe-mcp/internal/alecaframe"
	"warframe-mcp/internal/buildanalysis"
	"warframe-mcp/internal/config"
	"warframe-mcp/internal/dropdata"
	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
	"warframe-mcp/internal/market"
	"warframe-mcp/internal/mastery"
	"warframe-mcp/internal/moddata"
	"warframe-mcp/internal/recommender"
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

// topOrders returns up to limit visible sell orders (lowest platinum first)
// and up to limit visible buy orders (highest platinum first), keeping tool
// responses bounded regardless of how many hundreds of orders an item has.
func topOrders(orders []market.Order, limit int) (sells, buys []market.Order) {
	for _, o := range orders {
		if !o.Visible {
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
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("warframe-mcp: %v", err)
	}

	alecaClient := alecaframe.NewClient(cfg.AlecaFrame.UserHash, cfg.AlecaFrame.PublicToken)
	worldClient := worldstate.NewClient("pc", cfg.Cache.WorldStateTTL)
	marketClient := market.NewClient(cfg.Cache.MarketDataTTL)
	dropClient := dropdata.NewClient(24 * 60 * 60) // drop tables only change with game updates
	valuationCalc := valuation.New(dropClient, marketClient)
	rec := recommender.New(alecaClient, worldClient, marketClient, valuationCalc)
	nameClient := itemnames.NewClient(24 * 60 * 60) // item names only change with game updates
	modClient := moddata.NewClient(24 * 60 * 60)    // mod stats only change with game updates
	analyzer := buildanalysis.New(nameClient, modClient)
	fodderFinder := mastery.New(nameClient)

	s := server.NewMCPServer(
		"warframe-mcp",
		"1.0.0",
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
		mcp.NewTool("get_owned_inventory",
			mcp.WithDescription("Get the actual owned Warframes, weapons, companions, and mastery progress (with display names) by reading AlecaFrame's local cache file. Requires AlecaFrame installed and run at least once on this machine."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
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
		mcp.NewTool("get_frame_build",
			mcp.WithDescription("Read the equipped mod loadout (all configs A/B/C) for a specific owned Warframe or weapon, with resolved mod names, polarities, and ranks. Reads AlecaFrame's local cache."),
			mcp.WithString("item", mcp.Required(), mcp.Description("Warframe or weapon name, e.g. 'Volt' or 'Rubico Prime'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			item, err := req.RequireString("item")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			build, err := analyzer.GetBuild(ctx, inv, item)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to read build", err), nil
			}
			return jsonResult(build)
		},
	)

	s.AddTool(
		mcp.NewTool("analyze_build",
			mcp.WithDescription("Analyze a specific owned Warframe's build: shows its equipped mods and checks a curated list of staple mods, reporting which are equipped, owned-but-not-equipped, or not owned. Warframes only. Reads AlecaFrame's local cache."),
			mcp.WithString("frame", mcp.Required(), mcp.Description("Warframe name, e.g. 'Volt' or 'Excalibur Umbra'")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			frame, err := req.RequireString("frame")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			inv, err := localinventory.Load()
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to load local inventory", err), nil
			}
			analysis, err := analyzer.Analyze(ctx, inv, frame)
			if err != nil {
				return mcp.NewToolResultErrorFromErr("failed to analyze build", err), nil
			}
			return jsonResult(analysis)
		},
	)

	s.AddTool(
		mcp.NewTool("search_market_item",
			mcp.WithDescription("Look up an item on Warframe Market and return its current sell/buy orders"),
			mcp.WithString("query", mcp.Required(), mcp.Description("Item name to search for, e.g. 'Nikana Prime Blueprint'")),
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
			sells, buys := topOrders(orders, 5)
			return jsonResult(map[string]any{
				"item":         top,
				"otherMatches": items[1:min(len(items), 6)],
				"lowestSells":  sells,
				"highestBuys":  buys,
			})
		},
	)

	s.AddTool(
		mcp.NewTool("get_alecaframe_inventory",
			mcp.WithDescription("Get the authenticated user's Warframe account progress and relic inventory via AlecaFrame"),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			stats, statsErr := alecaClient.GetPlayerStats(ctx)
			relics, relicsErr := alecaClient.GetRelicInventory(ctx)
			if statsErr != nil && relicsErr != nil {
				return mcp.NewToolResultErrorFromErr("failed to fetch AlecaFrame data", statsErr), nil
			}
			result := map[string]any{}
			if statsErr == nil {
				// Data points and trades are chronological (oldest first) and can run
				// into the hundreds; only the most recent ones matter for "what's my
				// current progress" questions, so cap them to keep responses small.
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
			mcp.WithDescription("Cross-reference AlecaFrame inventory, worldstate, and market data to suggest what to farm or sell right now"),
			mcp.WithString("marketItem", mcp.Description("Optional item name to include a live market price check for")),
			mcp.WithBoolean("valueRelics", mcp.Description("If true, also compute the radiant platinum value of your best relic per active fissure tier (slower — hits the market API)")),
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
