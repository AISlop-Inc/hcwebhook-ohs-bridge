package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// HC Webhook の docs/webhook.md と SyncManager.kt の buildJsonPayload に沿った本文（Local time 設定）。
const samplePayload = `{
  "timestamp": "2026-12-06T09:00:00.000+09:00",
  "app_version": "1.9.34",
  "timezone": "Asia/Tokyo",
  "steps": [
    {"count": 120, "start_time": "2026-12-06T08:00:00+09:00", "end_time": "2026-12-06T08:01:00+09:00",
     "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "st-1", "start_zone_offset_seconds": 32400, "end_zone_offset_seconds": 32400}}
  ],
  "heart_rate": [
    {"bpm": 61, "time": "2026-12-06T08:00:00+09:00", "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "hr-1", "device": {"manufacturer": "Xiaomi", "model": "Band", "type": 6}}},
    {"bpm": 63, "time": "2026-12-06T08:01:00+09:00", "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "hr-1"}},
    {"time": "2026-12-06T08:02:00+09:00", "avg": 70, "min": 65, "max": 75, "bpm": 70, "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "hr-2"}}
  ],
  "oxygen_saturation": [
    {"time": "2026-12-06T03:00:00+09:00", "avg": 97, "min": 96, "max": 98, "percentage": 97, "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "o2-1", "zone_offset_seconds": 32400}},
    {"time": "2026-12-06T03:01:00+09:00", "avg": 96, "min": 95, "max": 97, "percentage": 96, "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "o2-1", "zone_offset_seconds": 32400}}
  ],
  "sleep": [
    {"session_end_time": "2026-12-06T07:00:00+09:00", "duration_seconds": 25200,
     "stages": [
       {"stage": "4", "start_time": "2026-12-06T00:00:00+09:00", "end_time": "2026-12-06T02:00:00+09:00", "duration_seconds": 7200},
       {"stage": "5", "start_time": "2026-12-06T02:00:00+09:00", "end_time": "2026-12-06T07:00:00+09:00", "duration_seconds": 18000}
     ],
     "metadata": {"data_origin": "com.mi.health", "recording_method": "automatically_recorded", "id": "sl-1", "start_zone_offset_seconds": 32400}}
  ],
  "exercise": [
    {"type": "56", "title": "Run", "start_time": "2026-12-05T20:00:00+09:00", "end_time": "2026-12-05T20:30:00+09:00", "duration_seconds": 1800,
     "metadata": {"data_origin": "com.mi.health", "recording_method": "actively_recorded", "id": "ex-1"}}
  ],
  "speed": [{"time": "2026-12-05T20:10:00+09:00"}],
  "deleted": [{"type": "steps", "id": "st-0"}]
}`

func TestConvert(t *testing.T) {
	lines, skipped, err := convert([]byte(samplePayload))
	if err != nil {
		t.Fatal(err)
	}
	if skipped["speed"] != 1 {
		t.Errorf("skipped = %v, want speed:1", skipped)
	}

	byType := map[string][]line{}
	for _, l := range lines {
		byType[l.recordType] = append(byType[l.recordType], l)
	}

	steps := byType["Steps"]
	if len(steps) != 1 {
		t.Fatalf("Steps = %d", len(steps))
	}
	s := steps[0].body
	if s["count"] != 120.0 || s["startTime"] != "2026-12-05T23:00:00Z" || s["startZoneOffset"] != "+09:00" {
		t.Errorf("steps = %v", s)
	}
	if steps[0].day != "2026-12-06" {
		t.Errorf("steps day = %s", steps[0].day)
	}
	if m := s["metadata"].(map[string]any); m["id"] != "st-1" || m["recordingMethod"] != "automatic" || m["dataOrigin"] != "com.mi.health" {
		t.Errorf("steps metadata = %v", m)
	}

	// 同じ id の 2 点は 1 つの HeartRate に、集計の枠は時刻つきの別 id に。
	hr := byType["HeartRate"]
	if len(hr) != 2 {
		t.Fatalf("HeartRate = %d", len(hr))
	}
	first := hr[0].body
	if n := len(first["samples"].([]map[string]any)); n != 2 {
		t.Errorf("hr-1 samples = %d", n)
	}
	if m := first["metadata"].(map[string]any); m["id"] != "hr-1" || m["device"].(map[string]any)["type"] != "fitness_band" {
		t.Errorf("hr-1 metadata = %v", m)
	}
	if id := hr[1].body["metadata"].(map[string]any)["id"]; id != "hr-2#2026-12-05T23:02:00Z" {
		t.Errorf("aggregate hr id = %v", id)
	}

	o2 := byType["OxygenSaturation"]
	if len(o2) != 2 {
		t.Fatalf("OxygenSaturation = %d", len(o2))
	}
	ids := map[any]bool{}
	for _, l := range o2 {
		ids[l.body["metadata"].(map[string]any)["id"]] = true
		if l.body["zoneOffset"] != "+09:00" {
			t.Errorf("o2 zoneOffset = %v", l.body["zoneOffset"])
		}
	}
	if len(ids) != 2 {
		t.Errorf("o2 ids not distinct: %v", ids)
	}

	sl := byType["SleepSession"]
	if len(sl) != 1 {
		t.Fatalf("SleepSession = %d", len(sl))
	}
	if sl[0].body["startTime"] != "2026-12-05T15:00:00Z" || sl[0].day != "2026-12-06" {
		t.Errorf("sleep = %v day %s", sl[0].body, sl[0].day)
	}
	stages := sl[0].body["stages"].([]map[string]any)
	if stages[0]["stage"] != "light" || stages[1]["stage"] != "deep" {
		t.Errorf("stages = %v", stages)
	}

	ex := byType["ExerciseSession"]
	if len(ex) != 1 || ex[0].body["exerciseType"] != "running" || ex[0].day != "2026-12-05" {
		t.Errorf("exercise = %v", ex)
	}

	del := byType["Deletion"]
	if len(del) != 1 || del[0].body["recordId"] != "st-0" {
		t.Errorf("deletion = %v", del)
	}
}

func TestConvertRejectsNonObject(t *testing.T) {
	if _, _, err := convert([]byte(`[1,2]`)); err == nil {
		t.Fatal("want error")
	}
}

func TestBuildPartsIsDeterministic(t *testing.T) {
	lines, _, err := convert([]byte(samplePayload))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := buildParts(lines)
	b, _ := buildParts(lines)
	if len(a) != len(b) {
		t.Fatal("different part counts")
	}
	seen := map[string]bool{}
	for i := range a {
		if a[i].day != b[i].day || a[i].recordType != b[i].recordType || !bytes.Equal(a[i].ndjson, b[i].ndjson) {
			t.Fatalf("part %d differs", i)
		}
		k := a[i].day + "/" + string(rune('0'+a[i].number))
		if seen[k] {
			t.Fatalf("(day, part) %s reused", k)
		}
		seen[k] = true
	}
}

// fakeOHS は OHS のトークン発行と取り込みを真似る。
type fakeOHS struct {
	mu      sync.Mutex
	minted  int
	uploads []http.Header
	lines   []map[string]any
	reject  bool
}

func (f *fakeOHS) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/users/u1/tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ohs_sk_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.minted++
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "ohs_ut_test", "expires_at": time.Now().Add(time.Hour), "scopes": []string{"upload"},
		})
	})
	mux.HandleFunc("POST /v1/ingest/health-connect", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ohs_ut_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.reject {
			w.WriteHeader(http.StatusConflict)
			return
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Errorf("gzip: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.uploads = append(f.uploads, r.Header.Clone())
		sc := bufio.NewScanner(zr)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Errorf("line: %v", err)
			}
			f.lines = append(f.lines, m)
		}
		_, _ = io.WriteString(w, `{"accepted":true}`)
	})
	return mux
}

func newBridge(t *testing.T, f *fakeOHS) http.Handler {
	ohs := httptest.NewServer(f.handler(t))
	t.Cleanup(ohs.Close)
	client := &ohsClient{baseURL: ohs.URL, tenantKey: "ohs_sk_test", userID: "u1", http: ohs.Client()}
	return ingestHandler(client, 1<<20, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestIngestHandler(t *testing.T) {
	f := &fakeOHS{}
	h := newBridge(t, f)

	for range 2 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ingest", strings.NewReader(samplePayload)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %s", rec.Code, rec.Body)
		}
	}

	if f.minted != 1 {
		t.Errorf("tokens minted = %d, want 1 (cached)", f.minted)
	}
	if len(f.uploads) == 0 {
		t.Fatal("no uploads")
	}
	for _, h := range f.uploads {
		for _, k := range []string{"X-OHS-Type", "X-OHS-Day", "X-OHS-Batch", "X-OHS-Part"} {
			if h.Get(k) == "" {
				t.Errorf("missing %s", k)
			}
		}
		if !strings.HasPrefix(h.Get("X-OHS-Batch"), "hcw-") {
			t.Errorf("batch = %s", h.Get("X-OHS-Batch"))
		}
	}
	// 2 回送ったので、同じバッチ・同じパートが 2 回ずつ届く（OHS 側で duplicate になる）。
	half := len(f.uploads) / 2
	for i := range half {
		if f.uploads[i].Get("X-OHS-Batch") != f.uploads[i+half].Get("X-OHS-Batch") ||
			f.uploads[i].Get("X-OHS-Part") != f.uploads[i+half].Get("X-OHS-Part") {
			t.Errorf("resend %d used a different key", i)
		}
	}
}

func TestIngestHandlerUpstreamError(t *testing.T) {
	f := &fakeOHS{reject: true}
	h := newBridge(t, f)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ingest", strings.NewReader(samplePayload)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
}

func TestIngestHandlerTestPayloadIsNotUploaded(t *testing.T) {
	f := &fakeOHS{}
	h := newBridge(t, f)
	body := strings.Replace(samplePayload, `"timezone": "Asia/Tokyo",`, `"timezone": "Asia/Tokyo", "test": true,`, 1)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ingest", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"test":true`) {
		t.Errorf("body = %s", rec.Body)
	}
	if f.minted != 0 || len(f.uploads) != 0 {
		t.Errorf("test payload reached OHS: minted %d uploads %d", f.minted, len(f.uploads))
	}
}

func TestIngestHandlerBadJSON(t *testing.T) {
	h := newBridge(t, &fakeOHS{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ingest", strings.NewReader("nope")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
