package riven

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
)

// auctionsURL uses the v1 API — v1's general item catalog is deprecated, but
// riven auction search hasn't been migrated to v2 yet (verified: v2 has no
// working auctions endpoint as of this writing).
const auctionsURL = "https://api.warframe.market/v1/auctions/search"

type AuctionAttribute struct {
	Value    float64 `json:"value"`
	Positive bool    `json:"positive"`
	URLName  string  `json:"url_name"`
}

type AuctionItem struct {
	WeaponURLName string             `json:"weapon_url_name"`
	Attributes    []AuctionAttribute `json:"attributes"`
	ReRolls       int                `json:"re_rolls"`
	Name          string             `json:"name"`
	MasteryLevel  int                `json:"mastery_level"`
	ModRank       int                `json:"mod_rank"`
	Polarity      string             `json:"polarity"`
}

type AuctionOwner struct {
	IngameName string `json:"ingame_name"`
	Reputation int    `json:"reputation"`
	Status     string `json:"status"`
}

type Auction struct {
	ID            string       `json:"id"`
	BuyoutPrice   *int         `json:"buyout_price"`
	StartingPrice int          `json:"starting_price"`
	TopBid        *int         `json:"top_bid"`
	Closed        bool         `json:"closed"`
	Visible       bool         `json:"visible"`
	Owner         AuctionOwner `json:"owner"`
	Item          AuctionItem  `json:"item"`
}

type auctionSearchEnvelope struct {
	Payload struct {
		Auctions []Auction `json:"auctions"`
	} `json:"payload"`
}

// SearchAuctions fetches live riven auctions for a weapon (by Market
// weapon_url_name, from WeaponsClient.Slug), returning up to limit results
// sorted by effective price ascending (buyout price if set, else starting
// price) — this data is inherently live/volatile, never cached.
func (c *Client) SearchAuctions(ctx context.Context, weaponSlug string, limit int) ([]Auction, int, error) {
	reqURL := fmt.Sprintf("%s?type=riven&weapon_url_name=%s&sort_by=price_asc", auctionsURL, url.QueryEscape(weaponSlug))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("riven: auction request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("riven: reading auction response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("riven: %s returned %d: %s", reqURL, resp.StatusCode, string(body))
	}

	var env auctionSearchEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, 0, fmt.Errorf("riven: decoding auctions: %w", err)
	}

	auctions := env.Payload.Auctions
	total := len(auctions)

	sort.Slice(auctions, func(i, j int) bool {
		return effectivePrice(auctions[i]) < effectivePrice(auctions[j])
	})
	if len(auctions) > limit {
		auctions = auctions[:limit]
	}
	return auctions, total, nil
}

func effectivePrice(a Auction) int {
	if a.BuyoutPrice != nil {
		return *a.BuyoutPrice
	}
	return a.StartingPrice
}
