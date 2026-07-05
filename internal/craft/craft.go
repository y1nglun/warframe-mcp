// Package craft checks whether the player can build an item right now, by
// comparing its crafting requirements (from WFCD warframe-items) against
// owned resources and blueprints in the decrypted AlecaFrame cache.
//
// Scope: this checks the item's own Blueprint + raw-resource components
// (MiscItems) and whether any sub-component blueprints are owned (Recipes).
// It does not recursively resolve multi-stage crafting trees (e.g. a
// Warframe part that itself needs its own resources built first) — those
// are flagged as "needs its own crafting" rather than silently resolved.
package craft

import (
	"context"
	"fmt"
	"strings"

	"warframe-mcp/internal/itemnames"
	"warframe-mcp/internal/localinventory"
)

type ComponentStatus struct {
	Name           string `json:"name"`
	Required       int    `json:"required"`
	Owned          int    `json:"owned"`
	Sufficient     bool   `json:"sufficient"`
	IsSubBlueprint bool   `json:"isSubBlueprint,omitempty"` // needs its own crafting, not a raw resource
}

type Report struct {
	ItemName   string            `json:"itemName"`
	CanBuild   bool              `json:"canBuildNow"`
	Components []ComponentStatus `json:"components"`
}

type Checker struct {
	names *itemnames.Client
}

func New(names *itemnames.Client) *Checker {
	return &Checker{names: names}
}

// Check reports whether itemQuery can be built right now given inv's owned
// resources (MiscItems) and blueprints (Recipes).
func (c *Checker) Check(ctx context.Context, inv *localinventory.Inventory, itemQuery string) (*Report, error) {
	uniqueName, ok := c.names.FindByName(ctx, itemQuery)
	if !ok {
		return nil, fmt.Errorf("no item found matching %q", itemQuery)
	}
	comps, ok := c.names.Components(ctx, uniqueName)
	if !ok || len(comps) == 0 {
		return nil, fmt.Errorf("no crafting recipe data found for %q", c.names.Lookup(ctx, uniqueName))
	}

	owned := make(map[string]int, len(inv.MiscItems)+len(inv.Recipes))
	for _, m := range inv.MiscItems {
		owned[m.ItemType] += m.ItemCount
	}
	for _, r := range inv.Recipes {
		owned[r.ItemType] += r.ItemCount
	}

	report := &Report{ItemName: c.names.Lookup(ctx, uniqueName), CanBuild: true}
	for _, comp := range comps {
		have := owned[comp.UniqueName]
		sufficient := have >= comp.ItemCount
		if !sufficient {
			report.CanBuild = false
		}
		report.Components = append(report.Components, ComponentStatus{
			Name:           comp.Name,
			Required:       comp.ItemCount,
			Owned:          have,
			Sufficient:     sufficient,
			IsSubBlueprint: strings.Contains(comp.UniqueName, "/Recipes/"),
		})
	}
	return report, nil
}
