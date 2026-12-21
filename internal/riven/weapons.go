package riven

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

const weaponsURL = "https://api.warframe.market/v2/riven/weapons"

// WeaponRecord is one entry from v2/riven/weapons.
type WeaponRecord struct {
	Slug        string  `json:"slug"`
	GameRef     string  `json:"gameRef"` // matches Fingerprint.Compat exactly
	Group       string  `json:"group"`
	RivenType   string  `json:"rivenType"`
	Disposition float64 `json:"disposition"`
	I18n        map[string]struct {
		Name string `json:"name"`
	} `json:"i18n"`
}

func (w WeaponRecord) Name(lang string) string {
	if e, ok := w.I18n[lang]; ok && e.Name != "" {
		return e.Name
	}
	if e, ok := w.I18n["en"]; ok && e.Name != "" {
		return e.Name
	}
	return w.Slug
}

type weaponsEnvelope struct {
	Data []WeaponRecord `json:"data"`
}

// WeaponsClient resolves a riven-compatible weapon's DE path (gameRef) or
// Chinese/English display name to its Warframe Market slug.
type WeaponsClient struct {
	httpClient *http.Client
	ttl        time.Duration

	mu      sync.Mutex
	loading sync.Mutex
	byRef   map[string]WeaponRecord // keyed by gameRef
	all     []WeaponRecord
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

// FindByName searches riven-compatible weapons by Chinese (zh-hans), English (en),
// or slug. Exact match is preferred, then prefix, then shortest substring match.
func (c *WeaponsClient) FindByName(ctx context.Context, query string) (WeaponRecord, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return WeaponRecord{}, false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return WeaponRecord{}, false
	}
	qNoSpace := strings.ReplaceAll(q, " ", "")

	c.mu.Lock()
	defer c.mu.Unlock()

	bestRank := 99
	bestLen := 9999
	var best WeaponRecord
	for _, w := range c.all {
		for _, cand := range []string{
			strings.ToLower(w.Name("zh-hans")),
			strings.ToLower(w.Name("en")),
			strings.ToLower(strings.ReplaceAll(w.Slug, "_", " ")),
		} {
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
				best = w
			}
		}
	}
	return best, bestRank < 99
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
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Platform", "pc")
	req.Header.Set("Language", "zh-hans")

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

	byRef := make(map[string]WeaponRecord, len(env.Data))
	for _, w := range env.Data {
		if w.GameRef != "" {
			byRef[w.GameRef] = w
		}
	}

	c.mu.Lock()
	c.byRef = byRef
	c.all = env.Data
	c.loaded = time.Now()
	c.mu.Unlock()
	return nil
}
