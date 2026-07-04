package buildanalysis

// staple is a widely-used, near-universal Warframe mod. This list is
// intentionally small and hand-maintained — it's a "did you overlook an
// obvious mod" check, not a per-frame meta-build database. Matching is by
// display name (case-insensitive), which is robust to DE's legacy/reworked
// item-path duplicates in the mod dataset.
type staple struct {
	Name string
	Slot string // human label for what stat/role it fills
}

var warframeStaples = []staple{
	{"Vitality", "health"},
	{"Umbral Vitality", "health (umbral set)"},
	{"Redirection", "shields"},
	{"Steel Fiber", "armor"},
	{"Adaptation", "damage resistance"},
	{"Rolling Guard", "damage mitigation / status cleanse"},
	{"Primed Flow", "energy capacity"},
	{"Flow", "energy capacity"},
	{"Streamline", "ability efficiency"},
	{"Fleeting Expertise", "ability efficiency (dual-stat)"},
	{"Intensify", "ability strength"},
	{"Umbral Intensify", "ability strength (umbral set)"},
	{"Transient Fortitude", "ability strength (dual-stat)"},
	{"Blind Rage", "ability strength (dual-stat)"},
	{"Stretch", "ability range"},
	{"Overextended", "ability range (dual-stat)"},
	{"Primed Continuity", "ability duration"},
	{"Continuity", "ability duration"},
	{"Constitution", "ability duration + knockdown recovery"},
	{"Narrow Minded", "ability duration (dual-stat)"},
	{"Natural Talent", "cast speed"},
	{"Preparation", "energy on spawn"},
}
