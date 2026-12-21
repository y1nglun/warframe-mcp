// Package recommender cross-references AlecaFrame inventory (optional), live
// worldstate, and Warframe Market data into farming/trading suggestions.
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
	AlecaFrameNote    string         `json:"alecaframeNote,omitempty"`
	RelicCountsByTier map[string]int `json:"relicCountsByTier,omitempty"`
	SuggestedFissures []Fissure      `json:"suggestedFissures"`
	CycleNotes        []string       `json:"cycleNotes"`
	MarketNote        string         `json:"marketNote,omitempty"`
	TierValues        []TierValue    `json:"tierValues,omitempty"`
}

var cycleFields = []string{"cetusCycle", "vallisCycle", "cambionCycle", "earthCycle", "zarimanCycle", "duviriCycle"}

// Generate ranks active fissures (filtered by owned relic tiers when AlecaFrame
// is configured, or all active fissures when AlecaFrame is not configured),
// summarizes open-world cycles, and optionally checks market pricing & relic value.
func (r *Recommender) Generate(ctx context.Context, marketItemQuery string, valueRelics bool) (*Recommendation, error) {
	rec := &Recommendation{RelicCountsByTier: map[string]int{}}

	bestRelicByTier := map[string]alecaframe.Relic{}
	hasAlecaRelics := false
	if r.aleca != nil {
		relics, err := r.aleca.GetRelicInventory(ctx)
		if err == nil && len(relics) > 0 {
			hasAlecaRelics = true
			for _, rl := range relics {
				rec.RelicCountsByTier[rl.Type] += int(rl.Count)
				if cur, ok := bestRelicByTier[rl.Type]; !ok || rl.Count > cur.Count {
					bestRelicByTier[rl.Type] = rl
				}
			}
		} else if err != nil {
			rec.AlecaFrameNote = "AlecaFrame public token not configured or unavailable (" + err.Error() + "); showing general worldstate fissures instead."
		}
	} else {
		rec.AlecaFrameNote = "AlecaFrame public token not configured; showing general worldstate fissures. Configure alecaframe.userHash/publicToken in config.json to personalize by owned relics."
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

	if hasAlecaRelics {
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
	} else {
		rec.SuggestedFissures = append(rec.SuggestedFissures, fissures...)
	}

	sort.Slice(rec.SuggestedFissures, func(i, j int) bool {
		a, b := rec.SuggestedFissures[i], rec.SuggestedFissures[j]
		if a.IsHard != b.IsHard {
			return a.IsHard
		}
		return a.IsStorm && !b.IsStorm
	})
	if len(rec.SuggestedFissures) > 25 {
		rec.SuggestedFissures = rec.SuggestedFissures[:25]
	}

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
				ps := market.SummarizeOrders(orders, top.MaxRank)
				rec.MarketNote = formatSummary(top.Name("zh-hans"), top.Name("en"), ps)
			}
		}
	}

	if valueRelics && hasAlecaRelics && r.val != nil {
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

func formatSummary(zhName, enName string, ps market.PriceSummary) string {
	label := enName
	if zhName != "" && zhName != enName {
		label = fmt.Sprintf("%s (%s)", zhName, enName)
	}
	sellStr := "no ingame sellers"
	if ps.IngameLowestSell != nil {
		sellStr = fmt.Sprintf("lowest ingame sell %dp", *ps.IngameLowestSell)
	}
	buyStr := "no ingame buyers"
	if ps.IngameHighestBuy != nil {
		buyStr = fmt.Sprintf("highest ingame buy %dp", *ps.IngameHighestBuy)
	}
	if ps.SpreadPlatinum != nil {
		return fmt.Sprintf("%s: %s; %s (spread %dp)", label, sellStr, buyStr, *ps.SpreadPlatinum)
	}
	return fmt.Sprintf("%s: %s; %s", label, sellStr, buyStr)
}
