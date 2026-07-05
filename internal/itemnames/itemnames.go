// Package itemnames translates internal DE item identifiers (e.g.
// "/Lotus/Powersuits/Volt/Volt") into human-readable display names ("Volt"),
// using WFCD's warframe-items dataset (https://github.com/WFCD/warframe-items),
// a community-maintained mirror of Public Export item data.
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

// categories covers every equipment type localinventory.Inventory exposes.
// Necramechs are included in Warframes.json alongside regular Warframes.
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
	"Misc.json", // includes Operator Amp parts (no dedicated Amp category file exists)
}

type itemRecord struct {
	UniqueName       string      `json:"uniqueName"`
	Name             string      `json:"name"`
	Masterable       bool        `json:"masterable"`
	MasteryReq       int         `json:"masteryReq"`
	Category         string      `json:"category"`
	OmegaAttenuation float64     `json:"omegaAttenuation"` // weapon riven disposition, ~0.5-1.55
	Components       []Component `json:"components"`
}

// Component is one crafting requirement for an item (may itself be a
// Blueprint component, in which case UniqueName points at a recipe path
// rather than a raw resource).
type Component struct {
	UniqueName string `json:"uniqueName"`
	Name       string `json:"name"`
	ItemCount  int    `json:"itemCount"`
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
	masterable   []MasterableItem
	dispositions map[string]float64
	components   map[string][]Component
	fetchedAt    time.Time
}

// NewClient creates an item-name lookup client. ttlSeconds controls how
// often the dataset (~12MB across categories) is re-fetched; pass 0 to only
// ever fetch once per process. The data only changes with game updates.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 60 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// Lookup returns the display name for a uniqueName/ItemType. If the dataset
// fails to load or the item isn't found (e.g. it's a mod, skin, or other
// category not covered), it falls back to returning uniqueName unchanged.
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
// typically ~0.5-1.55), or ok=false if the weapon isn't in the loaded
// dataset (e.g. a modular weapon with no single canonical entry).
func (c *Client) Disposition(ctx context.Context, weaponUniqueName string) (float64, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.dispositions[weaponUniqueName]
	return d, ok
}

// Components returns the crafting requirements for an item, or ok=false if
// it's not in the loaded dataset or has no components (e.g. resources).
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
// Returns ok=false if nothing matches.
func (c *Client) FindByName(ctx context.Context, query string) (string, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return "", false
	}
	q := strings.ToLower(strings.TrimSpace(query))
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

func (c *Client) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.names != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	// Serialize the expensive multi-category fetch; the first caller loads,
	// the rest wait and then see the populated cache.
	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.names != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	names := make(map[string]string, 20000)
	dispositions := make(map[string]float64, 500)
	components := make(map[string][]Component, 500)
	var masterable []MasterableItem
	for _, category := range categories {
		records, err := c.fetchCategory(ctx, category)
		if err != nil {
			return err
		}
		for _, r := range records {
			if r.UniqueName == "" || r.Name == "" {
				continue
			}
			names[r.UniqueName] = r.Name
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
