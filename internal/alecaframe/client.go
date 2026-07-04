// Package alecaframe wraps the AlecaFrame stats API (https://stats.alecaframe.com/api).
// Endpoints and field names were confirmed against live responses from a
// public-token share link, not just the docs/swagger summary.
package alecaframe

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const baseURL = "https://stats.alecaframe.com/api"

type Client struct {
	userHash    string
	publicToken string
	httpClient  *http.Client
}

func NewClient(userHash, publicToken string) *Client {
	return &Client{
		userHash:    userHash,
		publicToken: publicToken,
		httpClient:  &http.Client{Timeout: 15 * time.Second},
	}
}

type PlayerStatsDataPoint struct {
	Timestamp            string  `json:"ts"`
	Platinum             int     `json:"plat"`
	Credits              int64   `json:"credits"`
	Endo                 int     `json:"endo"`
	Ducats               int     `json:"ducats"`
	Aya                  int     `json:"aya"`
	RelicsOpened         int     `json:"relicOpened"`
	Trades               int     `json:"trades"`
	MasteryRank          int     `json:"mr"`
	PercentageCompletion float64 `json:"percentageCompletion"`
}

type TradedObjectInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Count       int    `json:"cnt"`
	Rank        int    `json:"rank"`
}

// TradeClassification mirrors AlecaFrame's TradeClassification enum.
type TradeClassification int

const (
	TradeSale     TradeClassification = 0
	TradePurchase TradeClassification = 1
	TradeTrade    TradeClassification = 2
)

func (t TradeClassification) String() string {
	switch t {
	case TradeSale:
		return "Sale"
	case TradePurchase:
		return "Purchase"
	case TradeTrade:
		return "Trade"
	default:
		return fmt.Sprintf("Unknown(%d)", int(t))
	}
}

func (t TradeClassification) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.String())
}

type Trade struct {
	Timestamp      string              `json:"ts"`
	Transmitted    []TradedObjectInfo  `json:"tx"`
	Received       []TradedObjectInfo  `json:"rx"`
	OtherUser      string              `json:"user"`
	Classification TradeClassification `json:"type"`
	TotalPlatinum  *int                `json:"totalPlat"`
}

type PlayerStatsData struct {
	GeneralDataPoints []PlayerStatsDataPoint `json:"generalDataPoints"`
	Trades            []Trade                `json:"trades"`
	LastUpdate        string                 `json:"lastUpdate"`
	UserHash          string                 `json:"userHash"`
	Username          string                 `json:"usernameWhenPublic"`
}

// GetPlayerStats fetches the authenticated user's account progress (platinum,
// credits, endo, ducats, aya, mastery rank, completion %, and recent trades).
//
// This uses the public-token flow (GET /stats/public?token=...) rather than
// GET /stats/{userHash}, which 401s for third parties — userHash alone isn't
// a credential, it's just the account's anonymous identifier, and AlecaFrame's
// own docs say to share a publicToken instead.
func (c *Client) GetPlayerStats(ctx context.Context) (*PlayerStatsData, error) {
	if c.publicToken == "" {
		return nil, fmt.Errorf("alecaframe: publicToken not configured")
	}
	reqURL := fmt.Sprintf("%s/stats/public?token=%s", baseURL, url.QueryEscape(c.publicToken))
	body, err := c.get(ctx, reqURL)
	if err != nil {
		return nil, err
	}
	var stats PlayerStatsData
	if err := json.Unmarshal(body, &stats); err != nil {
		return nil, fmt.Errorf("alecaframe: decoding player stats: %w", err)
	}
	return &stats, nil
}

var relicTypeNames = []string{"Lith", "Meso", "Neo", "Axi", "Requiem"}
var relicRefinementNames = []string{"Intact", "Exceptional", "Flawless", "Radiant"}

type Relic struct {
	Type       string `json:"type"`
	Refinement string `json:"refinement"`
	Name       string `json:"name"`
	Count      uint32 `json:"count"`
}

// GetRelicInventory fetches the relic inventory shared via the configured
// public token. The HTTP body is a JSON string containing base64 data, which
// decodes to: a little-endian Uint32 relic count (informational only — it can
// be off by one from the actual record count) followed by as many 9-byte
// records as fit: type (u8), refinement (u8), 3-byte name, count (u32 LE).
func (c *Client) GetRelicInventory(ctx context.Context) ([]Relic, error) {
	if c.publicToken == "" {
		return nil, fmt.Errorf("alecaframe: publicToken not configured")
	}
	reqURL := fmt.Sprintf("%s/stats/public/getRelicInventory?publicToken=%s", baseURL, url.QueryEscape(c.publicToken))
	body, err := c.get(ctx, reqURL)
	if err != nil {
		return nil, err
	}

	var b64Body string
	if err := json.Unmarshal(body, &b64Body); err != nil {
		return nil, fmt.Errorf("alecaframe: decoding relic inventory envelope: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(b64Body)
	if err != nil {
		return nil, fmt.Errorf("alecaframe: base64-decoding relic inventory: %w", err)
	}
	return parseRelicInventory(data)
}

func parseRelicInventory(data []byte) ([]Relic, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("alecaframe: relic inventory response too short (%d bytes)", len(data))
	}

	const recordSize = 9
	var relics []Relic
	offset := 4
	for offset+recordSize <= len(data) {
		rec := data[offset : offset+recordSize]
		typeIdx := rec[0]
		refIdx := rec[1]
		name := string(rec[2:5])
		qty := binary.LittleEndian.Uint32(rec[5:9])

		relics = append(relics, Relic{
			Type:       lookup(relicTypeNames, typeIdx),
			Refinement: lookup(relicRefinementNames, refIdx),
			Name:       name,
			Count:      qty,
		})
		offset += recordSize
	}
	return relics, nil
}

func lookup(names []string, idx uint8) string {
	if int(idx) < len(names) {
		return names[idx]
	}
	return fmt.Sprintf("Unknown(%d)", idx)
}

func (c *Client) get(ctx context.Context, reqURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("alecaframe: request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("alecaframe: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("alecaframe: %s returned %d: %s", reqURL, resp.StatusCode, string(body))
	}
	return body, nil
}
