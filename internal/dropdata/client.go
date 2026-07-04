// Package dropdata wraps WFCD's warframe-drop-data relics.json
// (https://github.com/WFCD/warframe-drop-data), a community-maintained,
// pre-parsed mirror of Digital Extremes' official Public Export drop tables.
// This avoids implementing Public Export's own LZMA-compressed manifest
// format directly. The dataset is near-static (only changes with game
// hotfixes), so it's fetched once and cached for the configured TTL.
package dropdata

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

const relicsURL = "https://raw.githubusercontent.com/WFCD/warframe-drop-data/main/data/relics.json"

type Reward struct {
	ItemName string  `json:"itemName"`
	Rarity   string  `json:"rarity"`
	Chance   float64 `json:"chance"`
}

type RelicRewardSet struct {
	Tier      string   `json:"tier"`
	RelicName string   `json:"relicName"`
	State     string   `json:"state"` // Intact, Exceptional, Flawless, Radiant
	Rewards   []Reward `json:"rewards"`
}

type relicsFile struct {
	Relics []RelicRewardSet `json:"relics"`
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu        sync.Mutex
	loading   sync.Mutex                  // serializes fetches so concurrent callers don't all download
	byRelic   map[string][]RelicRewardSet // key: "Tier RelicName", e.g. "Neo V7"
	fetchedAt time.Time
}

// NewClient creates a drop-data client. ttlSeconds controls how often the
// ~2MB relics.json is re-fetched; pass 0 to only ever fetch once per process.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// GetRelicRewards returns all refinement states (Intact/Exceptional/Flawless/
// Radiant) for a relic, e.g. tier="Neo", relicName="V7".
func (c *Client) GetRelicRewards(ctx context.Context, tier, relicName string) ([]RelicRewardSet, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, err
	}
	key := relicKey(tier, relicName)
	c.mu.Lock()
	defer c.mu.Unlock()
	sets, ok := c.byRelic[key]
	if !ok {
		return nil, fmt.Errorf("dropdata: no relic found matching %s %s", tier, relicName)
	}
	return sets, nil
}

func relicKey(tier, relicName string) string {
	return strings.ToLower(strings.TrimSpace(tier)) + " " + strings.ToLower(strings.TrimSpace(relicName))
}

func (c *Client) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.byRelic != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	// Serialize the fetch so concurrent callers don't each download relics.json.
	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.byRelic != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relicsURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("dropdata: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("dropdata: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dropdata: %s returned %d", relicsURL, resp.StatusCode)
	}

	var file relicsFile
	if err := json.Unmarshal(body, &file); err != nil {
		return fmt.Errorf("dropdata: decoding relics.json: %w", err)
	}

	byRelic := make(map[string][]RelicRewardSet, len(file.Relics)/4)
	for _, r := range file.Relics {
		key := relicKey(r.Tier, r.RelicName)
		byRelic[key] = append(byRelic[key], r)
	}

	c.mu.Lock()
	c.byRelic = byRelic
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return nil
}
