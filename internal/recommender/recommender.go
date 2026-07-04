// Package recommender cross-references AlecaFrame inventory, live worldstate,
// and Warframe Market data into farming/trading suggestions.
package recommender

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"warframe-mcp/internal/alecaframe"
	"warframe-mcp/internal/market"
	"warframe-mcp/internal/valuation"
	"warframe-mcp/internal/worldstate"
)

type Recommender struct {
	aleca *alecaframe.Client
	world *worldstate.Client
	mkt   *market.Client
	val   *valuation.Calculator
}

func New(aleca *alecaframe.Client, world *worldstate.Client, mkt *market.Client, val *valuation.Calculator) *Recommender {
	return &Recommender{aleca: aleca, world: world, mkt: mkt, val: val}
}

type Fissure struct {
	Node        string `json:"node"`
	MissionType string `json:"missionType"`
	Tier        string `json:"tier"`
	Expiry      string `json:"expiry"`
	IsStorm     bool   `json:"isStorm"`
	IsHard      bool   `json:"isHard"`
}

// TierValue is the best radiant expected-platinum value among the player's
// owned relics of one tier.
type TierValue struct {
	Tier           string  `json:"tier"`
	BestRelic      string  `json:"bestRelic"`
	OwnedCount     uint32  `json:"ownedCount"`
	RadiantExpPlat float64 `json:"radiantExpectedPlatinum"`
}

type Recommendation struct {
	RelicCountsByTier map[string]int `json:"relicCountsByTier"`
	SuggestedFissures []Fissure      `json:"suggestedFissures"`
	CycleNotes        []string       `json:"cycleNotes"`
	MarketNote        string         `json:"marketNote,omitempty"`
	TierValues        []TierValue    `json:"tierValues,omitempty"`
}

var cycleFields = []string{"cetusCycle", "vallisCycle", "cambionCycle", "earthCycle", "zarimanCycle", "duviriCycle"}

// Generate ranks the player's owned relic tiers, matches them against
// currently active fissures, and notes open-world cycle state. If
// marketItemQuery is non-empty, it's also resolved to a live order summary.
// If valueRelics is true, it also computes the radiant expected-platinum value
// of the player's highest-count relic in each matched tier (slower — this hits
// the rate-limited market API for each reward item).
func (r *Recommender) Generate(ctx context.Context, marketItemQuery string, valueRelics bool) (*Recommendation, error) {
	rec := &Recommendation{RelicCountsByTier: map[string]int{}}

	relics, err := r.aleca.GetRelicInventory(ctx)
	if err != nil {
		return nil, fmt.Errorf("recommender: fetching relic inventory: %w", err)
	}
	// Track the single highest-count relic per tier, for optional valuation.
	bestRelicByTier := map[string]alecaframe.Relic{}
	for _, rl := range relics {
		rec.RelicCountsByTier[rl.Type] += int(rl.Count)
		if cur, ok := bestRelicByTier[rl.Type]; !ok || rl.Count > cur.Count {
			bestRelicByTier[rl.Type] = rl
		}
	}

	ws, err := r.world.GetWorldstate(ctx)
	if err != nil {
		return nil, fmt.Errorf("recommender: fetching worldstate: %w", err)
	}

	var fissures []Fissure
	if raw, ok := ws["fissures"]; ok {
		if err := json.Unmarshal(raw, &fissures); err != nil {
			return nil, fmt.Errorf("recommender: decoding fissures: %w", err)
		}
	}

	ownedTiers := make(map[string]bool, len(rec.RelicCountsByTier))
	for tier, count := range rec.RelicCountsByTier {
		if count > 0 {
			ownedTiers[tier] = true
		}
	}

	for _, f := range fissures {
		if ownedTiers[f.Tier] {
			rec.SuggestedFissures = append(rec.SuggestedFissures, f)
		}
	}
	sort.Slice(rec.SuggestedFissures, func(i, j int) bool {
		a, b := rec.SuggestedFissures[i], rec.SuggestedFissures[j]
		if a.IsHard != b.IsHard {
			return a.IsHard
		}
		return a.IsStorm && !b.IsStorm
	})

	for _, cycleField := range cycleFields {
		raw, ok := ws[cycleField]
		if !ok {
			continue
		}
		var generic map[string]json.RawMessage
		if err := json.Unmarshal(raw, &generic); err != nil {
			continue
		}
		var state, timeLeft, expiry string
		if s, ok := generic["state"]; ok {
			_ = json.Unmarshal(s, &state)
		}
		if t, ok := generic["timeLeft"]; ok {
			_ = json.Unmarshal(t, &timeLeft)
		}
		if e, ok := generic["expiry"]; ok {
			_ = json.Unmarshal(e, &expiry)
		}
		if state == "" {
			continue
		}
		if timeLeft != "" {
			rec.CycleNotes = append(rec.CycleNotes, fmt.Sprintf("%s: %s (%s left)", cycleField, state, timeLeft))
		} else {
			rec.CycleNotes = append(rec.CycleNotes, fmt.Sprintf("%s: %s (until %s)", cycleField, state, expiry))
		}
	}

	if marketItemQuery != "" && r.mkt != nil {
		items, err := r.mkt.SearchItem(ctx, marketItemQuery)
		if err == nil && len(items) > 0 {
			top := items[0]
			if orders, err := r.mkt.GetOrders(ctx, top.Slug); err == nil {
				rec.MarketNote = summarizeOrders(top.Name("en"), orders)
			}
		}
	}

	if valueRelics && r.val != nil {
		// Only value tiers that have an active matching fissure — no point
		// pricing relics the player can't crack right now.
		matchedTiers := map[string]bool{}
		for _, f := range rec.SuggestedFissures {
			matchedTiers[f.Tier] = true
		}
		for tier := range matchedTiers {
			best, ok := bestRelicByTier[tier]
			if !ok {
				continue
			}
			states, err := r.val.RelicValue(ctx, tier, best.Name)
			if err != nil {
				continue
			}
			tv := TierValue{Tier: tier, BestRelic: strings.TrimSpace(best.Name), OwnedCount: best.Count}
			for _, s := range states {
				if strings.EqualFold(s.State, "Radiant") {
					tv.RadiantExpPlat = s.ExpectedPlatinum
				}
			}
			rec.TierValues = append(rec.TierValues, tv)
		}
		sort.Slice(rec.TierValues, func(i, j int) bool {
			return rec.TierValues[i].RadiantExpPlat > rec.TierValues[j].RadiantExpPlat
		})
	}

	return rec, nil
}

func summarizeOrders(itemName string, orders []market.Order) string {
	var sells, buys []market.Order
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

	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: ", itemName)
	if len(sells) > 0 {
		fmt.Fprintf(&sb, "lowest sell %dp", sells[0].Platinum)
	} else {
		sb.WriteString("no visible sell orders")
	}
	sb.WriteString("; ")
	if len(buys) > 0 {
		fmt.Fprintf(&sb, "highest buy %dp", buys[0].Platinum)
	} else {
		sb.WriteString("no visible buy orders")
	}
	return sb.String()
}
