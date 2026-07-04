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
}

type itemRecord struct {
	UniqueName string `json:"uniqueName"`
	Name       string `json:"name"`
	Masterable bool   `json:"masterable"`
	MasteryReq int    `json:"masteryReq"`
	Category   string `json:"category"`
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

	mu         sync.Mutex
	loading    sync.Mutex // serializes fetches so concurrent callers don't all download
	names      map[string]string
	masterable []MasterableItem
	fetchedAt  time.Time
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
		}
	}

	c.mu.Lock()
	c.names = names
	c.masterable = masterable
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
