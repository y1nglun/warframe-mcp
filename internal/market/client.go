// Package market wraps the Warframe Market v2 API (https://api.warframe.market/v2/).
// Endpoints and field names were confirmed against live responses: GET /items,
// GET /items/{slug}, and GET /orders/item/{slug} (not /items/{slug}/orders).
package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
		httpClient: &http.Client{Timeout: 15 * time.Second},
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
	I18n    map[string]i18nEntry `json:"i18n"`
}

func (it Item) Name(lang string) string {
	if e, ok := it.I18n[lang]; ok {
		return e.Name
	}
	if e, ok := it.I18n["en"]; ok {
		return e.Name
	}
	return it.Slug
}

type itemsEnvelope struct {
	Data []Item `json:"data"`
}

// SearchItem finds items whose English name contains query (case-insensitive)
// using the cached full item list.
func (c *Client) SearchItem(ctx context.Context, query string) ([]Item, error) {
	body, err := c.getCached(ctx, "/items", "/items")
	if err != nil {
		return nil, err
	}
	var env itemsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("market: decoding items: %w", err)
	}

	q := strings.ToLower(query)
	var matches []Item
	for _, it := range env.Data {
		if strings.Contains(strings.ToLower(it.Name("en")), q) {
			matches = append(matches, it)
		}
	}

	// Rank so the best match is first: exact name, then prefix, then the rest
	// (each group by ascending name length so the shortest/closest wins).
	rank := func(it Item) int {
		name := strings.ToLower(it.Name("en"))
		switch {
		case name == q:
			return 0
		case strings.HasPrefix(name, q):
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		ri, rj := rank(matches[i]), rank(matches[j])
		if ri != rj {
			return ri < rj
		}
		return len(matches[i].Name("en")) < len(matches[j].Name("en"))
	})
	return matches, nil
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
	body, err := c.getCached(ctx, path, path)
	if err != nil {
		return nil, err
	}
	var env ordersEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("market: decoding orders for %s: %w", slug, err)
	}
	return env.Data, nil
}

func (c *Client) getCached(ctx context.Context, cacheKey, path string) ([]byte, error) {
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
