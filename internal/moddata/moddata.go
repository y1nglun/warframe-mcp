// Package moddata provides mod stat lookups over WFCD's warframe-items
// Mods.json (https://github.com/WFCD/warframe-items), a community mirror of
// Public Export mod data. The dataset is ~7MB; it is fetched once, indexed by
// uniqueName, and only ever exposed as per-mod lookups — never returned raw.
package moddata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const modsURL = "https://raw.githubusercontent.com/WFCD/warframe-items/master/data/json/Mods.json"

// Mod is the subset of a WFCD mod record useful for build analysis.
type Mod struct {
	UniqueName  string `json:"uniqueName"`
	Name        string `json:"name"`
	Polarity    string `json:"polarity"`
	BaseDrain   int    `json:"baseDrain"`
	FusionLimit int    `json:"fusionLimit"` // max rank
	Rarity      string `json:"rarity"`
	CompatName  string `json:"compatName"` // what it fits: WARFRAME, RIFLE, etc.
	Type        string `json:"type"`
	IsAugment   bool   `json:"isAugment"`
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu        sync.Mutex
	loading   sync.Mutex // serializes fetches so concurrent callers don't all download
	byName    map[string]Mod
	fetchedAt time.Time
}

// NewClient creates a mod-data client. ttlSeconds controls re-fetch cadence;
// mod stats only change with game updates, so a day is reasonable.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 60 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// Lookup returns the mod for a uniqueName, or ok=false if not found. On load
// failure it returns ok=false so callers can degrade gracefully.
func (c *Client) Lookup(ctx context.Context, uniqueName string) (Mod, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return Mod{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.byName[uniqueName]
	return m, ok
}

func (c *Client) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.byName != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	// Serialize the expensive fetch; the first caller loads, the rest wait and
	// then see the populated cache instead of each downloading independently.
	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.byName != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	mods, err := c.fetch(ctx)
	if err != nil {
		return err
	}
	byName := make(map[string]Mod, len(mods))
	for _, m := range mods {
		if m.UniqueName != "" {
			byName[m.UniqueName] = m
		}
	}

	c.mu.Lock()
	c.byName = byName
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return nil
}

func (c *Client) fetch(ctx context.Context) ([]Mod, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modsURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("moddata: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("moddata: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("moddata: %s returned %d", modsURL, resp.StatusCode)
	}

	var mods []Mod
	if err := json.Unmarshal(body, &mods); err != nil {
		return nil, fmt.Errorf("moddata: decoding Mods.json: %w", err)
	}
	return mods, nil
}
