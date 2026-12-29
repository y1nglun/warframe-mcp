// Package localinventory reads the player's actual owned Warframes, weapons,
// and mastery progress by decrypting a local cache file that the third-party
// companion app AlecaFrame (https://alecaframe.com) writes to disk while it
// runs. There is no official or public API for this data — AlecaFrame's own
// public stats API (see internal/alecaframe) only exposes relics and
// aggregate stats, not equipment ownership.
//
// The decryption key/IV below were published by the open-source tool
// github.com/Sainan/alecaframe-inventory-parser, which decrypts the same
// file client-side in a browser for manual inspection. This package
// reimplements that same AES-128-CBC-PKCS7 decryption natively, reading only
// the local file — no network calls, no game-process access, nothing leaves
// the machine.
package localinventory

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	cacheKey = []byte("LEO-ALEC\tEO-ALEC")
	cacheIV  = []byte{49, 50, 70, 71, 66, 51, 54, 45, 76, 69, 51, 45, 113, 61, 57, 0}
)

// Config is one of an item's A/B/C loadout configs. Upgrades holds one entry
// per mod slot: "" for empty, a raw "/Lotus/..." path for an unranked mod or
// arcane, or a 24-hex mod-instance ID that must be resolved against
// Inventory.Upgrades to find the actual mod and its rank.
type Config struct {
	Upgrades []string `json:"Upgrades"`
}

// Item is one entry in an equipment bin (Suits, LongGuns, Pistols, Melee, etc).
type Item struct {
	ItemType string   `json:"ItemType"`
	XP       int64    `json:"XP,omitempty"`
	Configs  []Config `json:"Configs,omitempty"`
}

// ModInstance is a ranked/fused mod the player owns. UpgradeFingerprint is a
// JSON string like {"lvl":8} (rivens carry more fields).
type ModInstance struct {
	UpgradeFingerprint string `json:"UpgradeFingerprint"`
	ItemType           string `json:"ItemType"`
	ItemID             OID    `json:"ItemId"`
}

// Rank parses the mod's rank out of the fingerprint; 0 if absent/unparsable.
func (m ModInstance) Rank() int {
	var fp struct {
		Lvl int `json:"lvl"`
	}
	if err := json.Unmarshal([]byte(m.UpgradeFingerprint), &fp); err != nil {
		return 0
	}
	return fp.Lvl
}

// RawMod is an unranked mod stack the player owns.
type RawMod struct {
	ItemType  string `json:"ItemType"`
	ItemCount int    `json:"ItemCount"`
}

// OID is Mongo-style {"$oid": "..."} as used by DE's inventory format.
type OID struct {
	Oid string `json:"$oid"`
}

// XPEntry tracks mastery-affecting XP for any item ever played, including
// items no longer owned (e.g. starter/mastery-fodder gear).
type XPEntry struct {
	ItemType string `json:"ItemType"`
	XP       int64  `json:"XP"`
}

// Inventory is the subset of AlecaFrame's decrypted cache relevant to
// ownership and progression questions. The real payload has ~150 top-level
// fields (trades, foundry, decorations, etc.); we only model what's useful
// for build/progression suggestions.
type Inventory struct {
	PlayerLevel     int       `json:"PlayerLevel"`
	RegularCredits  int64     `json:"RegularCredits"`
	PremiumCredits  int64     `json:"PremiumCredits"`
	FusionPoints    int64     `json:"FusionPoints"`
	Suits           []Item    `json:"Suits"`
	LongGuns        []Item    `json:"LongGuns"`
	Pistols         []Item    `json:"Pistols"`
	Melee           []Item    `json:"Melee"`
	Sentinels       []Item    `json:"Sentinels"`
	SentinelWeapons []Item    `json:"SentinelWeapons"`
	MechSuits       []Item    `json:"MechSuits"`
	SpaceSuits      []Item    `json:"SpaceSuits"`
	SpaceGuns       []Item    `json:"SpaceGuns"`
	SpaceMelee      []Item    `json:"SpaceMelee"`
	XPInfo          []XPEntry `json:"XPInfo"`

	// Owned mod collection: Upgrades are ranked/fused instances (referenced
	// by ID from equipment configs), RawUpgrades are unranked stacks.
	Upgrades    []ModInstance `json:"Upgrades"`
	RawUpgrades []RawMod      `json:"RawUpgrades"`

	// Focus school progress: FocusXP keys are school codes (AP_ATTACK,
	// AP_WARD, AP_POWER, AP_TACTIC, AP_DEFENSE) mapped to accumulated XP.
	// FocusAbility is the currently active school's ItemType.
	FocusXP       map[string]int64 `json:"FocusXP"`
	FocusAbility  string           `json:"FocusAbility"`
	FocusUpgrades []FocusUpgrade   `json:"FocusUpgrades"`
	OperatorAmps  []Item           `json:"OperatorAmps"`

	// Crafting: Recipes are owned blueprints ready to build (ItemCount = how
	// many), PendingRecipes are items currently building in the foundry,
	// MiscItems are owned resources with counts.
	Recipes        []RawMod        `json:"Recipes"`
	PendingRecipes []PendingRecipe `json:"PendingRecipes"`
	MiscItems      []RawMod        `json:"MiscItems"`

	Affiliations []Affiliation `json:"Affiliations"`
}

// Affiliation is standing with one syndicate/faction. Title is the rank tier
// (higher = better standing; some syndicates use negative tiers for
// disfavored status). Tag is DE's internal syndicate identifier.
type Affiliation struct {
	Tag       string `json:"Tag"`
	Standing  int    `json:"Standing"`
	Title     int    `json:"Title"`
	Initiated bool   `json:"Initiated,omitempty"`
}

// FocusUpgrade is one unlocked node in a Focus tree.
type FocusUpgrade struct {
	ItemType    string `json:"ItemType"`
	Level       int    `json:"Level,omitempty"`
	IsUniversal bool   `json:"IsUniversal,omitempty"`
}

// MongoDate is DE's {"$date":{"$numberLong":"<unix millis>"}} timestamp shape.
type MongoDate struct {
	Date struct {
		NumberLong string `json:"$numberLong"`
	} `json:"$date"`
}

// Time parses the timestamp, or the zero time if unparsable.
func (d MongoDate) Time() time.Time {
	millis, err := strconv.ParseInt(d.Date.NumberLong, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMilli(millis).UTC()
}

// PendingRecipe is an item currently building in the foundry.
type PendingRecipe struct {
	ItemType       string    `json:"ItemType"`
	CompletionDate MongoDate `json:"CompletionDate"`
}

// ModInstanceByID indexes ranked mod instances by their hex ID for resolving
// equipment config slots.
func (inv *Inventory) ModInstanceByID() map[string]ModInstance {
	m := make(map[string]ModInstance, len(inv.Upgrades))
	for _, u := range inv.Upgrades {
		m[u.ItemID.Oid] = u
	}
	return m
}

// Relics returns owned Void Relics (Projections) from MiscItems with positive counts.
func (inv *Inventory) Relics() []RawMod {
	var out []RawMod
	for _, m := range inv.MiscItems {
		if m.ItemCount > 0 && strings.HasPrefix(m.ItemType, "/Lotus/Types/Game/Projections/") {
			out = append(out, m)
		}
	}
	return out
}

// EquipmentBins returns every equipment list keyed by bin name, for lookups
// that search across all categories.
func (inv *Inventory) EquipmentBins() map[string][]Item {
	return map[string][]Item{
		"Suits":           inv.Suits,
		"LongGuns":        inv.LongGuns,
		"Pistols":         inv.Pistols,
		"Melee":           inv.Melee,
		"Sentinels":       inv.Sentinels,
		"SentinelWeapons": inv.SentinelWeapons,
		"MechSuits":       inv.MechSuits,
		"SpaceSuits":      inv.SpaceSuits,
		"SpaceGuns":       inv.SpaceGuns,
		"SpaceMelee":      inv.SpaceMelee,
	}
}

// DefaultPath returns AlecaFrame's cache location on Windows.
func DefaultPath() (string, error) {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		return "", fmt.Errorf("localinventory: %%LOCALAPPDATA%% is not set")
	}
	return filepath.Join(localAppData, "AlecaFrame", "lastData.dat"), nil
}

// Load reads and decrypts AlecaFrame's local inventory cache. AlecaFrame has
// used at least two cache shapes: an older one wrapping the inventory as a
// JSON string under an "InventoryJson" key, and a newer one storing the
// inventory object directly (observed to change between sessions of this
// project — this is an unofficial, unversioned format). Load handles both.
//
// AlecaFrame also rewrites this file periodically while it runs, so a read
// can occasionally race a write and see a torn ciphertext or truncated JSON.
// Load retries once after a short delay before giving up.
func Load() (*Inventory, error) {
	path, err := DefaultPath()
	if err != nil {
		return nil, err
	}

	const maxAttempts = 2
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		inv, err := loadOnce(path)
		if err == nil {
			return inv, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("localinventory: no AlecaFrame cache found at %s (is AlecaFrame installed and has it run at least once?)", path)
		}
		lastErr = err
		if attempt < maxAttempts {
			time.Sleep(150 * time.Millisecond)
		}
	}
	return nil, fmt.Errorf("localinventory: failed after %d attempts, possibly read while AlecaFrame was rewriting the cache — try again: %w", maxAttempts, lastErr)
}

func loadOnce(path string) (*Inventory, error) {
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	plaintext, err := decrypt(ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decrypting cache: %w", err)
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(plaintext, &envelope); err != nil {
		return nil, fmt.Errorf("decoding cache: %w", err)
	}

	inventoryJSON := plaintext
	if raw, ok := envelope["InventoryJson"]; ok {
		var nested string
		if err := json.Unmarshal(raw, &nested); err != nil {
			return nil, fmt.Errorf("decoding InventoryJson envelope: %w", err)
		}
		inventoryJSON = []byte(nested)
	}

	var inv Inventory
	if err := json.Unmarshal(inventoryJSON, &inv); err != nil {
		return nil, fmt.Errorf("decoding inventory JSON: %w", err)
	}
	return &inv, nil
}

func decrypt(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext length %d is not a multiple of the AES block size", len(ciphertext))
	}
	block, err := aes.NewCipher(cacheKey)
	if err != nil {
		return nil, err
	}
	mode := cipher.NewCBCDecrypter(block, cacheIV)
	plaintext := make([]byte, len(ciphertext))
	mode.CryptBlocks(plaintext, ciphertext)
	return pkcs7Unpad(plaintext)
}

func pkcs7Unpad(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty plaintext")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(data) {
		return nil, fmt.Errorf("invalid PKCS7 padding")
	}
	if !bytes.Equal(data[len(data)-padLen:], bytes.Repeat([]byte{byte(padLen)}, padLen)) {
		return nil, fmt.Errorf("invalid PKCS7 padding bytes")
	}
	return data[:len(data)-padLen], nil
}
