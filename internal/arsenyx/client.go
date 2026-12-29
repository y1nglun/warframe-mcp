// Package arsenyx queries public community Warframe/weapon builds from
// Arsenyx (https://arsenyx.com, open-source MIT build planner with public JSON
// API at https://api.arsenyx.com) and optionally cross-references every Mod and
// Arcane against the player's local AlecaFrame inventory cache plus live
// Warframe Market prices for missing pieces.
package arsenyx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
	"warframe-mcp/internal/market"
	"warframe-mcp/internal/moddata"
)

const (
	apiBaseURL = "https://api.arsenyx.com"
	webBaseURL = "https://arsenyx.com/builds/"
)

type cacheEntry struct {
	data      []byte
	expiresAt time.Time
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu    sync.Mutex
	cache map[string]cacheEntry
}

func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 20 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
		cache:      make(map[string]cacheEntry),
	}
}

// ─── Wire structs for Arsenyx API ────────────────────────────────────────────

type apiListResp struct {
	Builds []apiBuildSummary `json:"builds"`
	Total  int               `json:"total"`
}

type apiBuildSummary struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	LikeCount     int    `json:"likeCount"`
	BookmarkCount int    `json:"bookmarkCount"`
	ViewCount     int    `json:"viewCount"`
	FormaCount    int    `json:"formaCount"`
	HasGuide      bool   `json:"hasGuide"`
	HasShards     bool   `json:"hasShards"`
	UpdatedAt     string `json:"updatedAt"`
	Item          struct {
		UniqueName string `json:"uniqueName"`
		Name       string `json:"name"`
		Category   string `json:"category"`
	} `json:"item"`
	User *struct {
		Username        string `json:"username"`
		DisplayUsername string `json:"displayUsername"`
	} `json:"user"`
}

type apiBuildDetail struct {
	apiBuildSummary
	BuildData struct {
		Slots map[string]*struct {
			Rank int `json:"rank"`
			Mod  *struct {
				Name        string `json:"name"`
				UniqueName  string `json:"uniqueName"`
				Polarity    string `json:"polarity"`
				FusionLimit int    `json:"fusionLimit"`
				Tradable    bool   `json:"tradable"`
			} `json:"mod"`
		} `json:"slots"`
		Arcanes []*struct {
			Rank   int `json:"rank"`
			Arcane *struct {
				Name       string `json:"name"`
				UniqueName string `json:"uniqueName"`
				Tradable   bool   `json:"tradable"`
			} `json:"arcane"`
		} `json:"arcanes"`
		Helminth map[string]*struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"helminth"`
		Shards []*struct {
			Color     string `json:"color"`
			Tauforged bool   `json:"tauforged"`
			Stat      string `json:"stat"`
		} `json:"shards"`
	} `json:"buildData"`
	Guide *struct {
		Summary     string `json:"summary"`
		Description string `json:"description"`
	} `json:"guide"`
}

// ─── Clean public response types ─────────────────────────────────────────────

type BuildSummary struct {
	Slug           string `json:"slug"`
	URL            string `json:"url"`
	Name           string `json:"name"`
	ItemName       string `json:"itemName"`
	ItemUniqueName string `json:"itemUniqueName,omitempty"`
	Category       string `json:"category,omitempty"`
	Author         string `json:"author,omitempty"`
	Likes          int    `json:"likes"`
	Bookmarks      int    `json:"bookmarks"`
	Views          int    `json:"views"`
	FormaCount     int    `json:"formaCount"`
	HasShards      bool   `json:"hasShards"`
	HasGuide       bool   `json:"hasGuide"`
	UpdatedAt      string `json:"updatedAt"`
}

type SlotEntry struct {
	Slot       string `json:"slot"`
	Name       string `json:"name"`
	UniqueName string `json:"uniqueName,omitempty"`
	Rank       int    `json:"rank"`
	MaxRank    int    `json:"maxRank,omitempty"`
	Polarity   string `json:"polarity,omitempty"`
	Tradable   bool   `json:"tradable"`
}

type ArcaneEntry struct {
	Name       string `json:"name"`
	UniqueName string `json:"uniqueName,omitempty"`
	Rank       int    `json:"rank"`
	Tradable   bool   `json:"tradable"`
}

type HelminthEntry struct {
	ReplacedAbilitySlot int    `json:"replacedAbilitySlot"` // 1-indexed (1, 2, 3, or 4)
	Name                string `json:"name"`
	SourceWarframe      string `json:"sourceWarframe,omitempty"`
}

type ShardEntry struct {
	Color     string `json:"color"`
	Tauforged bool   `json:"tauforged"`
	Stat      string `json:"stat"`
}

type BuildDetail struct {
	BuildSummary
	Slots        []SlotEntry     `json:"slots"`
	Arcanes      []ArcaneEntry   `json:"arcanes,omitempty"`
	Helminth     []HelminthEntry `json:"helminth,omitempty"`
	Shards       []ShardEntry    `json:"shards,omitempty"`
	GuideSummary string          `json:"guideSummary,omitempty"`
	GuideExcerpt string          `json:"guideExcerpt,omitempty"`
}

// OwnershipItem reports whether the player owns a Mod or Arcane from a build,
// plus live Warframe Market pricing if it is missing.
type OwnershipItem struct {
	Kind                 string   `json:"kind"` // "mod" or "arcane"
	Slot                 string   `json:"slot,omitempty"`
	Name                 string   `json:"name"`
	NameZh               string   `json:"nameZh,omitempty"`
	RequiredRank         int      `json:"requiredRank"`
	Status               string   `json:"status"` // "owned_maxed", "owned_underleveled", "missing"
	OwnedMaxRank         *int     `json:"ownedMaxRank,omitempty"`
	Tradable             bool     `json:"tradable"`
	MarketSlug           string   `json:"marketSlug,omitempty"`
	Rank0LowestSell      *int     `json:"rank0LowestSell,omitempty"`
	MaxRankLowestSell    *int     `json:"maxRankLowestSell,omitempty"`
	IngameLowestSell     *int     `json:"ingameLowestSell,omitempty"`
	IngameTop5MedianSell *float64 `json:"ingameTop5MedianSell,omitempty"`
	Note                 string   `json:"note,omitempty"`
}

type InventoryAudit struct {
	Available                       bool            `json:"available"`
	Note                            string          `json:"note,omitempty"`
	OwnedMaxedCount                 int             `json:"ownedMaxedCount"`
	OwnedUnderleveledCount          int             `json:"ownedUnderleveledCount"`
	MissingCount                    int             `json:"missingCount"`
	MissingItems                    []OwnershipItem `json:"missingItems,omitempty"`
	UnderleveledItems               []OwnershipItem `json:"underleveledItems,omitempty"`
	OwnedItems                      []OwnershipItem `json:"ownedItems,omitempty"`
	EstimatedMissingRank0Platinum   int             `json:"estimatedMissingRank0Platinum"`
	EstimatedMissingMaxRankPlatinum int             `json:"estimatedMissingMaxRankPlatinum"`
	UntradeableMissing              []string        `json:"untradeableMissing,omitempty"`
}

// ─── Public methods ──────────────────────────────────────────────────────────

// SearchBuilds searches public builds on Arsenyx. If itemUniqueName is set, it
// tries an exact item-uniqueName lookup first and falls back to text query q.
// sortBy supports "popular" (default: likes/views/recency), "trending", or "updated".
func (c *Client) SearchBuilds(ctx context.Context, q, itemUniqueName, sortBy string, limit int) ([]BuildSummary, int, error) {
	if limit <= 0 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}

	apiSort := "updated"
	if strings.EqualFold(sortBy, "trending") {
		apiSort = "trending"
	}

	var builds []apiBuildSummary
	var total int
	var err error
	seenSlug := make(map[string]bool)

	addBuilds := func(list []apiBuildSummary) {
		for _, b := range list {
			if b.Slug == "" || seenSlug[b.Slug] {
				continue
			}
			seenSlug[b.Slug] = true
			builds = append(builds, b)
		}
	}

	fetchLimit := max(limit, 25)
	if itemUniqueName != "" {
		path := fmt.Sprintf("/builds?item=%s&sort=%s&limit=%d", url.QueryEscape(itemUniqueName), url.QueryEscape(apiSort), fetchLimit)
		if resp, e := c.fetchList(ctx, path); e == nil {
			addBuilds(resp.Builds)
			total = resp.Total
		} else {
			err = e
		}
	}
	if len(builds) < 3 && strings.TrimSpace(q) != "" {
		path := fmt.Sprintf("/builds?q=%s&sort=%s&limit=%d", url.QueryEscape(strings.TrimSpace(q)), url.QueryEscape(apiSort), fetchLimit)
		if resp, e := c.fetchList(ctx, path); e == nil {
			addBuilds(resp.Builds)
			if resp.Total > total {
				total = resp.Total
			}
			err = nil
		} else if len(builds) == 0 {
			err = e
		}
	}
	if err != nil {
		return nil, 0, err
	}

	out := make([]BuildSummary, 0, len(builds))
	for _, b := range builds {
		out = append(out, toSummary(b))
	}

	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "updated":
		sort.SliceStable(out, func(i, j int) bool {
			return out[i].UpdatedAt > out[j].UpdatedAt
		})
	case "trending":
		// Keep Arsenyx trending order
	default:
		// "popular": prefer likes + bookmarks, then views, then recency
		sort.SliceStable(out, func(i, j int) bool {
			si := out[i].Likes*3 + out[i].Bookmarks*2
			sj := out[j].Likes*3 + out[j].Bookmarks*2
			if si != sj {
				return si > sj
			}
			if out[i].Views != out[j].Views {
				return out[i].Views > out[j].Views
			}
			return out[i].UpdatedAt > out[j].UpdatedAt
		})
	}

	if len(out) > limit {
		out = out[:limit]
	}
	return out, total, nil
}

// GetBuild fetches and normalizes one full build from Arsenyx by slug.
func (c *Client) GetBuild(ctx context.Context, slug string) (*BuildDetail, error) {
	slug = strings.TrimSpace(slug)
	slug = strings.TrimPrefix(slug, "https://arsenyx.com/builds/")
	slug = strings.TrimPrefix(slug, "https://www.arsenyx.com/builds/")
	slug = strings.Trim(slug, "/")
	if slug == "" {
		return nil, fmt.Errorf("arsenyx: build slug is required")
	}

	path := "/builds/" + url.PathEscape(slug)
	body, err := c.getCached(ctx, path)
	if err != nil {
		return nil, err
	}
	var raw apiBuildDetail
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("arsenyx: decoding build %s: %w", slug, err)
	}

	detail := &BuildDetail{
		BuildSummary: toSummary(raw.apiBuildSummary),
	}

	// Deterministic slot ordering: aura -> exilus -> normal-0..7 -> others
	slotKeys := make([]string, 0, len(raw.BuildData.Slots))
	for k := range raw.BuildData.Slots {
		slotKeys = append(slotKeys, k)
	}
	sort.Slice(slotKeys, func(i, j int) bool {
		return slotOrder(slotKeys[i]) < slotOrder(slotKeys[j])
	})
	for _, k := range slotKeys {
		s := raw.BuildData.Slots[k]
		if s == nil || s.Mod == nil || s.Mod.Name == "" {
			continue
		}
		detail.Slots = append(detail.Slots, SlotEntry{
			Slot:       k,
			Name:       s.Mod.Name,
			UniqueName: s.Mod.UniqueName,
			Rank:       s.Rank,
			MaxRank:    s.Mod.FusionLimit,
			Polarity:   s.Mod.Polarity,
			Tradable:   s.Mod.Tradable,
		})
	}

	for _, a := range raw.BuildData.Arcanes {
		if a == nil || a.Arcane == nil || a.Arcane.Name == "" {
			continue
		}
		detail.Arcanes = append(detail.Arcanes, ArcaneEntry{
			Name:       a.Arcane.Name,
			UniqueName: a.Arcane.UniqueName,
			Rank:       a.Rank,
			Tradable:   a.Arcane.Tradable,
		})
	}

	if len(raw.BuildData.Helminth) > 0 {
		hKeys := make([]string, 0, len(raw.BuildData.Helminth))
		for k := range raw.BuildData.Helminth {
			hKeys = append(hKeys, k)
		}
		sort.Strings(hKeys)
		for _, k := range hKeys {
			h := raw.BuildData.Helminth[k]
			if h == nil || h.Name == "" {
				continue
			}
			slotNum := 0
			if idx, err := strconv.Atoi(k); err == nil {
				slotNum = idx + 1 // Arsenyx stores 0-indexed ability slot -> 1..4
			}
			detail.Helminth = append(detail.Helminth, HelminthEntry{
				ReplacedAbilitySlot: slotNum,
				Name:                h.Name,
				SourceWarframe:      h.Source,
			})
		}
	}

	for _, sh := range raw.BuildData.Shards {
		if sh == nil || sh.Stat == "" {
			continue
		}
		detail.Shards = append(detail.Shards, ShardEntry{
			Color:     sh.Color,
			Tauforged: sh.Tauforged,
			Stat:      sh.Stat,
		})
	}

	if raw.Guide != nil {
		detail.GuideSummary = strings.TrimSpace(raw.Guide.Summary)
		desc := strings.TrimSpace(raw.Guide.Description)
		if len(desc) > 1500 {
			desc = desc[:1500] + "... (truncated; open Arsenyx URL for full guide)"
		}
		detail.GuideExcerpt = desc
	}

	return detail, nil
}

// AuditBuild checks every Mod and Arcane in detail against the player's local
// AlecaFrame inventory cache, and when priceMissing is true looks up live
// Warframe Market PC in-game prices for every missing item.
func AuditBuild(
	ctx context.Context,
	detail *BuildDetail,
	names *itemnames.Client,
	mods *moddata.Client,
	mkt *market.Client,
	priceMissing bool,
) *InventoryAudit {
	inv, err := localinventory.Load()
	if err != nil {
		return &InventoryAudit{
			Available: false,
			Note:      "Local AlecaFrame cache unavailable (" + err.Error() + "); showing build without inventory check.",
		}
	}

	// Build highest-owned-rank maps keyed by BOTH exact ItemType (uniqueName)
	// and lowercased display name (handles legacy/reworked duplicate paths).
	ownedByType := make(map[string]int, len(inv.Upgrades)+len(inv.RawUpgrades))
	ownedByName := make(map[string]int, len(inv.Upgrades)+len(inv.RawUpgrades))

	record := func(itemType string, rank int) {
		if cur, ok := ownedByType[itemType]; !ok || rank > cur {
			ownedByType[itemType] = rank
		}
		if m, ok := mods.Lookup(ctx, itemType); ok && m.Name != "" {
			k := strings.ToLower(m.Name)
			if cur, ok := ownedByName[k]; !ok || rank > cur {
				ownedByName[k] = rank
			}
		} else {
			if nm := names.Lookup(ctx, itemType); nm != "" && nm != itemType {
				k := strings.ToLower(nm)
				if cur, ok := ownedByName[k]; !ok || rank > cur {
					ownedByName[k] = rank
				}
			}
		}
	}

	for _, r := range inv.RawUpgrades {
		record(r.ItemType, 0)
	}
	for _, u := range inv.Upgrades {
		record(u.ItemType, u.Rank())
	}

	lookupOwned := func(uniqueName, displayName string) (int, bool) {
		if uniqueName != "" {
			if r, ok := ownedByType[uniqueName]; ok {
				return r, true
			}
		}
		if displayName != "" {
			if r, ok := ownedByName[strings.ToLower(displayName)]; ok {
				return r, true
			}
		}
		return 0, false
	}

	audit := &InventoryAudit{Available: true}
	seenMissing := map[string]bool{}

	checkOne := func(kind, slot, name, uniqueName string, reqRank int, tradable bool) {
		item := OwnershipItem{
			Kind:         kind,
			Slot:         slot,
			Name:         name,
			RequiredRank: reqRank,
			Tradable:     tradable,
		}
		if ownedRank, ok := lookupOwned(uniqueName, name); ok {
			r := ownedRank
			item.OwnedMaxRank = &r
			if ownedRank >= reqRank {
				item.Status = "owned_maxed"
				audit.OwnedMaxedCount++
				audit.OwnedItems = append(audit.OwnedItems, item)
			} else {
				item.Status = "owned_underleveled"
				audit.OwnedUnderleveledCount++
				if kind == "arcane" && tradable && priceMissing && mkt != nil {
					enrichMarketPrice(ctx, mkt, &item)
					item.Note = "Owned at lower rank; leveling an Arcane requires extra R0 copies (or buying R5 directly)"
				}
				audit.UnderleveledItems = append(audit.UnderleveledItems, item)
			}
			return
		}

		item.Status = "missing"
		audit.MissingCount++
		if priceMissing && mkt != nil && !seenMissing[strings.ToLower(name)] {
			seenMissing[strings.ToLower(name)] = true
			if enrichMarketPrice(ctx, mkt, &item) {
				// Warframe Market has an exact listing — override any stale
				// tradable=false metadata from Arsenyx (e.g. some Baro Primed mods).
				item.Tradable = true
				if item.Rank0LowestSell != nil {
					audit.EstimatedMissingRank0Platinum += *item.Rank0LowestSell
				} else if item.IngameLowestSell != nil {
					audit.EstimatedMissingRank0Platinum += *item.IngameLowestSell
				}
				if item.MaxRankLowestSell != nil {
					audit.EstimatedMissingMaxRankPlatinum += *item.MaxRankLowestSell
				} else if item.IngameLowestSell != nil {
					audit.EstimatedMissingMaxRankPlatinum += *item.IngameLowestSell
				}
			} else if !tradable {
				item.Note = "Not tradeable on Warframe Market (quest/login/syndicate reward)"
				audit.UntradeableMissing = append(audit.UntradeableMissing, name)
			}
		} else if !tradable {
			item.Note = "Not tradeable on Warframe Market (quest/login/syndicate reward)"
			audit.UntradeableMissing = append(audit.UntradeableMissing, name)
		}
		audit.MissingItems = append(audit.MissingItems, item)
	}

	for _, s := range detail.Slots {
		checkOne("mod", s.Slot, s.Name, s.UniqueName, s.Rank, s.Tradable)
	}
	for _, a := range detail.Arcanes {
		checkOne("arcane", "arcane", a.Name, a.UniqueName, a.Rank, a.Tradable)
	}

	return audit
}

func enrichMarketPrice(ctx context.Context, mkt *market.Client, item *OwnershipItem) bool {
	matches, err := mkt.SearchItem(ctx, item.Name)
	if err != nil || len(matches) == 0 {
		if item.Tradable {
			item.Note = "Not found on Warframe Market"
		}
		return false
	}
	var chosen *market.Item
	for i := range matches {
		if strings.EqualFold(matches[i].Name("en"), item.Name) {
			chosen = &matches[i]
			break
		}
	}
	if chosen == nil {
		if !item.Tradable {
			return false
		}
		chosen = &matches[0]
	}
	item.NameZh = chosen.Name("zh-hans")
	item.MarketSlug = chosen.Slug

	orders, err := mkt.GetOrders(ctx, chosen.Slug)
	if err != nil {
		item.Note = "Market order lookup failed: " + err.Error()
		return true
	}
	ps := market.SummarizeOrders(orders, chosen.MaxRank)
	item.IngameLowestSell = ps.IngameLowestSell
	item.IngameTop5MedianSell = ps.IngameTop5MedianSell
	item.Rank0LowestSell = ps.Rank0LowestSell
	item.MaxRankLowestSell = ps.MaxRankLowestSell
	return true
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

func toSummary(b apiBuildSummary) BuildSummary {
	author := ""
	if b.User != nil {
		author = b.User.DisplayUsername
		if author == "" {
			author = b.User.Username
		}
	}
	return BuildSummary{
		Slug:           b.Slug,
		URL:            webBaseURL + b.Slug,
		Name:           b.Name,
		ItemName:       b.Item.Name,
		ItemUniqueName: b.Item.UniqueName,
		Category:       b.Item.Category,
		Author:         author,
		Likes:          b.LikeCount,
		Bookmarks:      b.BookmarkCount,
		Views:          b.ViewCount,
		FormaCount:     b.FormaCount,
		HasShards:      b.HasShards,
		HasGuide:       b.HasGuide,
		UpdatedAt:      b.UpdatedAt,
	}
}

func slotOrder(slot string) int {
	switch {
	case strings.HasPrefix(slot, "aura"), strings.HasPrefix(slot, "stance"):
		return 0
	case slot == "exilus":
		return 1
	case strings.HasPrefix(slot, "normal-"):
		if n, err := strconv.Atoi(strings.TrimPrefix(slot, "normal-")); err == nil {
			return 10 + n
		}
		return 20
	default:
		return 50
	}
}

func (c *Client) fetchList(ctx context.Context, path string) (apiListResp, error) {
	body, err := c.getCached(ctx, path)
	if err != nil {
		return apiListResp{}, err
	}
	var resp apiListResp
	if err := json.Unmarshal(body, &resp); err != nil {
		return apiListResp{}, fmt.Errorf("arsenyx: decoding build list: %w", err)
	}
	return resp, nil
}

func (c *Client) getCached(ctx context.Context, path string) ([]byte, error) {
	c.mu.Lock()
	if e, ok := c.cache[path]; ok && time.Now().Before(e.expiresAt) {
		c.mu.Unlock()
		return e.data, nil
	}
	c.mu.Unlock()

	reqURL := apiBaseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "warframe-mcp/1.2")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("arsenyx: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("arsenyx: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("arsenyx: %s returned %d", reqURL, resp.StatusCode)
	}

	if c.ttl > 0 {
		c.mu.Lock()
		c.cache[path] = cacheEntry{data: body, expiresAt: time.Now().Add(c.ttl)}
		c.mu.Unlock()
	}
	return body, nil
}
