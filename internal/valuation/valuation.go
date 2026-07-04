// Package valuation combines relic drop-data with live Warframe Market prices
// to compute the expected platinum value of a relic at each refinement state.
package valuation

import (
	"context"
	"strings"

	"warframe-mcp/internal/dropdata"
	"warframe-mcp/internal/market"
)

type RewardValue struct {
	ItemName        string  `json:"itemName"`
	Rarity          string  `json:"rarity"`
	Chance          float64 `json:"chance"`
	Tradable        bool    `json:"tradable"`
	LowestSellPrice int     `json:"lowestSellPrice,omitempty"`
	WeightedValue   float64 `json:"weightedValue"`
}

type StateValue struct {
	State            string        `json:"state"`
	Rewards          []RewardValue `json:"rewards"`
	ExpectedPlatinum float64       `json:"expectedPlatinum"`
}

type Calculator struct {
	dropClient   *dropdata.Client
	marketClient *market.Client
}

func New(dropClient *dropdata.Client, marketClient *market.Client) *Calculator {
	return &Calculator{dropClient: dropClient, marketClient: marketClient}
}

// RelicValue returns, for every refinement state (Intact/Exceptional/
// Flawless/Radiant), each possible reward's live market price and its
// chance-weighted contribution to the relic's expected platinum value.
func (c *Calculator) RelicValue(ctx context.Context, tier, relicName string) ([]StateValue, error) {
	sets, err := c.dropClient.GetRelicRewards(ctx, tier, relicName)
	if err != nil {
		return nil, err
	}

	// Reward items repeat across all 4 states, so cache each item's price
	// once instead of re-querying the market per state.
	priceCache := make(map[string]int)
	priceOf := func(itemName string) int {
		key := strings.ToLower(itemName)
		if p, ok := priceCache[key]; ok {
			return p
		}
		p := c.lowestSellPrice(ctx, itemName)
		priceCache[key] = p
		return p
	}

	out := make([]StateValue, 0, len(sets))
	for _, set := range sets {
		sv := StateValue{State: set.State}
		for _, r := range set.Rewards {
			price := priceOf(r.ItemName)
			rv := RewardValue{
				ItemName: r.ItemName,
				Rarity:   r.Rarity,
				Chance:   r.Chance,
				Tradable: price >= 0,
			}
			if rv.Tradable {
				rv.LowestSellPrice = price
				rv.WeightedValue = (r.Chance / 100) * float64(price)
				sv.ExpectedPlatinum += rv.WeightedValue
			}
			sv.Rewards = append(sv.Rewards, rv)
		}
		out = append(out, sv)
	}
	return out, nil
}

// lowestSellPrice returns the lowest visible sell order's platinum price for
// itemName, or -1 if the item isn't found or isn't tradable on the market.
func (c *Calculator) lowestSellPrice(ctx context.Context, itemName string) int {
	items, err := c.marketClient.SearchItem(ctx, itemName)
	if err != nil || len(items) == 0 {
		return -1
	}

	target := strings.ToLower(itemName)
	match := items[0]
	for _, it := range items {
		if strings.ToLower(it.Name("en")) == target {
			match = it
			break
		}
	}

	orders, err := c.marketClient.GetOrders(ctx, match.Slug)
	if err != nil {
		return -1
	}
	lowest := -1
	for _, o := range orders {
		if !o.Visible || strings.ToLower(o.Type) != "sell" {
			continue
		}
		if lowest == -1 || o.Platinum < lowest {
			lowest = o.Platinum
		}
	}
	return lowest
}
