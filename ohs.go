package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ohsClient は OHS の API を呼ぶ。テナントキーで、アップロード専用のユーザートークン（最長 24 時間）を
// 必要なときに発行して使い回す。
type ohsClient struct {
	baseURL   string
	tenantKey string
	userID    string
	http      *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// errUnauthorized は OHS が 401 を返したとき。トークンを作り直して 1 回だけやり直す。
var errUnauthorized = errors.New("ohs: unauthorized")

func (c *ohsClient) uploadToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Until(c.expires) > 5*time.Minute {
		return c.token, nil
	}

	body := `{"scopes":["upload"],"ttl_seconds":3600}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/v1/users/"+c.userID+"/tokens", strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.tenantKey)
	req.Header.Set("Content-Type", "application/json")

	res, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("mint upload token: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return "", fmt.Errorf("mint upload token: %s: %s", res.Status, msg)
	}

	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("mint upload token: %w", err)
	}
	if out.Token == "" {
		return "", errors.New("mint upload token: empty token")
	}
	c.token, c.expires = out.Token, out.ExpiresAt
	return c.token, nil
}

func (c *ohsClient) forgetToken() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// part は 1 回のアップロード（同じ日・同じ recordType の行）。
type part struct {
	day        string
	recordType string
	number     int
	ndjson     []byte
}

// maxLinesPerPart は 1 パートの行数の上限。OHS の上限は gzip 後 64 MiB なので十分小さくする。
const maxLinesPerPart = 5000

// buildParts は行を日・型ごとに分け、日ごとに通し番号を振る。
// 同じ本文からは同じパートができるので、HC Webhook の再送は OHS 側で duplicate になる。
func buildParts(lines []line) ([]part, error) {
	type key struct{ day, recordType string }
	groups := map[key][]line{}
	for _, l := range lines {
		k := key{l.day, l.recordType}
		groups[k] = append(groups[k], l)
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].day != keys[j].day {
			return keys[i].day < keys[j].day
		}
		return keys[i].recordType < keys[j].recordType
	})

	next := map[string]int{}
	var parts []part
	for _, k := range keys {
		ls := groups[k]
		for i := 0; i < len(ls); i += maxLinesPerPart {
			end := min(i+maxLinesPerPart, len(ls))
			var buf bytes.Buffer
			for _, l := range ls[i:end] {
				b, err := json.Marshal(l.body)
				if err != nil {
					return nil, err
				}
				buf.Write(b)
				buf.WriteByte('\n')
			}
			parts = append(parts, part{day: k.day, recordType: k.recordType, number: next[k.day], ndjson: buf.Bytes()})
			next[k.day]++
		}
	}
	return parts, nil
}

// batchID は本文から決まる X-OHS-Batch。中身が同じなら同じ ID になる。
func batchID(body []byte) string {
	sum := sha256.Sum256(body)
	return "hcw-" + hex.EncodeToString(sum[:10])
}

func (c *ohsClient) upload(ctx context.Context, batch string, p part) error {
	err := c.uploadOnce(ctx, batch, p)
	if errors.Is(err, errUnauthorized) {
		c.forgetToken()
		err = c.uploadOnce(ctx, batch, p)
	}
	return err
}

func (c *ohsClient) uploadOnce(ctx context.Context, batch string, p part) error {
	token, err := c.uploadToken(ctx)
	if err != nil {
		return err
	}

	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	if _, err := w.Write(p.ndjson); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/ingest/health-connect", &gz)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("X-OHS-Type", p.recordType)
	req.Header.Set("X-OHS-Day", p.day)
	req.Header.Set("X-OHS-Batch", batch)
	req.Header.Set("X-OHS-Part", strconv.Itoa(p.number))

	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("upload %s %s: %w", p.day, p.recordType, err)
	}
	defer res.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return errUnauthorized
	case res.StatusCode/100 != 2:
		return fmt.Errorf("upload %s %s part %d: %s: %s", p.day, p.recordType, p.number, res.Status, bytes.TrimSpace(msg))
	}
	return nil
}
