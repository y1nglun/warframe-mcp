package riven

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const weaponsURL = "https://api.warframe.market/v2/riven/weapons"

// weaponRecord is one entry from v2/riven/weapons.
type weaponRecord struct {
	Slug        string  `json:"slug"`
	GameRef     string  `json:"gameRef"` // matches Fingerprint.Compat exactly
	Disposition float64 `json:"disposition"`
	I18n        map[string]struct {
		Name string `json:"name"`
	} `json:"i18n"`
}

type weaponsEnvelope struct {
	Data []weaponRecord `json:"data"`
}

// WeaponsClient resolves a riven-compatible weapon's DE path (gameRef) to
// its Warframe Market slug — needed for auction search, since market doesn't
// use the same slugs as its general item catalog for whole weapons (only
// blueprints/parts are catalogued there). A naive lowercase-underscore
// slugify is NOT reliable (verified: fails for weapons like "Ack & Brunt").
type WeaponsClient struct {
	httpClient *http.Client
	ttl        time.Duration

	mu      sync.Mutex
	loading sync.Mutex
	byRef   map[string]weaponRecord // keyed by gameRef
	loaded  time.Time
}

func NewWeaponsClient(ttlSeconds int) *WeaponsClient {
	return &WeaponsClient{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// Slug returns the Warframe Market weapon_url_name for a weapon's DE path.
func (c *WeaponsClient) Slug(ctx context.Context, gameRef string) (string, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.byRef[gameRef]
	return rec.Slug, ok
}

func (c *WeaponsClient) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.byRef != nil && (c.ttl <= 0 || time.Since(c.loaded) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.byRef != nil && (c.ttl <= 0 || time.Since(c.loaded) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, weaponsURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("riven: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("riven: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("riven: %s returned %d", weaponsURL, resp.StatusCode)
	}

	var env weaponsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("riven: decoding weapons list: %w", err)
	}

	byRef := make(map[string]weaponRecord, len(env.Data))
	for _, w := range env.Data {
		if w.GameRef != "" {
			byRef[w.GameRef] = w
		}
	}

	c.mu.Lock()
	c.byRef = byRef
	c.loaded = time.Now()
	c.mu.Unlock()
	return nil
}
