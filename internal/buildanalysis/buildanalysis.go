// Package buildanalysis reads a player's equipped mod loadouts from the
// decrypted AlecaFrame cache, resolves them to human-readable mod names via
// WFCD mod data, and compares them against the player's owned mod pool plus a
// curated list of staple mods to surface build gaps.
package buildanalysis

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
	"warframe-mcp/internal/moddata"
)

type Analyzer struct {
	names *itemnames.Client
	mods  *moddata.Client
}

func New(names *itemnames.Client, mods *moddata.Client) *Analyzer {
	return &Analyzer{names: names, mods: mods}
}

// Slot is one resolved mod slot in an equipment config. BaseDrain is the
// mod's rank-0 drain before polarity matching or rank scaling — not the
// effective installed cost.
type Slot struct {
	Index     int    `json:"index"`
	ModName   string `json:"modName,omitempty"`
	Polarity  string `json:"polarity,omitempty"`
	Rank      int    `json:"rank,omitempty"`
	BaseDrain int    `json:"baseDrain,omitempty"`
	Raw       string `json:"raw,omitempty"` // unresolved path/ID fallback
	Empty     bool   `json:"empty,omitempty"`
}

type ConfigBuild struct {
	Config int    `json:"config"` // 0=A, 1=B, 2=C, ...
	Slots  []Slot `json:"slots"`
}

type FrameBuild struct {
	ItemType    string        `json:"itemType"`
	DisplayName string        `json:"displayName"`
	Bin         string        `json:"bin"`
	Configs     []ConfigBuild `json:"configs"`
}

// GetBuild finds an owned item whose display name matches query and returns
// its equipped mod loadout for every config, resolving instance-ID slots
// against the player's ranked-mod collection.
func (a *Analyzer) GetBuild(ctx context.Context, inv *localinventory.Inventory, query string) (*FrameBuild, error) {
	bin, item, ok := a.findItem(ctx, inv, query)
	if !ok {
		return nil, fmt.Errorf("no owned item found matching %q", query)
	}

	instByID := inv.ModInstanceByID()
	fb := &FrameBuild{
		ItemType:    item.ItemType,
		DisplayName: a.names.Lookup(ctx, item.ItemType),
		Bin:         bin,
	}
	for ci, cfg := range item.Configs {
		cb := ConfigBuild{Config: ci}
		for si, ref := range cfg.Upgrades {
			cb.Slots = append(cb.Slots, a.resolveSlot(ctx, si, ref, instByID))
		}
		fb.Configs = append(fb.Configs, cb)
	}
	return fb, nil
}

func (a *Analyzer) resolveSlot(ctx context.Context, index int, ref string, instByID map[string]localinventory.ModInstance) Slot {
	if ref == "" {
		return Slot{Index: index, Empty: true}
	}
	// A slot is either a raw item path (unranked mod / arcane) or a 24-hex
	// instance ID pointing at a ranked mod the player owns.
	itemType := ref
	rank := 0
	if inst, ok := instByID[ref]; ok {
		itemType = inst.ItemType
		rank = inst.Rank()
	}

	if mod, ok := a.mods.Lookup(ctx, itemType); ok {
		return Slot{
			Index:     index,
			ModName:   mod.Name,
			Polarity:  mod.Polarity,
			Rank:      rank,
			BaseDrain: mod.BaseDrain,
		}
	}
	// Not a mod we know (e.g. an arcane); try the general item-name table.
	if strings.HasPrefix(itemType, "/Lotus/") {
		if name := a.names.Lookup(ctx, itemType); name != itemType {
			return Slot{Index: index, ModName: name, Rank: rank}
		}
	}
	return Slot{Index: index, Raw: itemType, Rank: rank}
}

// StapleStatus reports, for one curated staple mod, whether it's equipped on
// the analyzed frame and whether the player owns it.
type StapleStatus struct {
	Name         string `json:"name"`
	Slot         string `json:"slot"` // "power efficiency", etc.
	Equipped     bool   `json:"equipped"`
	Owned        bool   `json:"owned"`
	OwnedMaxRank int    `json:"ownedMaxRank"` // highest rank owned, -1 if unranked-only
	Note         string `json:"note"`
}

type BuildAnalysis struct {
	Frame        *FrameBuild    `json:"frame"`
	Staples      []StapleStatus `json:"staples"`
	MissingCount int            `json:"missingCount"`
}

// Analyze returns the frame's build plus a staple-by-staple gap report:
// which staple mods are equipped, owned-but-not-equipped, or not owned.
func (a *Analyzer) Analyze(ctx context.Context, inv *localinventory.Inventory, query string) (*BuildAnalysis, error) {
	fb, err := a.GetBuild(ctx, inv, query)
	if err != nil {
		return nil, err
	}
	if fb.Bin != "Suits" {
		return nil, fmt.Errorf("build gap analysis currently only supports Warframes; %q is in bin %s", fb.DisplayName, fb.Bin)
	}

	equipped := equippedModNames(fb)
	owned := a.ownedModsByName(ctx, inv)

	ba := &BuildAnalysis{Frame: fb}
	for _, st := range warframeStaples {
		status := StapleStatus{Name: st.Name, Slot: st.Slot}
		if equipped[strings.ToLower(st.Name)] {
			status.Equipped = true
		}
		if info, ok := owned[strings.ToLower(st.Name)]; ok {
			status.Owned = true
			status.OwnedMaxRank = info
		}
		switch {
		case status.Equipped:
			status.Note = "equipped"
		case status.Owned:
			status.Note = "owned but not equipped"
		default:
			status.Note = "not owned"
			ba.MissingCount++
		}
		ba.Staples = append(ba.Staples, status)
	}
	return ba, nil
}

func equippedModNames(fb *FrameBuild) map[string]bool {
	set := map[string]bool{}
	for _, cfg := range fb.Configs {
		for _, s := range cfg.Slots {
			if s.ModName != "" {
				set[strings.ToLower(s.ModName)] = true
			}
		}
	}
	return set
}

// ownedModsByName maps mod display name -> highest owned rank (-1 if the
// player only owns unranked copies).
func (a *Analyzer) ownedModsByName(ctx context.Context, inv *localinventory.Inventory) map[string]int {
	owned := map[string]int{}
	note := func(name string, rank int) {
		key := strings.ToLower(name)
		if cur, ok := owned[key]; !ok || rank > cur {
			owned[key] = rank
		}
	}
	for _, raw := range inv.RawUpgrades {
		if mod, ok := a.mods.Lookup(ctx, raw.ItemType); ok {
			note(mod.Name, -1)
		}
	}
	for _, inst := range inv.Upgrades {
		if mod, ok := a.mods.Lookup(ctx, inst.ItemType); ok {
			note(mod.Name, inst.Rank())
		}
	}
	return owned
}

func (a *Analyzer) findItem(ctx context.Context, inv *localinventory.Inventory, query string) (string, localinventory.Item, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	var subMatchBin string
	var subMatch localinventory.Item
	haveSub := false

	// Deterministic bin order so ties resolve the same way each call.
	bins := inv.EquipmentBins()
	order := make([]string, 0, len(bins))
	for b := range bins {
		order = append(order, b)
	}
	sort.Strings(order)

	for _, bin := range order {
		for _, item := range bins[bin] {
			name := strings.ToLower(a.names.Lookup(ctx, item.ItemType))
			if name == q {
				return bin, item, true
			}
			if !haveSub && strings.Contains(name, q) {
				subMatchBin, subMatch, haveSub = bin, item, true
			}
		}
	}
	if haveSub {
		return subMatchBin, subMatch, true
	}
	return "", localinventory.Item{}, false
}
