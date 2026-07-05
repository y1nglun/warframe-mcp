package riven

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Fingerprint is a riven's raw UpgradeFingerprint JSON, decoded. Rank (Lvl)
// is 0 when the field is absent from the JSON — DE's client omits
// zero-value fields, and unranked rivens genuinely have no "lvl" key.
type Fingerprint struct {
	Compat string            `json:"compat"` // weapon uniqueName this riven is attuned to
	LvlReq int               `json:"lvlReq"` // Mastery Rank required to equip — NOT the riven's rank
	Pol    string            `json:"pol"`
	Lvl    int               `json:"lvl"` // riven rank, 0-8/9
	Buffs  []FingerprintStat `json:"buffs"`
	Curses []FingerprintStat `json:"curses"`
}

type FingerprintStat struct {
	Tag   string `json:"Tag"`
	Value int64  `json:"Value"`
}

// ParseFingerprint decodes a riven's raw UpgradeFingerprint JSON string.
func ParseFingerprint(raw string) (Fingerprint, error) {
	var fp Fingerprint
	if err := json.Unmarshal([]byte(raw), &fp); err != nil {
		return Fingerprint{}, fmt.Errorf("riven: decoding fingerprint: %w", err)
	}
	return fp, nil
}

// RivenTypeFromItemType extracts the riven type key (e.g.
// "PlayerMeleeWeaponRandomModRare") from a full ItemType path, or "" if it
// doesn't look like a riven.
func RivenTypeFromItemType(itemType string) string {
	const prefix = "/Lotus/Upgrades/Mods/Randomized/"
	if !strings.HasPrefix(itemType, prefix) {
		return ""
	}
	return strings.TrimPrefix(itemType, prefix)
}

// Same attenuation constants as RivenParser.js, indexed by stat count
// (clamped to the last index for 5+).
var numBuffsAtten = []float64{0, 1, 0.66000003, 0.5, 0.40000001, 0.34999999}
var numBuffsCurseAtten = []float64{0, 1, 0.33000001, 0.5, 1.25, 1.5}

// tags whose displayValue is NOT a simple x100 percentage.
var rawFactionTags = map[string]bool{
	"WeaponFactionDamageGrineer":       true,
	"WeaponFactionDamageCorpus":        true,
	"WeaponFactionDamageInfested":      true,
	"WeaponMeleeFactionDamageGrineer":  true,
	"WeaponMeleeFactionDamageCorpus":   true,
	"WeaponMeleeFactionDamageInfested": true,
}
var rawFlatTags = map[string]bool{
	"WeaponMeleeComboInitialBonusMod": true,
	"ComboDurationMod":                true,
	"WeaponMeleeRangeIncMod":          true,
}

// DecodedStat is one resolved buff or curse on a riven.
type DecodedStat struct {
	Tag          string  `json:"tag"`
	IsCurse      bool    `json:"isCurse"`
	DisplayValue float64 `json:"displayValue"` // e.g. 62.1 for "+62.1%"
}

func atten(clampIdx int, table []float64) float64 {
	if clampIdx >= len(table) {
		clampIdx = len(table) - 1
	}
	if clampIdx < 0 {
		clampIdx = 0
	}
	return table[clampIdx]
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func rivenIntToFloat(v int64) float64 {
	f := float64(v) / 0x3FFFFFFF
	if f >= 0 && f <= 1 {
		return f
	}
	return 0
}

func valueToDisplayValue(tag string, value float64) float64 {
	switch {
	case rawFactionTags[tag]:
		return math.Round(value*100) / 100
	case rawFlatTags[tag]:
		return math.Round(value*10) / 10
	default:
		return math.Round(value*1000) / 10
	}
}

// Decode computes real stat percentages for a riven, given its type (from
// RivenTypeFromItemType), fingerprint, and the weapon's disposition
// (omegaAttenuation, typically ~0.5-1.55). ok=false if the riven type or any
// of its tags aren't in the loaded tag table (e.g. an unrecognized/new riven
// category) — callers should report "stats unavailable" rather than a
// partial/fabricated result.
func (c *Client) Decode(ctx context.Context, rivenType string, fp Fingerprint, disposition float64) ([]DecodedStat, bool) {
	if err := c.ensureLoaded(ctx); err != nil {
		return nil, false
	}

	attenuation := 1.5 * disposition * 10 // SPECIFIC_FIT_ATTENUATION * disposition * RIVEN_BASE_DRAIN
	curseAtten := math.Pow(1.25, float64(len(fp.Curses)))

	var out []DecodedStat
	for _, buff := range fp.Buffs {
		base, ok := c.TagValue(ctx, rivenType, buff.Tag)
		if !ok {
			return nil, false
		}
		v := base.Value
		v *= attenuation
		v *= curseAtten
		v *= lerp(0.9, 1.1, rivenIntToFloat(buff.Value))
		v *= atten(len(fp.Buffs), numBuffsAtten)
		v *= float64(fp.Lvl + 1)
		out = append(out, DecodedStat{Tag: buff.Tag, DisplayValue: valueToDisplayValue(buff.Tag, v)})
	}
	for _, curse := range fp.Curses {
		base, ok := c.TagValue(ctx, rivenType, curse.Tag)
		if !ok {
			return nil, false
		}
		v := base.Value * -1.0
		v *= attenuation
		v *= lerp(0.9, 1.1, rivenIntToFloat(curse.Value))
		v *= atten(len(fp.Buffs), numBuffsCurseAtten)
		v *= atten(len(fp.Curses), numBuffsAtten)
		v *= float64(fp.Lvl + 1)
		out = append(out, DecodedStat{Tag: curse.Tag, IsCurse: true, DisplayValue: valueToDisplayValue(curse.Tag, v)})
	}
	return out, true
}
