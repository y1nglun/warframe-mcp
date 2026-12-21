// Package market wraps the Warframe Market v2 API (https://api.warframe.market/v2/).
// Endpoints and field names were confirmed against live responses: GET /items,
// GET /items/{slug}, and GET /orders/item/{slug} (not /items/{slug}/orders).
// Requests include Language: zh-hans so /items returns both zh-hans and en names
// in a single call.
package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const baseURL = "https://api.warframe.market/v2"

type Client struct {
	ttl        time.Duration
	httpClient *http.Client
	limiter    *rateLimiter

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	data      []byte
	expiresAt time.Time
}

// NewClient creates a Warframe Market v2 client rate-limited to 3 req/sec.
// ttlSeconds <= 0 disables caching.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		ttl:        time.Duration(ttlSeconds) * time.Second,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		limiter:    newRateLimiter(3, time.Second),
		cache:      make(map[string]cacheEntry),
	}
}

type i18nEntry struct {
	Name string `json:"name"`
	Icon string `json:"icon"`
}

type Item struct {
	ID      string               `json:"id"`
	Slug    string               `json:"slug"`
	GameRef string               `json:"gameRef"`
	Tags    []string             `json:"tags"`
	MaxRank *int                 `json:"maxRank,omitempty"`
	I18n    map[string]i18nEntry `json:"i18n"`
}

func (it Item) Name(lang string) string {
	if e, ok := it.I18n[lang]; ok && e.Name != "" {
		return e.Name
	}
	if e, ok := it.I18n["en"]; ok && e.Name != "" {
		return e.Name
	}
	return it.Slug
}

type itemsEnvelope struct {
	Data []Item `json:"data"`
}

func normalizeQuery(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	repl := strings.NewReplacer("·", " ", "・", " ", "•", " ", "_", " ", "-", " ")
	s = repl.Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func (c *Client) allItems(ctx context.Context) ([]Item, error) {
	body, err := c.getCached(ctx, "/items:zh-hans", "/items", true)
	if err != nil {
		return nil, err
	}
	var env itemsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("market: decoding items: %w", err)
	}
	return env.Data, nil
}

// SearchItem finds items matching query across Chinese (zh-hans), English (en),
// and slug (case-insensitive) using the cached full item list.
func (c *Client) SearchItem(ctx context.Context, query string) ([]Item, error) {
	all, err := c.allItems(ctx)
	if err != nil {
		return nil, err
	}

	q := normalizeQuery(query)
	if q == "" {
		return nil, nil
	}
	qNoSpace := strings.ReplaceAll(q, " ", "")

	matchRank := func(it Item) (int, int) {
		candidates := []string{
			normalizeQuery(it.Name("zh-hans")),
			normalizeQuery(it.Name("en")),
			normalizeQuery(it.Slug),
		}
		bestRank := 99
		bestLen := 9999
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			candNoSpace := strings.ReplaceAll(cand, " ", "")
			r := 99
			switch {
			case cand == q || candNoSpace == qNoSpace:
				r = 0
			case strings.HasPrefix(cand, q) || strings.HasPrefix(candNoSpace, qNoSpace):
				r = 1
			case strings.Contains(cand, q) || strings.Contains(candNoSpace, qNoSpace):
				r = 2
			}
			if r < bestRank || (r == bestRank && len(cand) < bestLen) {
				bestRank = r
				bestLen = len(cand)
			}
		}
		return bestRank, bestLen
	}

	type scored struct {
		item Item
		rank int
		len  int
	}
	var hits []scored
	for _, it := range all {
		r, l := matchRank(it)
		if r < 99 {
			hits = append(hits, scored{item: it, rank: r, len: l})
		}
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		if hits[i].len != hits[j].len {
			return hits[i].len < hits[j].len
		}
		return hits[i].item.Name("en") < hits[j].item.Name("en")
	})

	matches := make([]Item, len(hits))
	for i, h := range hits {
		matches[i] = h.item
	}
	return matches, nil
}

// ResolveName translates a Chinese or English item name into its English display
// name, Chinese display name, and gameRef via Warframe Market's bilingual catalog.
// When stripSet is true (used for base-item lookups like lookup_item/can_craft),
// a matching Set entry (e.g. "绝路 Prime 一套" -> "Rubico Prime") is preferred
// over individual component parts like Barrel/Stock.
func (c *Client) ResolveName(ctx context.Context, query string, stripSet bool) (enName, zhName, gameRef string, ok bool) {
	matches, err := c.SearchItem(ctx, query)
	if err != nil || len(matches) == 0 {
		return "", "", "", false
	}
	chosen := matches[0]
	if stripSet {
		qNorm := normalizeQuery(query)
		// If the top match isn't an exact match itself, prefer a matching *_set entry
		// so querying "绝路 Prime" resolves to "Rubico Prime" rather than "Rubico Prime Barrel".
		if normalizeQuery(chosen.Name("zh-hans")) != qNorm && normalizeQuery(chosen.Name("en")) != qNorm {
			for _, m := range matches[:min(len(matches), 10)] {
				if strings.HasSuffix(m.Slug, "_set") || slices.Contains(m.Tags, "set") {
					chosen = m
					break
				}
			}
		}
	}
	en := chosen.Name("en")
	zh := chosen.Name("zh-hans")
	ref := chosen.GameRef
	if stripSet {
		if strings.HasSuffix(en, " Set") {
			en = strings.TrimSuffix(en, " Set")
			// Set gameRef points to a virtual set path, not the actual weapon/frame uniqueName.
			ref = ""
		}
		zh = strings.TrimSuffix(zh, " 一套")
	}
	return en, zh, ref, true
}

type OrderUser struct {
	IngameName string `json:"ingameName"`
	Status     string `json:"status"`
	Reputation int    `json:"reputation"`
}

type Order struct {
	ID       string    `json:"id"`
	Platinum int       `json:"platinum"`
	Quantity int       `json:"quantity"`
	Rank     *int      `json:"rank,omitempty"`
	Type     string    `json:"type"` // "buy" or "sell"
	Platform string    `json:"platform"`
	Region   string    `json:"region"`
	Visible  bool      `json:"visible"`
	User     OrderUser `json:"user"`
}

type ordersEnvelope struct {
	Data []Order `json:"data"`
}

// GetOrders fetches live buy/sell orders for an item by its slug.
func (c *Client) GetOrders(ctx context.Context, slug string) ([]Order, error) {
	path := fmt.Sprintf("/orders/item/%s", slug)
	body, err := c.getCached(ctx, path, path, false)
	if err != nil {
		return nil, err
	}
	var env ordersEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("market: decoding orders for %s: %w", slug, err)
	}
	return env.Data, nil
}

// PriceSummary summarizes live in-game orders and bid/ask spread for an item.
type PriceSummary struct {
	IngameSellerCount    int      `json:"ingameSellerCount"`
	IngameBuyerCount     int      `json:"ingameBuyerCount"`
	IngameLowestSell     *int     `json:"ingameLowestSell,omitempty"`
	IngameTop5MedianSell *float64 `json:"ingameTop5MedianSell,omitempty"`
	IngameHighestBuy     *int     `json:"ingameHighestBuy,omitempty"`
	SpreadPlatinum       *int     `json:"spreadPlatinum,omitempty"`
	SpreadPercent        *float64 `json:"spreadPercent,omitempty"`
	Rank0LowestSell      *int     `json:"rank0LowestSell,omitempty"`
	MaxRank              *int     `json:"maxRank,omitempty"`
	MaxRankLowestSell    *int     `json:"maxRankLowestSell,omitempty"`
	RankUpgradePremium   *int     `json:"rankUpgradePremium,omitempty"`
}

// SummarizeOrders computes live in-game (status == "ingame") sell/buy prices,
// spread, top-5 median sell price, and rank-0 vs max-rank upgrade premium.
func SummarizeOrders(orders []Order, maxRank *int) PriceSummary {
	var ingameSells, ingameBuys []Order
	for _, o := range orders {
		if !o.Visible || !strings.EqualFold(o.User.Status, "ingame") {
			continue
		}
		switch strings.ToLower(o.Type) {
		case "sell":
			ingameSells = append(ingameSells, o)
		case "buy":
			ingameBuys = append(ingameBuys, o)
		}
	}
	sort.Slice(ingameSells, func(i, j int) bool { return ingameSells[i].Platinum < ingameSells[j].Platinum })
	sort.Slice(ingameBuys, func(i, j int) bool { return ingameBuys[i].Platinum > ingameBuys[j].Platinum })

	ps := PriceSummary{
		IngameSellerCount: len(ingameSells),
		IngameBuyerCount:  len(ingameBuys),
		MaxRank:           maxRank,
	}

	if len(ingameSells) > 0 {
		v := ingameSells[0].Platinum
		ps.IngameLowestSell = &v
		n := min(len(ingameSells), 5)
		med := medianInt(ingameSells[:n])
		ps.IngameTop5MedianSell = &med
	}
	if len(ingameBuys) > 0 {
		v := ingameBuys[0].Platinum
		ps.IngameHighestBuy = &v
	}
	if ps.IngameLowestSell != nil && ps.IngameHighestBuy != nil {
		sp := *ps.IngameLowestSell - *ps.IngameHighestBuy
		ps.SpreadPlatinum = &sp
		if *ps.IngameLowestSell > 0 {
			pct := math.Round(float64(sp)/float64(*ps.IngameLowestSell)*1000) / 10
			ps.SpreadPercent = &pct
		}
	}

	if maxRank != nil && *maxRank > 0 {
		var r0, rMax *int
		for _, o := range ingameSells {
			if o.Rank == nil {
				continue
			}
			if *o.Rank == 0 && r0 == nil {
				v := o.Platinum
				r0 = &v
			}
			if *o.Rank == *maxRank && rMax == nil {
				v := o.Platinum
				rMax = &v
			}
		}
		ps.Rank0LowestSell = r0
		ps.MaxRankLowestSell = rMax
		if r0 != nil && rMax != nil {
			prem := *rMax - *r0
			ps.RankUpgradePremium = &prem
		}
	}

	return ps
}

func medianInt(orders []Order) float64 {
	n := len(orders)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return float64(orders[n/2].Platinum)
	}
	return float64(orders[n/2-1].Platinum+orders[n/2].Platinum) / 2.0
}

// PartPrice holds live in-game pricing for one component of a set.
type PartPrice struct {
	Slug          string       `json:"slug"`
	NameEN        string       `json:"nameEn"`
	NameZH        string       `json:"nameZh,omitempty"`
	PriceSummary  PriceSummary `json:"priceSummary"`
}

// SetComparison compares buying/selling a full set vs its individual parts.
type SetComparison struct {
	SetSlug            string      `json:"setSlug"`
	SetNameEN          string      `json:"setNameEn"`
	SetNameZH          string      `json:"setNameZh,omitempty"`
	SetPrice           PriceSummary `json:"setPrice"`
	Parts              []PartPrice `json:"parts"`
	PartsLowestSellSum int         `json:"partsLowestSellSum"`
	PartsHighestBuySum int         `json:"partsHighestBuySum"`
	// SetMinusPartsSell > 0 means buying parts separately is cheaper than buying the set
	// (or assembling parts to sell as a set earns profit).
	SetMinusPartsSell  *int        `json:"setMinusPartsSell,omitempty"`
	Note               string      `json:"note"`
}

// CompareSetVsParts locates the Prime/weapon/frame set matching query, fetches
// live in-game orders for the set and every individual component, and calculates
// the set-vs-parts price difference.
func (c *Client) CompareSetVsParts(ctx context.Context, query string) (*SetComparison, error) {
	matches, err := c.SearchItem(ctx, query)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("no Warframe Market item found matching %q", query)
	}

	var setItem *Item
	for i := range matches {
		if strings.HasSuffix(matches[i].Slug, "_set") || slices.Contains(matches[i].Tags, "set") {
			setItem = &matches[i]
			break
		}
	}
	if setItem == nil {
		// Try appending "_set" to the base slug of the top match.
		all, err := c.allItems(ctx)
		if err != nil {
			return nil, err
		}
		base := matches[0].Slug
		for _, suffix := range []string{"_blueprint", "_chassis_blueprint", "_neuroptics_blueprint", "_systems_blueprint", "_barrel", "_receiver", "_stock", "_blade", "_handle", "_hilt", "_gauntlet", "_string", "_grip", "_lower_limb", "_upper_limb", "_head", "_link", "_pouch", "_stars", "_boot", "_chain", "_disc", "_guard", "_ornament"} {
			base = strings.TrimSuffix(base, suffix)
		}
		want := base + "_set"
		for i := range all {
			if all[i].Slug == want {
				setItem = &all[i]
				break
			}
		}
	}
	if setItem == nil {
		return nil, fmt.Errorf("no tradeable set found matching %q (top match was %q)", query, matches[0].Name("en"))
	}

	prefix := strings.TrimSuffix(setItem.Slug, "_set") + "_"
	all, err := c.allItems(ctx)
	if err != nil {
		return nil, err
	}

	var partItems []Item
	for _, it := range all {
		if it.Slug == setItem.Slug {
			continue
		}
		if strings.HasPrefix(it.Slug, prefix) && !strings.HasSuffix(it.Slug, "_set") {
			partItems = append(partItems, it)
		}
	}
	if len(partItems) == 0 {
		return nil, fmt.Errorf("found set %q (%s), but no individual component listings matched prefix %q", setItem.Name("en"), setItem.Slug, prefix)
	}

	setOrders, err := c.GetOrders(ctx, setItem.Slug)
	if err != nil {
		return nil, err
	}
	setSummary := SummarizeOrders(setOrders, setItem.MaxRank)

	comp := &SetComparison{
		SetSlug:   setItem.Slug,
		SetNameEN: setItem.Name("en"),
		SetNameZH: setItem.Name("zh-hans"),
		SetPrice:  setSummary,
	}

	allPartsHaveSell := true
	for _, p := range partItems {
		orders, err := c.GetOrders(ctx, p.Slug)
		if err != nil {
			continue
		}
		ps := SummarizeOrders(orders, p.MaxRank)
		comp.Parts = append(comp.Parts, PartPrice{
			Slug:         p.Slug,
			NameEN:       p.Name("en"),
			NameZH:       p.Name("zh-hans"),
			PriceSummary: ps,
		})
		if ps.IngameLowestSell != nil {
			comp.PartsLowestSellSum += *ps.IngameLowestSell
		} else {
			allPartsHaveSell = false
		}
		if ps.IngameHighestBuy != nil {
			comp.PartsHighestBuySum += *ps.IngameHighestBuy
		}
	}

	if setSummary.IngameLowestSell != nil && allPartsHaveSell {
		diff := *setSummary.IngameLowestSell - comp.PartsLowestSellSum
		comp.SetMinusPartsSell = &diff
		switch {
		case diff > 0:
			comp.Note = fmt.Sprintf("Buying individual parts saves %dp compared to the full set (or assembling parts to sell as a set has +%dp margin; note: some weapons need 2x of identical parts like blades/handles).", diff, diff)
		case diff < 0:
			comp.Note = fmt.Sprintf("Buying the full set is %dp cheaper than buying each distinct part separately.", -diff)
		default:
			comp.Note = "Full set and sum of distinct parts have the exact same lowest in-game sell price."
		}
	} else {
		comp.Note = "Some parts or the set currently have no in-game sellers; check individual part summaries."
	}

	return comp, nil
}

func (c *Client) getCached(ctx context.Context, cacheKey, path string, withZhHeader bool) ([]byte, error) {
	c.mu.Lock()
	if entry, ok := c.cache[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.data, nil
	}
	c.mu.Unlock()

	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}

	reqURL := baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Platform", "pc")
	if withZhHeader {
		req.Header.Set("Language", "zh-hans")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("market: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("market: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("market: %s returned %d: %s", reqURL, resp.StatusCode, string(body))
	}

	if c.ttl > 0 {
		c.mu.Lock()
		c.cache[cacheKey] = cacheEntry{data: body, expiresAt: time.Now().Add(c.ttl)}
		c.mu.Unlock()
	}
	return body, nil
}
