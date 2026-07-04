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
	"fmt"
	"os"
	"path/filepath"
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

type outerEnvelope struct {
	InventoryJson string `json:"InventoryJson"`
}

// DefaultPath returns AlecaFrame's cache location on Windows.
func DefaultPath() (string, error) {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		return "", fmt.Errorf("localinventory: %%LOCALAPPDATA%% is not set")
	}
	return filepath.Join(localAppData, "AlecaFrame", "lastData.dat"), nil
}

// Load reads and decrypts AlecaFrame's local inventory cache.
func Load() (*Inventory, error) {
	path, err := DefaultPath()
	if err != nil {
		return nil, err
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("localinventory: no AlecaFrame cache found at %s (is AlecaFrame installed and has it run at least once?)", path)
		}
		return nil, fmt.Errorf("localinventory: reading %s: %w", path, err)
	}

	plaintext, err := decrypt(ciphertext)
	if err != nil {
		return nil, fmt.Errorf("localinventory: decrypting cache: %w", err)
	}

	var outer outerEnvelope
	if err := json.Unmarshal(plaintext, &outer); err != nil {
		return nil, fmt.Errorf("localinventory: decoding cache envelope: %w", err)
	}

	var inv Inventory
	if err := json.Unmarshal([]byte(outer.InventoryJson), &inv); err != nil {
		return nil, fmt.Errorf("localinventory: decoding inventory JSON: %w", err)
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
