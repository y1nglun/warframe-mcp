// Package dropdata wraps WFCD's warframe-drop-data
// (https://drops.warframestat.us / https://github.com/WFCD/warframe-drop-data),
// a community-maintained mirror of Digital Extremes' official drop tables.
// Supports both fast per-relic lookup (relics.json) and full encyclopedia drop
// search across missions, bounties, relics, enemies/bosses, sorties, and keys
// (all.json).
package dropdata

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	relicsURL = "https://drops.warframestat.us/data/relics.json"
	allURL    = "https://drops.warframestat.us/data/all.json"
)

type Reward struct {
	ItemName string  `json:"itemName"`
	Rarity   string  `json:"rarity"`
	Chance   float64 `json:"chance"`
	Rotation string  `json:"rotation,omitempty"`
	Stage    string  `json:"stage,omitempty"`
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

type missionNode struct {
	GameMode string          `json:"gameMode"`
	IsEvent  bool            `json:"isEvent"`
	Rewards  json.RawMessage `json:"rewards"`
}

type bountyEntry struct {
	BountyLevel string              `json:"bountyLevel"`
	Rewards     map[string][]Reward `json:"rewards"`
}

type enemyModEntry struct {
	EnemyName          string `json:"enemyName"`
	EnemyModDropChance string `json:"enemyModDropChance"`
	Mods               []struct {
		ModName string  `json:"modName"`
		Rarity  string  `json:"rarity"`
		Chance  float64 `json:"chance"`
	} `json:"mods"`
}

type enemyBlueprintEntry struct {
	EnemyName               string `json:"enemyName"`
	EnemyBlueprintDropChance string `json:"enemyBlueprintDropChance"`
	EnemyItemDropChance     string `json:"enemyItemDropChance"`
	Items                   []struct {
		ItemName string  `json:"itemName"`
		Rarity   string  `json:"rarity"`
		Chance   float64 `json:"chance"`
	} `json:"items"`
}

type keyRewardEntry struct {
	KeyName string          `json:"keyName"`
	Rewards json.RawMessage `json:"rewards"`
}

type transientRewardEntry struct {
	ObjectiveName string   `json:"objectiveName"`
	Rewards       []Reward `json:"rewards"`
}

type allDropsFile struct {
	MissionRewards       map[string]map[string]missionNode `json:"missionRewards"`
	Relics               []RelicRewardSet                  `json:"relics"`
	TransientRewards     []transientRewardEntry            `json:"transientRewards"`
	EnemyModTables       []enemyModEntry                   `json:"enemyModTables"`
	EnemyBlueprintTables []enemyBlueprintEntry             `json:"enemyBlueprintTables"`
	SortieRewards        []Reward                          `json:"sortieRewards"`
	KeyRewards           []keyRewardEntry                  `json:"keyRewards"`
	CetusBountyRewards   []bountyEntry                     `json:"cetusBountyRewards"`
	SolarisBountyRewards []bountyEntry                     `json:"solarisBountyRewards"`
	DeimosRewards        []bountyEntry                     `json:"deimosRewards"`
	ZarimanRewards       []bountyEntry                     `json:"zarimanRewards"`
	EntratiLabRewards    []bountyEntry                     `json:"entratiLabRewards"`
	HexRewards           []bountyEntry                     `json:"hexRewards"`
}

// DropSource is a single normalized drop location for an item.
type DropSource struct {
	ItemName string  `json:"itemName"`
	Source   string  `json:"source"`   // Mission, Relic, Bounty, Enemy, Sortie, Key, Activity
	Location string  `json:"location"` // e.g. "Mercury / Apollodorus (Survival) - Rot C"
	Rarity   string  `json:"rarity,omitempty"`
	Chance   float64 `json:"chance"` // percentage, e.g. 11.06
	Note     string  `json:"note,omitempty"`
}

type Client struct {
	httpClient *http.Client
	ttl        time.Duration

	mu        sync.Mutex
	loading   sync.Mutex
	byRelic   map[string][]RelicRewardSet
	fetchedAt time.Time

	allMu        sync.Mutex
	allLoading   sync.Mutex
	allDrops     []DropSource
	allFetchedAt time.Time
}

// NewClient creates a drop-data client. ttlSeconds controls how often the
// datasets are re-fetched; pass 0 to only ever fetch once per process.
func NewClient(ttlSeconds int) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 45 * time.Second},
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

// SearchDrops searches every DE drop table (missions, bounties, relics,
// enemies/bosses, sorties, arbitration/activities, keys) for items matching
// query (case-insensitive). Returns up to limit results sorted by highest drop
// chance first (exact item-name matches prioritized).
func (c *Client) SearchDrops(ctx context.Context, query string, limit int) ([]DropSource, int, error) {
	if err := c.ensureAllLoaded(ctx); err != nil {
		return nil, 0, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 60 {
		limit = 60
	}

	c.allMu.Lock()
	sources := c.allDrops
	c.allMu.Unlock()

	var exact, partial []DropSource
	for _, s := range sources {
		lower := strings.ToLower(s.ItemName)
		if lower == q {
			exact = append(exact, s)
		} else if strings.Contains(lower, q) {
			partial = append(partial, s)
		}
	}

	sortDrops := func(list []DropSource) {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Chance != list[j].Chance {
				return list[i].Chance > list[j].Chance
			}
			return list[i].Location < list[j].Location
		})
	}
	sortDrops(exact)
	sortDrops(partial)

	combined := append(exact, partial...)
	total := len(combined)
	if len(combined) > limit {
		combined = combined[:limit]
	}
	return combined, total, nil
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

	c.loading.Lock()
	defer c.loading.Unlock()

	c.mu.Lock()
	fresh = c.byRelic != nil && (c.ttl <= 0 || time.Since(c.fetchedAt) <= c.ttl)
	c.mu.Unlock()
	if fresh {
		return nil
	}

	body, err := c.fetchURL(ctx, relicsURL)
	if err != nil {
		return err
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

func (c *Client) ensureAllLoaded(ctx context.Context) error {
	c.allMu.Lock()
	fresh := c.allDrops != nil && (c.ttl <= 0 || time.Since(c.allFetchedAt) <= c.ttl)
	c.allMu.Unlock()
	if fresh {
		return nil
	}

	c.allLoading.Lock()
	defer c.allLoading.Unlock()

	c.allMu.Lock()
	fresh = c.allDrops != nil && (c.ttl <= 0 || time.Since(c.allFetchedAt) <= c.ttl)
	c.allMu.Unlock()
	if fresh {
		return nil
	}

	body, err := c.fetchURL(ctx, allURL)
	if err != nil {
		return err
	}

	var data allDropsFile
	if err := json.Unmarshal(body, &data); err != nil {
		return fmt.Errorf("dropdata: decoding all.json: %w", err)
	}

	index := buildDropIndex(&data)

	c.allMu.Lock()
	c.allDrops = index
	c.allFetchedAt = time.Now()
	c.allMu.Unlock()
	return nil
}

func buildDropIndex(d *allDropsFile) []DropSource {
	out := make([]DropSource, 0, 25000)

	// 1. Mission rewards
	for planet, nodes := range d.MissionRewards {
		for nodeName, node := range nodes {
			baseLoc := fmt.Sprintf("%s / %s (%s)", planet, nodeName, node.GameMode)
			for _, rw := range parseFlexibleRewards(node.Rewards) {
				loc := baseLoc
				if rw.Rotation != "" {
					loc += " - Rot " + rw.Rotation
				}
				out = append(out, DropSource{
					ItemName: rw.ItemName,
					Source:   "Mission",
					Location: loc,
					Rarity:   rw.Rarity,
					Chance:   rw.Chance,
				})
			}
		}
	}

	// 2. Relics: collapse Intact & Radiant onto a single entry per (relic, item)
	type relicItemKey struct {
		relic string
		item  string
	}
	type relicPair struct {
		rarity  string
		intact  float64
		radiant float64
	}
	relicMap := make(map[relicItemKey]*relicPair, len(d.Relics)*2)
	for _, r := range d.Relics {
		rLabel := fmt.Sprintf("%s %s Relic", r.Tier, r.RelicName)
		state := strings.ToLower(r.State)
		if state != "intact" && state != "radiant" {
			continue
		}
		for _, rw := range r.Rewards {
			k := relicItemKey{relic: rLabel, item: rw.ItemName}
			p, ok := relicMap[k]
			if !ok {
				p = &relicPair{rarity: rw.Rarity}
				relicMap[k] = p
			}
			if state == "intact" {
				p.intact = rw.Chance
			} else {
				p.radiant = rw.Chance
			}
		}
	}
	for k, p := range relicMap {
		best := math.Max(p.intact, p.radiant)
		out = append(out, DropSource{
			ItemName: k.item,
			Source:   "Relic",
			Location: k.relic,
			Rarity:   p.rarity,
			Chance:   best,
			Note:     fmt.Sprintf("Intact %.2f%% / Radiant %.2f%%", p.intact, p.radiant),
		})
	}

	// 3. Open-world & hub bounties
	addBounties := func(hub string, entries []bountyEntry) {
		for _, b := range entries {
			for rot, list := range b.Rewards {
				for _, rw := range list {
					loc := fmt.Sprintf("%s: %s (Rot %s", hub, b.BountyLevel, rot)
					if rw.Stage != "" {
						loc += ", " + rw.Stage
					}
					loc += ")"
					out = append(out, DropSource{
						ItemName: rw.ItemName,
						Source:   "Bounty",
						Location: loc,
						Rarity:   rw.Rarity,
						Chance:   rw.Chance,
					})
				}
			}
		}
	}
	addBounties("Cetus", d.CetusBountyRewards)
	addBounties("Fortuna", d.SolarisBountyRewards)
	addBounties("Deimos", d.DeimosRewards)
	addBounties("Zariman", d.ZarimanRewards)
	addBounties("Entrati Lab", d.EntratiLabRewards)
	addBounties("1999 Hex", d.HexRewards)

	// 4. Enemy Mod & Blueprint tables (report effective chance = tableChance * itemChance / 100)
	for _, em := range d.EnemyModTables {
		baseChance := parseChancePercent(em.EnemyModDropChance)
		for _, m := range em.Mods {
			eff := effectiveChance(baseChance, m.Chance)
			note := ""
			if baseChance > 0 && baseChance < 100 {
				note = fmt.Sprintf("Enemy mod drop %.2f%% × table %.2f%%", baseChance, m.Chance)
			}
			out = append(out, DropSource{
				ItemName: m.ModName,
				Source:   "Enemy",
				Location: em.EnemyName,
				Rarity:   m.Rarity,
				Chance:   eff,
				Note:     note,
			})
		}
	}
	for _, eb := range d.EnemyBlueprintTables {
		baseStr := eb.EnemyBlueprintDropChance
		if baseStr == "" {
			baseStr = eb.EnemyItemDropChance
		}
		baseChance := parseChancePercent(baseStr)
		for _, it := range eb.Items {
			eff := effectiveChance(baseChance, it.Chance)
			note := ""
			if baseChance > 0 && baseChance < 100 {
				note = fmt.Sprintf("Enemy drop %.2f%% × table %.2f%%", baseChance, it.Chance)
			}
			out = append(out, DropSource{
				ItemName: it.ItemName,
				Source:   "Enemy",
				Location: eb.EnemyName,
				Rarity:   it.Rarity,
				Chance:   eff,
				Note:     note,
			})
		}
	}

	// 5. Sortie, Keys, Transient Activities (Arbitrations, Sanctuary Onslaught, etc.)
	for _, rw := range d.SortieRewards {
		out = append(out, DropSource{
			ItemName: rw.ItemName,
			Source:   "Sortie",
			Location: "Daily Sortie",
			Rarity:   rw.Rarity,
			Chance:   rw.Chance,
		})
	}
	for _, kr := range d.KeyRewards {
		for _, rw := range parseFlexibleRewards(kr.Rewards) {
			loc := kr.KeyName
			if rw.Rotation != "" {
				loc += " - Rot " + rw.Rotation
			}
			out = append(out, DropSource{
				ItemName: rw.ItemName,
				Source:   "Key",
				Location: loc,
				Rarity:   rw.Rarity,
				Chance:   rw.Chance,
			})
		}
	}
	for _, tr := range d.TransientRewards {
		for _, rw := range tr.Rewards {
			loc := tr.ObjectiveName
			if rw.Rotation != "" {
				loc += " - Rot " + rw.Rotation
			}
			out = append(out, DropSource{
				ItemName: rw.ItemName,
				Source:   "Activity",
				Location: loc,
				Rarity:   rw.Rarity,
				Chance:   rw.Chance,
			})
		}
	}

	return out
}

func parseFlexibleRewards(raw json.RawMessage) []Reward {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		var list []Reward
		_ = json.Unmarshal(trimmed, &list)
		return list
	}
	if trimmed[0] == '{' {
		var byRot map[string][]Reward
		if err := json.Unmarshal(trimmed, &byRot); err == nil {
			var out []Reward
			for rot, list := range byRot {
				for _, rw := range list {
					if rw.Rotation == "" {
						rw.Rotation = rot
					}
					out = append(out, rw)
				}
			}
			return out
		}
	}
	return nil
}

func parseChancePercent(s string) float64 {
	s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	if s == "" {
		return 100
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 100
	}
	return v
}

func effectiveChance(basePct, itemPct float64) float64 {
	if basePct >= 100 || basePct <= 0 {
		return math.Round(itemPct*100) / 100
	}
	return math.Round((basePct*itemPct/100.0)*1000) / 1000
}

func (c *Client) fetchURL(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dropdata: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("dropdata: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dropdata: %s returned %d", url, resp.StatusCode)
	}
	return body, nil
}
