package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"
)

// HC Webhook（https://github.com/mcnaveen/health-connect-webhook）の JSON を、
// OHS の Health Connect 取り込み（docs/connectors/health-connect.md）の 1 行 1 レコードに変える。

// hcMeta は HC Webhook の metadata（SyncManager.kt の putRecordMetadata）。
type hcMeta struct {
	DataOrigin             string    `json:"data_origin"`
	RecordingMethod        string    `json:"recording_method"`
	ID                     string    `json:"id"`
	ClientRecordID         string    `json:"client_record_id"`
	LastModifiedTime       string    `json:"last_modified_time"`
	ZoneOffsetSeconds      *int      `json:"zone_offset_seconds"`
	StartZoneOffsetSeconds *int      `json:"start_zone_offset_seconds"`
	EndZoneOffsetSeconds   *int      `json:"end_zone_offset_seconds"`
	Device                 *hcDevice `json:"device"`
}

type hcDevice struct {
	Manufacturer string          `json:"manufacturer"`
	Model        string          `json:"model"`
	Type         json.RawMessage `json:"type"`
}

// hcItem は配列の 1 要素。型ごとに使う項目が違うので、まとめて受ける。
type hcItem struct {
	Metadata *hcMeta `json:"metadata"`

	Time      string `json:"time"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`

	// 集計（N 分）の形かどうかは avg の有無で見分ける（docs/webhook.md）。
	Avg *float64 `json:"avg"`

	Count       *float64 `json:"count"`
	BPM         *float64 `json:"bpm"`
	RMSSDMillis *float64 `json:"rmssd_millis"`
	Percentage  *float64 `json:"percentage"`
	Rate        *float64 `json:"rate"`
	Meters      *float64 `json:"meters"`
	Calories    *float64 `json:"calories"`
	Kilograms   *float64 `json:"kilograms"`
	Celsius     *float64 `json:"celsius"`
	Liters      *float64 `json:"liters"`
	Systolic    *float64 `json:"systolic"`
	Diastolic   *float64 `json:"diastolic"`
	MmolPerL    *float64 `json:"mmol_per_liter"`

	// sleep
	SessionEndTime  string    `json:"session_end_time"`
	DurationSeconds *int64    `json:"duration_seconds"`
	Stages          []hcStage `json:"stages"`

	// exercise
	Type  json.RawMessage `json:"type"`
	Title string          `json:"title"`
}

type hcStage struct {
	Stage     json.RawMessage `json:"stage"`
	StartTime string          `json:"start_time"`
	EndTime   string          `json:"end_time"`
}

type hcDeleted struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// line は OHS に送る 1 レコード。day は X-OHS-Day に使う、レコードの現地の日付。
type line struct {
	day        string
	recordType string
	body       map[string]any
}

// 変換する配列のキーと、OHS の recordType。ここにない配列（速度・ケイデンス・標高など）は送らない。
var supported = map[string]string{
	"steps":                  "Steps",
	"heart_rate":             "HeartRate",
	"heart_rate_variability": "HeartRateVariabilityRmssd",
	"resting_heart_rate":     "RestingHeartRate",
	"oxygen_saturation":      "OxygenSaturation",
	"respiratory_rate":       "RespiratoryRate",
	"distance":               "Distance",
	"active_calories":        "ActiveCaloriesBurned",
	"total_calories":         "TotalCaloriesBurned",
	"weight":                 "Weight",
	"body_temperature":       "BodyTemperature",
	"blood_pressure":         "BloodPressure",
	"blood_glucose":          "BloodGlucose",
	"hydration":              "Hydration",
	"sleep":                  "SleepSession",
	"exercise":               "ExerciseSession",
}

// SleepSessionRecord.STAGE_TYPE_*（HC Webhook は数値を toString() で送る）。
var sleepStages = map[int]string{
	0: "unknown", 1: "awake", 2: "sleeping", 3: "out_of_bed",
	4: "light", 5: "deep", 6: "rem", 7: "awake_in_bed",
}

// ExerciseSessionRecord.EXERCISE_TYPE_*。
var exerciseTypes = map[int]string{
	0: "other_workout", 2: "badminton", 4: "baseball", 5: "basketball", 8: "biking",
	9: "biking_stationary", 10: "boot_camp", 11: "boxing", 13: "calisthenics", 14: "cricket",
	16: "dancing", 25: "elliptical", 26: "exercise_class", 27: "fencing",
	28: "football_american", 29: "football_australian", 31: "frisbee_disc", 32: "golf",
	33: "guided_breathing", 34: "gymnastics", 35: "handball",
	36: "high_intensity_interval_training", 37: "hiking", 38: "ice_hockey", 39: "ice_skating",
	44: "martial_arts", 46: "paddling", 47: "paragliding", 48: "pilates", 50: "racquetball",
	51: "rock_climbing", 52: "roller_hockey", 53: "rowing", 54: "rowing_machine", 55: "rugby",
	56: "running", 57: "running_treadmill", 58: "sailing", 59: "scuba_diving", 60: "skating",
	61: "skiing", 62: "snowboarding", 63: "snowshoeing", 64: "soccer", 65: "softball",
	66: "squash", 68: "stair_climbing", 69: "stair_climbing_machine", 70: "strength_training",
	71: "stretching", 72: "surfing", 73: "swimming_open_water", 74: "swimming_pool",
	75: "table_tennis", 76: "tennis", 78: "volleyball", 79: "walking", 80: "water_polo",
	81: "weightlifting", 82: "wheelchair", 83: "yoga",
}

// Device.TYPE_*。
var deviceTypes = map[int]string{
	0: "unknown", 1: "watch", 2: "phone", 3: "scale", 4: "ring",
	5: "head_mounted", 6: "fitness_band", 7: "chest_strap", 8: "smart_display",
}

var recordingMethods = map[string]string{
	"actively_recorded":      "active",
	"automatically_recorded": "automatic",
	"manual_entry":           "manual",
	"unknown":                "unknown",
}

// convert は HC Webhook の本文を OHS の行に変える。分からない配列は数えて返す。
func convert(body []byte) ([]line, map[string]int, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, nil, fmt.Errorf("payload is not a JSON object: %w", err)
	}

	var lines []line
	skipped := map[string]int{}

	keys := make([]string, 0, len(root))
	for k := range root {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		switch key {
		case "timestamp", "app_version", "timezone", "test":
			continue
		case "deleted":
			ls, err := convertDeleted(root[key], root["timestamp"])
			if err != nil {
				return nil, nil, err
			}
			lines = append(lines, ls...)
			continue
		}

		recordType, ok := supported[key]
		if !ok {
			var arr []json.RawMessage
			if json.Unmarshal(root[key], &arr) == nil {
				skipped[key] += len(arr)
			}
			continue
		}

		var items []hcItem
		if err := json.Unmarshal(root[key], &items); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", key, err)
		}
		ls, err := convertItems(key, recordType, items)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", key, err)
		}
		lines = append(lines, ls...)
	}
	return lines, skipped, nil
}

func convertItems(key, recordType string, items []hcItem) ([]line, error) {
	// 同じ id が 1 回の送信に何度も出るのは、N 分の集計や細切れの区間。
	// OHS は「id が同じで開始が動いたレコード」を置き換えるので、そのままだと互いに消し合う。
	seen := map[string]int{}
	for _, it := range items {
		if it.Metadata != nil && it.Metadata.ID != "" {
			seen[it.Metadata.ID]++
		}
	}

	if key == "heart_rate" {
		return convertHeartRate(items, seen)
	}

	out := make([]line, 0, len(items))
	for _, it := range items {
		l, err := convertOne(key, recordType, it, seen)
		if err != nil {
			return nil, err
		}
		if l != nil {
			out = append(out, *l)
		}
	}
	return out, nil
}

func convertOne(key, recordType string, it hcItem, seen map[string]int) (*line, error) {
	rec := map[string]any{"recordType": recordType}
	var start time.Time
	var offset *int

	switch key {
	case "sleep":
		end, err := parseTime(it.SessionEndTime)
		if err != nil {
			return nil, err
		}
		start = end
		if it.DurationSeconds != nil {
			start = end.Add(-time.Duration(*it.DurationSeconds) * time.Second)
		}
		stages := make([]map[string]any, 0, len(it.Stages))
		for _, s := range it.Stages {
			ss, err := parseTime(s.StartTime)
			if err != nil {
				return nil, err
			}
			se, err := parseTime(s.EndTime)
			if err != nil {
				return nil, err
			}
			if ss.Before(start) {
				start = ss
			}
			stages = append(stages, map[string]any{
				"startTime": utc(ss), "endTime": utc(se), "stage": enumName(s.Stage, sleepStages),
			})
		}
		offset = intervalOffset(it.Metadata, start, it.SessionEndTime)
		setInterval(rec, start, end, offset, it.Metadata)
		rec["stages"] = stages

	case "exercise":
		s, e, err := parseInterval(it)
		if err != nil {
			return nil, err
		}
		start = s
		offset = intervalOffset(it.Metadata, s, it.StartTime)
		setInterval(rec, s, e, offset, it.Metadata)
		rec["exerciseType"] = enumName(it.Type, exerciseTypes)
		if it.Title != "" {
			rec["title"] = it.Title
		}

	case "steps", "distance", "active_calories", "total_calories", "hydration":
		s, e, err := parseInterval(it)
		if err != nil {
			return nil, err
		}
		start = s
		offset = intervalOffset(it.Metadata, s, it.StartTime)
		setInterval(rec, s, e, offset, it.Metadata)
		switch key {
		case "steps":
			rec["count"] = num(it.Count)
		case "distance":
			rec["distanceMeters"] = num(it.Meters)
		case "active_calories", "total_calories":
			rec["energyKilocalories"] = num(it.Calories)
		case "hydration":
			rec["volumeLiters"] = num(it.Liters)
		}

	default: // 瞬間のレコード
		t, err := parseTime(it.Time)
		if err != nil {
			return nil, err
		}
		start = t
		offset = instantOffset(it.Metadata, it.Time)
		rec["time"] = utc(t)
		if offset != nil {
			rec["zoneOffset"] = formatOffset(*offset)
		}
		switch key {
		case "heart_rate_variability":
			rec["heartRateVariabilityMillis"] = num(it.RMSSDMillis)
		case "resting_heart_rate":
			rec["beatsPerMinute"] = num(it.BPM)
		case "oxygen_saturation":
			rec["percentage"] = num(it.Percentage)
		case "respiratory_rate":
			rec["rate"] = num(it.Rate)
		case "weight":
			rec["weightKilograms"] = num(it.Kilograms)
		case "body_temperature":
			rec["temperatureCelsius"] = num(it.Celsius)
		case "blood_pressure":
			rec["systolicMillimetersOfMercury"] = num(it.Systolic)
			rec["diastolicMillimetersOfMercury"] = num(it.Diastolic)
		case "blood_glucose":
			rec["levelMillimolesPerLiter"] = num(it.MmolPerL)
		}
	}

	rec["metadata"] = metadata(key, it, start, seen)
	return &line{day: localDay(start, offset), recordType: recordType, body: rec}, nil
}

// convertHeartRate は心拍の点を、元の Health Connect レコード（id）ごとに 1 つの HeartRate にまとめる。
func convertHeartRate(items []hcItem, seen map[string]int) ([]line, error) {
	type group struct {
		first   hcItem
		start   time.Time
		end     time.Time
		offset  *int
		samples []map[string]any
	}
	groups := map[string]*group{}
	var order []string

	for _, it := range items {
		t, err := parseTime(it.Time)
		if err != nil {
			return nil, err
		}
		id := recordID("heart_rate", it, t, nil)
		if it.Avg != nil || id == "" {
			// 集計の枠は時刻ごとに別のレコードにする。
			id = recordID("heart_rate", it, t, map[string]int{})
		}
		g, ok := groups[id]
		if !ok {
			g = &group{first: it, start: t, end: t, offset: instantOffset(it.Metadata, it.Time)}
			groups[id] = g
			order = append(order, id)
		}
		if t.Before(g.start) {
			g.start = t
		}
		if t.After(g.end) {
			g.end = t
		}
		g.samples = append(g.samples, map[string]any{"time": utc(t), "beatsPerMinute": num(it.BPM)})
	}

	out := make([]line, 0, len(order))
	for _, id := range order {
		g := groups[id]
		sort.Slice(g.samples, func(i, j int) bool {
			return g.samples[i]["time"].(string) < g.samples[j]["time"].(string)
		})
		rec := map[string]any{"recordType": "HeartRate", "samples": g.samples}
		setInterval(rec, g.start, g.end, g.offset, nil)
		if g.offset != nil {
			rec["startZoneOffset"] = formatOffset(*g.offset)
			rec["endZoneOffset"] = formatOffset(*g.offset)
		}
		m := baseMetadata(g.first.Metadata)
		m["id"] = id
		rec["metadata"] = m
		out = append(out, line{day: localDay(g.start, g.offset), recordType: "HeartRate", body: rec})
	}
	return out, nil
}

func convertDeleted(raw, ts json.RawMessage) ([]line, error) {
	var dels []hcDeleted
	if err := json.Unmarshal(raw, &dels); err != nil {
		return nil, fmt.Errorf("deleted: %w", err)
	}
	day := time.Now().UTC().Format("2006-01-02")
	var tss string
	if json.Unmarshal(ts, &tss) == nil {
		if t, err := parseTime(tss); err == nil {
			day = t.UTC().Format("2006-01-02")
		}
	}
	out := make([]line, 0, len(dels))
	for _, d := range dels {
		if d.ID == "" {
			continue
		}
		out = append(out, line{day: day, recordType: "Deletion", body: map[string]any{"recordType": "Deletion", "recordId": d.ID}})
	}
	return out, nil
}

// recordID は OHS に送る metadata.id。Health Connect の id をそのまま使い、
// 集計の枠・id なし・1 回の送信で重なる id のときだけ、開始時刻を足して別のレコードにする。
// その場合は HC Webhook の deleted（元の id）では消えない。
func recordID(key string, it hcItem, start time.Time, seen map[string]int) string {
	id := ""
	if it.Metadata != nil {
		id = it.Metadata.ID
	}
	if seen == nil {
		return id
	}
	if id == "" {
		return "hcw-" + key + "-" + utc(start)
	}
	if it.Avg != nil || seen[id] > 1 {
		return id + "#" + utc(start)
	}
	return id
}

func metadata(key string, it hcItem, start time.Time, seen map[string]int) map[string]any {
	m := baseMetadata(it.Metadata)
	m["id"] = recordID(key, it, start, seen)
	return m
}

func baseMetadata(meta *hcMeta) map[string]any {
	m := map[string]any{}
	if meta == nil {
		return m
	}
	if meta.DataOrigin != "" {
		m["dataOrigin"] = meta.DataOrigin
	}
	if rm, ok := recordingMethods[meta.RecordingMethod]; ok {
		m["recordingMethod"] = rm
	}
	if meta.ClientRecordID != "" {
		m["clientRecordId"] = meta.ClientRecordID
	}
	if t, err := parseTime(meta.LastModifiedTime); err == nil {
		m["lastModifiedTime"] = utc(t)
	}
	if d := meta.Device; d != nil {
		dev := map[string]any{}
		if d.Manufacturer != "" {
			dev["manufacturer"] = d.Manufacturer
		}
		if d.Model != "" {
			dev["model"] = d.Model
		}
		if len(d.Type) > 0 {
			dev["type"] = enumName(d.Type, deviceTypes)
		}
		if len(dev) > 0 {
			m["device"] = dev
		}
	}
	return m
}

func setInterval(rec map[string]any, start, end time.Time, offset *int, meta *hcMeta) {
	rec["startTime"] = utc(start)
	rec["endTime"] = utc(end)
	if offset != nil {
		rec["startZoneOffset"] = formatOffset(*offset)
		endOff := *offset
		if meta != nil && meta.EndZoneOffsetSeconds != nil {
			endOff = *meta.EndZoneOffsetSeconds
		}
		rec["endZoneOffset"] = formatOffset(endOff)
	}
}

func parseInterval(it hcItem) (time.Time, time.Time, error) {
	s, err := parseTime(it.StartTime)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	e, err := parseTime(it.EndTime)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return s, e, nil
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("missing time")
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("bad time %q: %w", s, err)
	}
	return t, nil
}

func utc(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// instantOffset は記録時の UTC オフセット（秒）。metadata になければ、時刻の文字列のオフセットを使う
// （HC Webhook の「Local time」設定のとき。UTC 設定だと分からないので付けない）。
func instantOffset(meta *hcMeta, raw string) *int {
	if meta != nil && meta.ZoneOffsetSeconds != nil {
		return meta.ZoneOffsetSeconds
	}
	return offsetFromString(raw)
}

func intervalOffset(meta *hcMeta, _ time.Time, raw string) *int {
	if meta != nil && meta.StartZoneOffsetSeconds != nil {
		return meta.StartZoneOffsetSeconds
	}
	return offsetFromString(raw)
}

func offsetFromString(raw string) *int {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	if len(raw) > 0 && raw[len(raw)-1] == 'Z' {
		return nil
	}
	_, off := t.Zone()
	return &off
}

func formatOffset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign = "-"
		sec = -sec
	}
	return fmt.Sprintf("%s%02d:%02d", sign, sec/3600, (sec%3600)/60)
}

func localDay(t time.Time, offset *int) string {
	if offset != nil {
		t = t.In(time.FixedZone("", *offset))
	} else {
		t = t.UTC()
	}
	return t.Format("2006-01-02")
}

// enumName は数値（"5" や 5）なら表で名前に変え、すでに名前ならそのまま小文字で返す。
func enumName(raw json.RawMessage, names map[int]string) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var n float64
		if json.Unmarshal(raw, &n) != nil {
			return "unknown"
		}
		s = strconv.Itoa(int(n))
	}
	if n, err := strconv.Atoi(s); err == nil {
		if name, ok := names[n]; ok {
			return name
		}
		return "unknown"
	}
	return lower(s)
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func num(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
