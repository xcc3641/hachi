// Package importer brings history from other analytics tools into hachi's
// ClickHouse `events` (M5-2). Mixpanel: the daily raw Parquet files that
// data-lake already keeps (data/mixpanel/raw/raw_YYYY-MM-DD.parquet).
// Mapping rules, event ids and identity handling are in this file.
package importer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/store/ch"
)

// SourceMixpanel is events.import_source for Mixpanel history.
const SourceMixpanel = "mixpanel"

// RulesVersion changes whenever the mapping below changes what lands in a
// row. It is part of the checkpoint fingerprint, so a new build re-imports
// files that were imported under older rules (same event_id: the re-import
// replaces the old rows).
const RulesVersion = 1

// MaxPropsBytes is the largest `properties` text imported; bigger rows are
// skipped (the /v1/batch line limit, D3).
const MaxPropsBytes = 64 << 10

// Skip reasons (stable words; they appear in stats and docs).
const (
	SkipUnmapped  = "unmapped_project"
	SkipBadJSON   = "bad_json"
	SkipTooLarge  = "too_large"
	SkipNoTime    = "no_time"
	SkipNoName    = "no_name"
	SkipDuplicate = "duplicate_id"
	SkipIdentity  = "identity_event"
)

// RawRow is one row of a lake Mixpanel file (RAW_SCHEMA; every column optional).
type RawRow struct {
	Date        *int32  `parquet:"date,date"`
	Time        *int64  `parquet:"time,timestamp(millisecond)"`
	ProjectID   *int64  `parquet:"project_id"`
	ProjectName *string `parquet:"project_name"`
	DistinctID  *string `parquet:"distinct_id"`
	EventName   *string `parquet:"event_name"`
	Properties  *string `parquet:"properties"`
}

// Target is the hachi project a Mixpanel project maps to.
type Target struct {
	ID      int64
	Slug    string
	Variant string // App variant the rows belong to (D34; --map name=slug:variant)
}

// Mapper turns lake rows into events rows. Targets is keyed by the Mixpanel
// project id (decimal) or project_name; the id wins when both match.
type Mapper struct {
	Targets     map[string]Target
	KeepCountry bool // mp_country_code → country (hachi stores no geo by default)
}

// Identity is what a row says about who is who (docs: 身份).
type Identity struct {
	// AnonDevice is set when the row's distinct_id is a Mixpanel device id
	// ("$device:<id>"): the row was sent before identify.
	AnonDevice string
	// Device / User are set on identified rows that carry both $device_id
	// and $user_id (Mixpanel simplified ID merge): Device belongs to User.
	Device, User string
	// AliasAnon → AliasTo comes from an explicit $identify / $create_alias.
	AliasAnon, AliasTo string
}

// Mapped is the outcome for one row: Skip != "" means it is not imported.
type Mapped struct {
	Row      ch.EventRow
	Skip     string
	Project  string // Mixpanel project label (name, or id when unnamed)
	Identity Identity
	Keys     []string // top-level property keys as Mixpanel sent them
}

// devicePrefix is how Mixpanel's SDKs spell a not-yet-identified distinct_id.
const devicePrefix = "$device:"

// promoted / dropped keys. Everything else stays in props unchanged, except
// unknown "mp_" and "$mp_" keys (Mixpanel bookkeeping), which are dropped.
var droppedKeys = map[string]bool{
	// Mixpanel's copies of row columns / ids.
	"time": true, "distinct_id": true, "$insert_id": true, "$device_id": true, "$user_id": true,
	"$had_persisted_distinct_id": true,
	// Duplicates of promoted values (Android SDK sends both spellings).
	"$app_release": true, "$app_version": true,
	// Device hardware / network: hachi's SDK does not collect these
	// ($manufacturer is kept, renamed to manufacturer; see Map).
	"$manufacturer": true, "$brand": true, "$carrier": true, "$wifi": true, "$radio": true,
	"$bluetooth_version": true, "$bluetooth_enabled": true, "$has_nfc": true, "$has_telephone": true,
	"$screen_width": true, "$screen_height": true, "$screen_dpi": true,
	// Geo (hachi stores none by default; mp_country_code is handled below).
	"$city": true, "$region": true, "mp_country_code": true,
	// SDK / ingestion bookkeeping.
	"mp_lib": true, "$lib_version": true, "mp_processing_time_ms": true, "$mp_api_endpoint": true,
	"$mp_api_timestamp_ms": true, "$mp_event_size": true, "$mp_raw_user_agent": true, "$mp_actor_type": true,
}

// keepProp reports whether a Mixpanel property key stays in props.
func keepProp(k string) bool {
	if droppedKeys[k] || promotedKeys[k] {
		return false
	}
	return !strings.HasPrefix(k, "mp_") && !strings.HasPrefix(k, "$mp_")
}

var promotedKeys = map[string]bool{
	"$os": true, "$os_version": true, "$app_version_string": true, "$app_build_number": true, "$model": true,
}

// eventNS is the UUIDv5 namespace of imported Mixpanel event ids.
var eventNS = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://hachi.dev/import/mixpanel"))

// Map converts one row. It never fails: rows that cannot be imported come
// back with Skip set.
func (m *Mapper) Map(r RawRow) Mapped {
	var out Mapped
	mpID := ""
	if r.ProjectID != nil {
		mpID = strconv.FormatInt(*r.ProjectID, 10)
	}
	name := str(r.ProjectName)
	out.Project = name
	if out.Project == "" {
		out.Project = mpID
	}

	t, ok := m.Targets[mpID]
	if !ok || mpID == "" {
		t, ok = m.Targets[name]
	}
	if !ok || (mpID == "" && name == "") {
		out.Skip = SkipUnmapped
		return out
	}

	text := str(r.Properties)
	if len(text) > MaxPropsBytes {
		out.Skip = SkipTooLarge
		return out
	}
	props, err := parseObject(text)
	if err != nil {
		out.Skip = SkipBadJSON
		return out
	}
	out.Keys = make([]string, 0, len(props))
	for k := range props {
		out.Keys = append(out.Keys, k)
	}

	var tsMs int64
	switch {
	case r.Time != nil:
		tsMs = *r.Time
	default:
		// The lake always fills `time`; fall back to properties.time (seconds).
		if n, err := strconv.ParseFloat(strings.TrimSpace(string(props["time"])), 64); err == nil && n > 0 {
			tsMs = int64(n * 1000)
		} else {
			out.Skip = SkipNoTime
			return out
		}
	}
	event := str(r.EventName)
	if event == "" {
		out.Skip = SkipNoName
		return out
	}
	distinct := str(r.DistinctID)

	ts := time.UnixMilli(tsMs).UTC()
	insertID := jsonString(props["$insert_id"])
	var id uuid.UUID
	if insertID != "" {
		id = uuid.NewSHA1(eventNS, []byte(strings.Join([]string{"i", mpOrName(mpID, name), insertID, event, strconv.FormatInt(tsMs, 10)}, "\x1f")))
	} else {
		id = uuid.NewSHA1(eventNS, []byte(strings.Join([]string{"h", mpOrName(mpID, name), distinct, strconv.FormatInt(tsMs, 10), event, canonicalHash(props)}, "\x1f")))
	}

	// Identity.
	if strings.HasPrefix(distinct, devicePrefix) && len(distinct) > len(devicePrefix) {
		out.Identity.AnonDevice = distinct[len(devicePrefix):]
	}
	if dev, user := jsonString(props["$device_id"]), jsonString(props["$user_id"]); dev != "" && user != "" && user == distinct {
		out.Identity.Device, out.Identity.User = dev, user
	}
	switch event {
	case "$identify":
		anon := jsonString(props["$anon_distinct_id"])
		to := jsonString(props["$identified_id"])
		if to == "" {
			to = distinct
		}
		out.Identity.AliasAnon, out.Identity.AliasTo = anon, to
		out.Skip = SkipIdentity
	case "$create_alias":
		out.Identity.AliasAnon, out.Identity.AliasTo = jsonString(props["alias"]), distinct
		out.Skip = SkipIdentity
	case "$merge":
		out.Skip = SkipIdentity // which side survives is not in the event; no alias
	}

	osName := jsonString(props["$os"])
	row := ch.EventRow{
		ProjectID:    t.ID,
		EventID:      id.String(),
		TS:           ts,
		ClientTS:     ts,
		ReceivedAt:   ts, // deterministic: a re-run writes the same version
		Name:         event,
		DistinctID:   distinct,
		Platform:     platformFor(textOnly(props["platform"]), osName),
		OS:           osName,
		OSVersion:    jsonString(props["$os_version"]),
		AppVersion:   firstNonEmpty(jsonString(props["$app_version_string"]), jsonString(props["$app_version"])),
		Build:        firstNonEmpty(jsonString(props["$app_build_number"]), jsonString(props["$app_release"])),
		DeviceModel:  jsonString(props["$model"]),
		Environment:  "production",
		SDK:          sdkOf(jsonString(props["mp_lib"]), jsonString(props["$lib_version"])),
		ImportSource: SourceMixpanel,
		Variant:      t.Variant,
	}
	if m.KeepCountry {
		row.Country = jsonString(props["mp_country_code"])
	}
	manufacturer, hasManufacturer := props["$manufacturer"]
	for k := range props {
		if !keepProp(k) {
			delete(props, k)
		}
	}
	if _, taken := props["manufacturer"]; hasManufacturer && !taken {
		props["manufacturer"] = manufacturer
	}
	row.Props = encodeObject(props)
	out.Row = row
	return out
}

// platformOf maps the app's own "platform" property, else Mixpanel's $os,
// to hachi's platform words (ios | android | macos). The app's value wins:
// an iPad app on a Mac reports $os = macOS but platform = ios, which is what
// the hachi SDK reports too.
// platformFor is the app's own "platform" property when it names a
// platform, else $os. The property wins because an iPad app on a Mac
// reports $os macOS; it is ignored when it holds something else, as in an
// app that uses "platform" for the share target ("zhihu", "twitter").
func platformFor(app, os string) string {
	switch strings.ToLower(app) {
	case "ios", "ipados", "android", "macos", "mac os x", "windows", "linux", "web":
		return platformOf(app)
	}
	return platformOf(os)
}

func platformOf(os string) string {
	switch strings.ToLower(os) {
	case "":
		return ""
	case "ios", "ipados":
		return "ios"
	case "android":
		return "android"
	case "macos", "mac os x":
		return "macos"
	default:
		return strings.ToLower(os)
	}
}

func sdkOf(lib, version string) string {
	if version == "" {
		return ""
	}
	if lib == "" {
		lib = "flutter"
	}
	return "mixpanel_" + lib + "/" + version
}

// parseObject decodes a JSON object keeping every value's text as sent, so
// big integers keep their digits. "" and "null" are an empty object.
func parseObject(s string) (map[string]json.RawMessage, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return map[string]json.RawMessage{}, nil
	}
	if s[0] != '{' {
		return nil, errNotObject
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	return m, nil
}

type importError string

func (e importError) Error() string { return string(e) }

const errNotObject = importError("properties is not a JSON object")

// encodeObject writes props with sorted keys and values compacted (not
// HTML-escaped). An empty object is "{}".
func encodeObject(m map[string]json.RawMessage) string {
	if len(m) == 0 {
		return "{}"
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return "{}" // unreachable: every value was valid JSON when parsed
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// canonicalHash hashes the property object independent of key order at any
// depth (numbers keep their digits).
func canonicalHash(m map[string]json.RawMessage) string {
	canon := make(map[string]any, len(m))
	for k, v := range m {
		d := json.NewDecoder(bytes.NewReader(v))
		d.UseNumber()
		var x any
		if err := d.Decode(&x); err != nil {
			x = string(v)
		}
		canon[k] = x
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(canon) // map keys are sorted at every level
	sum := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(sum[:])
}

// jsonString returns a JSON string value, or a number / bool as its text;
// "" for anything else.
func jsonString(v json.RawMessage) string {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return ""
	}
	switch v[0] {
	case '"':
		var s string
		if json.Unmarshal(v, &s) == nil {
			return s
		}
		return ""
	case 'n', '{', '[':
		return ""
	default:
		return string(v)
	}
}

// textOnly is jsonString for JSON strings only; numbers, bools etc. → "".
func textOnly(v json.RawMessage) string {
	if v = bytes.TrimSpace(v); len(v) == 0 || v[0] != '"' {
		return ""
	}
	return jsonString(v)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func mpOrName(id, name string) string {
	if id != "" {
		return id
	}
	return "name:" + name
}
