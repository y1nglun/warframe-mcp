// Package itemnames translates internal DE item identifiers (e.g.
// "/Lotus/Powersuits/Volt/Volt") into human-readable display names ("Volt")
// and encyclopedia metadata (description, vaulted status, mastery requirement,
// build costs, crafting components, and drop hints) using WFCD's warframe-items
// dataset (https://github.com/WFCD/warframe-items).
package itemnames

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const baseURL = "https://raw.githubusercontent.com/WFCD/warframe-items/master/data/json/"

// categories covers every equipment type localinventory.Inventory exposes plus
// resources for encyclopedia lookups.
var categories = []string{
	"Warframes.json",
	"Primary.json",
	"Secondary.json",
	"Melee.json",
	"Sentinels.json",
	"SentinelWeapons.json",
	"Archwing.json",
	"Arch-Gun.json",
	"Arch-Melee.json",
	"Arcanes.json",
	"Resources.json",
	"Misc.json", // includes Operator Amp parts
}

type DropHint struct {
	Location string  `json:"location"`
	Chance   float64 `json:"chance,omitempty"`
	Rarity   string  `json:"rarity,omitempty"`
	Type     string  `json:"type,omitempty"`
}

type itemRecord struct {
	UniqueName       string      `json:"uniqueName"`
	Name             string      `json:"name"`
	Description      string      `json:"description,omitempty"`
	Type             string      `json:"type,omitempty"`
	Category         string      `json:"category,omitempty"`
	Masterable       bool        `json:"masterable"`
	MasteryReq       int         `json:"masteryReq,omitempty"`
	Vaulted          *bool       `json:"vaulted,omitempty"`
	BuildPrice       int         `json:"buildPrice,omitempty"`
	BuildTime        int         `json:"buildTime,omitempty"`
	WikiaUrl         string      `json:"wikiaUrl,omitempty"`
	OmegaAttenuation float64     `json:"omegaAttenuation,omitempty"` // weapon riven disposition, ~0.5-1.55
	Components       []Component `json:"components,omitempty"`
	Drops            []DropHint  `json:"drops,omitempty"`
}

// Component is one crafting requirement for an item (may itself be a
// Blueprint component, in which case UniqueName points at a recipe path
// rather than a raw resource).
type Component struct {
	UniqueName string     `json:"uniqueName"`
	Name       string     `json:"name"`
	ItemCount  int        `json:"itemCount"`
	Drops      []DropHint `json:"drops,omitempty"`
}

// ItemInfo is the structured encyclopedia view returned by LookupInfo.
type ItemInfo struct {
	UniqueName       string      `json:"uniqueName"`
	Name             string      `json:"name"`
	Category         string      `json:"category,omitempty"`
	Type             string      `json:"type,omitempty"`
	Description      string      `json:"description,omitempty"`
	Masterable       bool        `json:"masterable"`
	MasteryReq       int         `json:"masteryReq,omitempty"`
	Vaulted          *bool       `json:"vaulted,omitempty"`
	RivenDisposition float64     `json:"rivenDisposition,omitempty"`
	BuildPrice       int         `json:"buildPrice,omitempty"`
	BuildTimeSeconds int         `json:"buildTimeSeconds,omitempty"`
	WikiURL          string      `json:"wikiUrl,omitempty"`
	Components       []Component `json:"components,omitempty"`
	Drops            []DropHint  `json:"drops,omitempty"`
}

// MasterableItem is a piece of gear that grants mastery rank when leveled.
type MasterableItem struct {
	UniqueName string `json:"uniqueName"`
	Name       string `json:"name"`
	Category   string `json:"category"`
	MasteryReq int    `json:"masteryReq"`
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu           sync.Mutex
	loading      sync.Mutex // serializes fetches so concurrent callers don't all download
	names        map[string]string
	records      map[string]itemRecord
	masterable   []MasterableItem
	dispositions map[string]float64
	components   map[string][]Component
	fetchedAt    time.Time

	relicMu        sync.Mutex
	relics         map[string]RelicInfo
	relicsFetched  time.Time
}

// NewClient creates an item-name lookup client. ttlSeconds controls how
// often the dataset (~13MB across categories) is re-fetched; pass 0 to only
// ever fetch once per process. The data only changes with game updates.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 60 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// Lookup returns the display name for a uniqueName/ItemType.
func (c *Client) Lookup(ctx context.Context, uniqueName string) string {
	if err := c.ensureLoaded(ctx); err != nil {
		return uniqueName
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if name, ok := c.names[uniqueName]; ok {
		return name
	}
	return uniqueName
}

// Disposition returns a weapon's riven disposition (omegaAttenuation,
// typically ~0.5-1.55).
func (c *Client) Disposition(ctx context.Context, weaponUniqueName string) (float64, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.dispositions[weaponUniqueName]
	return d, ok
}

// Components returns the crafting requirements for an item.
func (c *Client) Components(ctx context.Context, uniqueName string) ([]Component, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	comps, ok := c.components[uniqueName]
	return comps, ok
}

// FindByName resolves a display-name query (exact match preferred, falling
// back to the shortest containing name for determinism) to its uniqueName.
func (c *Client) FindByName(ctx context.Context, query string) (string, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return "", false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	bestUniqueName, bestName := "", ""
	found := false
	for uniqueName, name := range c.names {
		lower := strings.ToLower(name)
		if lower == q {
			return uniqueName, true
		}
		if strings.Contains(lower, q) && (!found || len(name) < len(bestName)) {
			bestUniqueName, bestName, found = uniqueName, name, true
		}
	}
	return bestUniqueName, found
}

// LookupInfo returns full encyclopedia metadata for an item matching query
// (or exact uniqueName). Component drops are capped per component to keep
// responses compact.
func (c *Client) LookupInfo(ctx context.Context, query string) (*ItemInfo, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, false
	}

	c.mu.Lock()
	rec, ok := c.records[query]
	c.mu.Unlock()

	if !ok {
		uid, found := c.FindByName(ctx, query)
		if !found {
			return nil, false
		}
		c.mu.Lock()
		rec, ok = c.records[uid]
		c.mu.Unlock()
		if !ok {
			return nil, false
		}
	}

	const maxDropsPerEntry = 10
	comps := make([]Component, 0, len(rec.Components))
	for _, comp := range rec.Components {
		cc := comp
		if len(cc.Drops) > maxDropsPerEntry {
			cc.Drops = cc.Drops[:maxDropsPerEntry]
		}
		comps = append(comps, cc)
	}
	drops := rec.Drops
	if len(drops) > maxDropsPerEntry {
		drops = drops[:maxDropsPerEntry]
	}

	return &ItemInfo{
		UniqueName:       rec.UniqueName,
		Name:             rec.Name,
		Category:         rec.Category,
		Type:             rec.Type,
		Description:      rec.Description,
		Masterable:       rec.Masterable,
		MasteryReq:       rec.MasteryReq,
		Vaulted:          rec.Vaulted,
		RivenDisposition: rec.OmegaAttenuation,
		BuildPrice:       rec.BuildPrice,
		BuildTimeSeconds: rec.BuildTime,
		WikiURL:          rec.WikiaUrl,
		Components:       comps,
		Drops:            drops,
	}, true
}

func (c *Client) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.names != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.names != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	names := make(map[string]string, 20000)
	records := make(map[string]itemRecord, 20000)
	dispositions := make(map[string]float64, 500)
	components := make(map[string][]Component, 500)
	var masterable []MasterableItem
	for _, category := range categories {
		recs, err := c.fetchCategory(ctx, category)
		if err != nil {
			return err
		}
		for _, r := range recs {
			if r.UniqueName == "" || r.Name == "" {
				continue
			}
			names[r.UniqueName] = r.Name
			records[r.UniqueName] = r
			if r.Masterable {
				masterable = append(masterable, MasterableItem{
					UniqueName: r.UniqueName,
					Name:       r.Name,
					Category:   r.Category,
					MasteryReq: r.MasteryReq,
				})
			}
			if r.OmegaAttenuation != 0 {
				dispositions[r.UniqueName] = r.OmegaAttenuation
			}
			if len(r.Components) > 0 {
				components[r.UniqueName] = r.Components
			}
		}
	}

	c.mu.Lock()
	c.names = names
	c.records = records
	c.masterable = masterable
	c.dispositions = dispositions
	c.components = components
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return nil
}

// MasterableItems returns every masterable piece of gear across the loaded
// equipment categories (Warframes, weapons, companions, Archwing gear).
func (c *Client) MasterableItems(ctx context.Context) ([]MasterableItem, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]MasterableItem, len(c.masterable))
	copy(out, c.masterable)
	return out, nil
}

func (c *Client) fetchCategory(ctx context.Context, category string) ([]itemRecord, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+category, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("itemnames: request for %s failed: %w", category, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("itemnames: reading %s: %w", category, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("itemnames: %s returned %d", category, resp.StatusCode)
	}

	var records []itemRecord
	if err := json.Unmarshal(body, &records); err != nil {
		return nil, fmt.Errorf("itemnames: decoding %s: %w", category, err)
	}
	return records, nil
}
