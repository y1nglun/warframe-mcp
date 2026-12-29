package itemnames

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RelicReward is one drop entry inside a Void Relic.
type RelicReward struct {
	ItemName string  `json:"itemName"`
	Rarity   string  `json:"rarity"`
	Chance   float64 `json:"chance"`
}

// RelicInfo is resolved metadata for a Void Relic from WFCD's Relics.json.
type RelicInfo struct {
	UniqueName string        `json:"uniqueName"`
	FullName   string        `json:"fullName"`
	Tier       string        `json:"tier"`
	Code       string        `json:"code"`
	Refinement string        `json:"refinement"`
	Vaulted    bool          `json:"vaulted"`
	Rewards    []RelicReward `json:"rewards,omitempty"`
}

type wfcdRelicRecord struct {
	UniqueName string `json:"uniqueName"`
	Name       string `json:"name"`
	Vaulted    bool   `json:"vaulted"`
	Rewards    []struct {
		Chance float64 `json:"chance"`
		Rarity string  `json:"rarity"`
		Item   struct {
			Name string `json:"name"`
		} `json:"item"`
	} `json:"rewards"`
}

func parseRelicName(fullName string) (tier, code, refinement string) {
	parts := strings.Fields(fullName)
	if len(parts) == 0 {
		return "", fullName, ""
	}
	tier = parts[0]
	if len(parts) == 1 {
		return tier, "", ""
	}
	last := parts[len(parts)-1]
	switch last {
	case "Intact", "Exceptional", "Flawless", "Radiant":
		refinement = last
		code = strings.Join(parts[1:len(parts)-1], " ")
	default:
		refinement = "Intact"
		code = strings.Join(parts[1:], " ")
	}
	return tier, code, refinement
}

func relicCachePath() string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "warframe-mcp", "Relics.json")
}

// LoadRelics returns the map of uniqueName -> RelicInfo using WFCD's Relics.json
// with a 24-hour local disk cache so repeated calls are near-instant.
func (c *Client) LoadRelics(ctx context.Context) (map[string]RelicInfo, error) {
	c.relicMu.Lock()
	defer c.relicMu.Unlock()

	if c.relics != nil && (c.ttl <= 0 || time.Since(c.relicsFetched) <= c.ttl) {
		return c.relics, nil
	}

	var raw []byte
	cacheFile := relicCachePath()
	if cacheFile != "" {
		if info, err := os.Stat(cacheFile); err == nil && time.Since(info.ModTime()) <= 24*time.Hour {
			if data, err := os.ReadFile(cacheFile); err == nil && len(data) > 0 {
				raw = data
			}
		}
	}

	if len(raw) == 0 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"Relics.json", nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			// Fall back to stale disk cache if available.
			if cacheFile != "" {
				if data, rerr := os.ReadFile(cacheFile); rerr == nil && len(data) > 0 {
					raw = data
				}
			}
			if len(raw) == 0 {
				return nil, fmt.Errorf("itemnames: fetching Relics.json failed: %w", err)
			}
		} else {
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return nil, fmt.Errorf("itemnames: reading Relics.json: %w", err)
			}
			if resp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("itemnames: Relics.json returned %d", resp.StatusCode)
			}
			raw = body
			if cacheFile != "" {
				_ = os.MkdirAll(filepath.Dir(cacheFile), 0o755)
				_ = os.WriteFile(cacheFile, raw, 0o644)
			}
		}
	}

	var recs []wfcdRelicRecord
	if err := json.Unmarshal(raw, &recs); err != nil {
		return nil, fmt.Errorf("itemnames: decoding Relics.json: %w", err)
	}

	out := make(map[string]RelicInfo, len(recs))
	for _, r := range recs {
		if r.UniqueName == "" || r.Name == "" {
			continue
		}
		tier, code, refinement := parseRelicName(r.Name)
		rewards := make([]RelicReward, 0, len(r.Rewards))
		for _, rw := range r.Rewards {
			rewards = append(rewards, RelicReward{
				ItemName: rw.Item.Name,
				Rarity:   rw.Rarity,
				Chance:   rw.Chance,
			})
		}
		out[r.UniqueName] = RelicInfo{
			UniqueName: r.UniqueName,
			FullName:   r.Name,
			Tier:       tier,
			Code:       code,
			Refinement: refinement,
			Vaulted:    r.Vaulted,
			Rewards:    rewards,
		}
	}

	c.relics = out
	c.relicsFetched = time.Now()
	return c.relics, nil
}
