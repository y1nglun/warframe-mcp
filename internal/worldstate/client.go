// Package worldstate wraps the community WarframeStat.us API
// (https://docs.warframestat.us/) for live worldstate data.
package worldstate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// VoidTraderItem is one item in Baro Ki'Teer's inventory.
type VoidTraderItem struct {
	Item    string `json:"item"`
	Ducats  int    `json:"ducats"`
	Credits int    `json:"credits"`
}

// VoidTraderSchedule is a future arrival's featured item, when known.
type VoidTraderSchedule struct {
	Expiry string `json:"expiry"`
	Item   string `json:"item"`
}

type VoidTrader struct {
	Activation string               `json:"activation"`
	Expiry     string               `json:"expiry"`
	Character  string               `json:"character"`
	Location   string               `json:"location"`
	Inventory  []VoidTraderItem     `json:"inventory"`
	Schedule   []VoidTraderSchedule `json:"schedule"`
}

// Simaris is the current Sanctuary synthesis target — a global rotation,
// not player-specific.
type Simaris struct {
	Target         string `json:"target"`
	IsTargetActive bool   `json:"isTargetActive"`
}

const baseURL = "https://api.warframestat.us"

// worldstateFields are the top-level keys pulled out of the full per-platform
// worldstate payload for the get_worldstate tool.
var worldstateFields = []string{
	"cetusCycle",
	"earthCycle",
	"vallisCycle",
	"cambionCycle",
	"zarimanCycle",
	"duviriCycle",
	"alerts",
	"invasions",
	"fissures",
	"sortie",
	"nightwave",
	"archonHunt",
	"arbitration",
	"voidTrader",
}

type Client struct {
	platform   string
	ttl        time.Duration
	httpClient *http.Client

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	data      []byte
	expiresAt time.Time
}

// NewClient creates a worldstate client for the given platform (e.g. "pc",
// "ps4", "xb1", "switch"). ttlSeconds <= 0 disables caching.
func NewClient(platform string, ttlSeconds int) *Client {
	if platform == "" {
		platform = "pc"
	}
	return &Client{
		platform:   platform,
		ttl:        time.Duration(ttlSeconds) * time.Second,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		cache:      make(map[string]cacheEntry),
	}
}

// GetWorldstate returns cycles, alerts, invasions, and fissures for the
// configured platform as a JSON object.
func (c *Client) GetWorldstate(ctx context.Context) (map[string]json.RawMessage, error) {
	body, err := c.fetch(ctx, "")
	if err != nil {
		return nil, err
	}

	var full map[string]json.RawMessage
	if err := json.Unmarshal(body, &full); err != nil {
		return nil, fmt.Errorf("worldstate: decoding response: %w", err)
	}

	filtered := make(map[string]json.RawMessage, len(worldstateFields))
	for _, field := range worldstateFields {
		if v, ok := full[field]; ok {
			filtered[field] = v
		}
	}
	return filtered, nil
}

// GetVoidTrader returns Baro Ki'Teer's current/upcoming visit: location,
// arrival window, and inventory with ducat/credit prices (inventory is empty
// outside his active window).
func (c *Client) GetVoidTrader(ctx context.Context) (*VoidTrader, error) {
	body, err := c.fetch(ctx, "voidTrader")
	if err != nil {
		return nil, err
	}
	var vt VoidTrader
	if err := json.Unmarshal(body, &vt); err != nil {
		return nil, fmt.Errorf("worldstate: decoding void trader: %w", err)
	}
	return &vt, nil
}

// GetSimaris returns the current Sanctuary synthesis target.
func (c *Client) GetSimaris(ctx context.Context) (*Simaris, error) {
	body, err := c.fetch(ctx, "simaris")
	if err != nil {
		return nil, err
	}
	var s Simaris
	if err := json.Unmarshal(body, &s); err != nil {
		return nil, fmt.Errorf("worldstate: decoding simaris target: %w", err)
	}
	return &s, nil
}

// Active reports whether Baro is currently at his relay, based on the
// activation/expiry window (the API doesn't return a boolean flag for this).
func (vt *VoidTrader) Active() bool {
	activation, err1 := time.Parse(time.RFC3339, vt.Activation)
	expiry, err2 := time.Parse(time.RFC3339, vt.Expiry)
	if err1 != nil || err2 != nil {
		return false
	}
	now := time.Now().UTC()
	return now.After(activation) && now.Before(expiry)
}

func (c *Client) fetch(ctx context.Context, path string) ([]byte, error) {
	cacheKey := c.platform + "/" + path

	c.mu.Lock()
	if entry, ok := c.cache[cacheKey]; ok && time.Now().Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.data, nil
	}
	c.mu.Unlock()

	reqURL := fmt.Sprintf("%s/%s/%s", baseURL, c.platform, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("worldstate: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("worldstate: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("worldstate: %s returned %d: %s", reqURL, resp.StatusCode, string(body))
	}

	if c.ttl > 0 {
		c.mu.Lock()
		c.cache[cacheKey] = cacheEntry{data: body, expiresAt: time.Now().Add(c.ttl)}
		c.mu.Unlock()
	}
	return body, nil
}
