// Package riven decodes owned Riven mods into real stat percentages.
//
// Riven stats are stored as obfuscated packed integers, not plain
// percentages. This package ports the exact decode formula (and per-tag base
// value table) from calamity-inc/warframe-riven-info's RivenParser.js — a
// community-maintained, verified reverse-engineering of DE's algorithm, the
// same math used by browse.wf's riven calculator. See decode.go for the
// ported formula itself.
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

const parserURL = "https://raw.githubusercontent.com/calamity-inc/warframe-riven-info/senpai/RivenParser.js"

// TagInfo is one possible stat roll for a riven type.
type TagInfo struct {
	Tag    string  `json:"tag"`
	Value  float64 `json:"value"`
	Prefix string  `json:"prefix"`
	Suffix string  `json:"suffix"`
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu      sync.Mutex
	loading sync.Mutex // serializes fetches so concurrent callers don't all download
	// tagsByRivenType maps e.g. "PlayerMeleeWeaponRandomModRare" -> its
	// possible stat rolls, keyed further by Tag for lookup.
	tagsByRivenType map[string]map[string]TagInfo
	fetchedAt       time.Time
}

// NewClient creates a riven tag-table client. ttlSeconds controls re-fetch
// cadence; the table only changes when DE reworks riven stat pools.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		ttl:        time.Duration(ttlSeconds) * time.Second,
	}
}

// TagValue returns the base (pre-attenuation) value for a stat tag within a
// riven type, e.g. rivenType="PlayerMeleeWeaponRandomModRare", tag="WeaponToxinDamageMod".
func (c *Client) TagValue(ctx context.Context, rivenType, tag string) (TagInfo, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return TagInfo{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tags, ok := c.tagsByRivenType[rivenType]
	if !ok {
		return TagInfo{}, false
	}
	info, ok := tags[tag]
	return info, ok
}

// KnownRivenTypes returns every riven type in the loaded table (mostly for
// diagnostics/testing).
func (c *Client) KnownRivenTypes(ctx context.Context) ([]string, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.tagsByRivenType))
	for k := range c.tagsByRivenType {
		out = append(out, k)
	}
	return out, nil
}

func (c *Client) ensureLoaded(ctx context.Context) error {
	c.mu.Lock()
	fresh := c.tagsByRivenType != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.tagsByRivenType != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	raw, err := c.fetchRivenTagsJSON(ctx)
	if err != nil {
		return err
	}

	var byType map[string][]TagInfo
	if err := json.Unmarshal(raw, &byType); err != nil {
		return fmt.Errorf("riven: decoding riven_tags table: %w", err)
	}

	indexed := make(map[string]map[string]TagInfo, len(byType))
	for rivenType, tags := range byType {
		m := make(map[string]TagInfo, len(tags))
		for _, t := range tags {
			m[t.Tag] = t
		}
		indexed[rivenType] = m
	}

	c.mu.Lock()
	c.tagsByRivenType = indexed
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return nil
}

// fetchRivenTagsJSON downloads RivenParser.js and extracts the embedded
// "const riven_tags = { ... };" object as a JSON byte slice. The object is
// valid JSON as written (quoted keys, no trailing commas) — only the JS
// variable declaration around it needs stripping. If calamity-inc
// reformats the file, this extraction breaks and needs updating.
func (c *Client) fetchRivenTagsJSON(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parserURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("riven: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("riven: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("riven: %s returned %d", parserURL, resp.StatusCode)
	}
	content := string(body)

	const marker = "const riven_tags = "
	start := strings.Index(content, marker)
	if start < 0 {
		return nil, fmt.Errorf("riven: could not find %q marker in RivenParser.js — the file format may have changed", marker)
	}
	start += len(marker)

	const endMarker = "function rivenIntToFloat"
	end := strings.Index(content[start:], endMarker)
	if end < 0 {
		return nil, fmt.Errorf("riven: could not find end marker after riven_tags in RivenParser.js — the file format may have changed")
	}

	blob := strings.TrimSpace(content[start : start+end])
	blob = strings.TrimSuffix(blob, ";")
	return []byte(blob), nil
}
