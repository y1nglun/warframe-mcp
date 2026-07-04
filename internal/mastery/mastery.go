// Package mastery finds masterable gear the player has never leveled, to
// suggest mastery-rank fodder. It cross-references the player's local
// inventory (owned + any item ever gained affinity on) against WFCD's list
// of masterable items.
package mastery

import (
	"context"
	"sort"

	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
)

type Fodder struct {
	Name       string `json:"name"`
	Category   string `json:"category"`
	MasteryReq int    `json:"masteryReq"`
}

type Report struct {
	// TouchedCount is how many distinct items the player has gained any
	// affinity on (a proxy for "leveled at some point").
	TouchedCount int `json:"touchedCount"`
	// NeverLeveled lists masterable gear absent from the player's affinity
	// history entirely — guaranteed un-mastered. Partially-leveled items are
	// intentionally excluded (we can't know their mastery cap precisely).
	NeverLeveled []Fodder `json:"neverLeveled"`
	TotalFodder  int      `json:"totalFodder"`
}

type Finder struct {
	names *itemnames.Client
}

func New(names *itemnames.Client) *Finder {
	return &Finder{names: names}
}

// Find returns masterable gear the player has never gained affinity on,
// grouped implicitly by being sorted (category, then mastery requirement).
func (f *Finder) Find(ctx context.Context, inv *localinventory.Inventory) (*Report, error) {
	masterable, err := f.names.MasterableItems(ctx)
	if err != nil {
		return nil, err
	}

	touched := touchedItemTypes(inv)

	var fodder []Fodder
	for _, m := range masterable {
		if touched[m.UniqueName] {
			continue
		}
		fodder = append(fodder, Fodder{
			Name:       m.Name,
			Category:   m.Category,
			MasteryReq: m.MasteryReq,
		})
	}

	sort.Slice(fodder, func(i, j int) bool {
		if fodder[i].Category != fodder[j].Category {
			return fodder[i].Category < fodder[j].Category
		}
		if fodder[i].MasteryReq != fodder[j].MasteryReq {
			return fodder[i].MasteryReq < fodder[j].MasteryReq
		}
		return fodder[i].Name < fodder[j].Name
	})

	return &Report{
		TouchedCount: len(touched),
		NeverLeveled: fodder,
		TotalFodder:  len(fodder),
	}, nil
}

// touchedItemTypes collects every ItemType the player owns or has gained
// affinity on. XPInfo is the broadest signal (it retains items no longer
// owned, e.g. sold mastery fodder), so an item in it counts as leveled.
func touchedItemTypes(inv *localinventory.Inventory) map[string]bool {
	touched := make(map[string]bool, len(inv.XPInfo)+64)
	for _, e := range inv.XPInfo {
		touched[e.ItemType] = true
	}
	for _, items := range inv.EquipmentBins() {
		for _, it := range items {
			touched[it.ItemType] = true
		}
	}
	return touched
}
