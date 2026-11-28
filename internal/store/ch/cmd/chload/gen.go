package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// Data shape (M0-5 card): 1 big project with ~95% of rows, ~100 event names
// with a long tail, ~200k users with power-law activity, 30 days with a
// day/night wave (Asia/Tokyo), 8–12 props per event (string / number / bool /
// nested object), iOS:Android ≈ 6:4, 14 app versions.

const (
	numUsers  = 200_000
	numNames  = 100
	numDays   = 30
	aliasFrac = 3 // users with idx%10 < aliasFrac have anonymous pre-identify events
)

var jst = time.FixedZone("JST", 9*3600)

// rangeEnd is the exclusive end of the generated window: 2026-11-27 00:00 JST.
var rangeEnd = time.Date(2026, 11, 27, 0, 0, 0, 0, jst)
var rangeStart = rangeEnd.AddDate(0, 0, -numDays)

type propType int

const (
	pString propType = iota
	pID              // high-cardinality string
	pInt
	pFloat
	pBool
	pObject
)

type propKey struct {
	name string
	typ  propType
	card int // distinct values for pString
}

type eventDef struct {
	name string
	keys []propKey // includes the common keys
}

var commonKeys = []propKey{
	{"plan", pString, 3},
	{"screen", pString, 40},
	{"is_vip", pBool, 0},
}

var realNames = []string{
	"app_open", "screen_view", "app_background", "editor_open", "clip_import", "clip_trim",
	"timeline_scroll", "preview_play", "export_start", "export_done", "paywall_view", "purchase_start",
	"purchase_done", "template_view", "template_apply", "music_add", "text_add", "sticker_add",
	"filter_apply", "effect_apply", "project_save", "project_delete", "share_tap", "share_done",
	"onboarding_step", "onboarding_done", "settings_open", "rate_prompt", "ad_impression", "$exception",
}

var nouns = []string{"clip", "track", "effect", "filter", "template", "export", "project", "asset", "music", "font", "sticker", "caption", "voice", "canvas"}
var verbs = []string{"tap", "open", "close", "apply", "remove", "fail", "retry", "drag", "pinch"}
var suffixes = []struct {
	s    string
	typ  propType
	card int
}{
	{"id", pID, 0}, {"count", pInt, 0}, {"duration_ms", pFloat, 0}, {"name", pString, 30},
	{"type", pString, 8}, {"index", pInt, 0}, {"size", pInt, 0}, {"quality", pString, 4},
	{"source", pString, 6}, {"result", pString, 3}, {"enabled", pBool, 0},
}
var objectKeys = []string{"utm", "ab", "device_state"}

// buildEvents is deterministic: same defs for every run.
func buildEvents() []eventDef {
	r := rand.New(rand.NewPCG(42, 42))
	var vocab []propKey
	for _, n := range nouns {
		for _, s := range suffixes {
			vocab = append(vocab, propKey{n + "_" + s.s, s.typ, s.card})
		}
	}
	names := append([]string(nil), realNames...)
	for i := 0; len(names) < numNames; i++ {
		names = append(names, nouns[i%len(nouns)]+"_"+verbs[(i/len(nouns))%len(verbs)])
	}
	defs := make([]eventDef, numNames)
	for i, n := range names {
		keys := append([]propKey(nil), commonKeys...)
		want := 8 + r.IntN(5) // 8–12 total
		if r.IntN(10) < 3 {
			keys = append(keys, propKey{objectKeys[r.IntN(len(objectKeys))], pObject, 0})
		}
		for len(keys) < want {
			k := vocab[r.IntN(len(vocab))]
			dup := false
			for _, e := range keys {
				dup = dup || e.name == k.name
			}
			if !dup {
				keys = append(keys, k)
			}
		}
		defs[i] = eventDef{name: n, keys: keys}
	}
	return defs
}

type user struct {
	distinctID string
	anonID     string // "" when the user never had anonymous events
	project    int64
	platform   string
	os         string
	osVersion  string
	appVersion string
	build      string
	device     string
	locale     string
	country    string
	tz         int16
	env        string
}

var appVersions = []string{"2.0.0", "2.1.0", "2.1.1", "2.2.0", "2.3.0", "2.3.1", "2.4.0", "2.5.0", "2.5.1", "1.4.0", "1.4.1", "1.5.0", "1.5.1", "1.6.0"}
var iosModels = []string{"iPhone14,2", "iPhone14,5", "iPhone15,2", "iPhone15,3", "iPhone16,1", "iPhone16,2", "iPhone17,1", "iPhone17,3", "iPad13,18"}
var androidModels = []string{"Pixel 7", "Pixel 8", "SM-S918B", "SM-A546E", "2201117TG", "CPH2581", "SO-51D", "SH-53D"}
var locales = []string{"ja_JP", "ja_JP", "ja_JP", "ja_JP", "en_US", "zh_CN", "zh_TW", "ko_KR"}
var countries = []string{"JP", "JP", "JP", "JP", "US", "CN", "TW", "KR"}

func hash64(seed, i uint64) uint64 {
	x := seed*0x9E3779B97F4A7C15 + i + 1
	x ^= x >> 30
	x *= 0xBF58476D1CE4E5B9
	x ^= x >> 27
	x *= 0x94D049BB133111EB
	x ^= x >> 31
	return x
}

func uuidFrom(a, b uint64) string {
	var u uuid.UUID
	binary.BigEndian.PutUint64(u[:8], a)
	binary.BigEndian.PutUint64(u[8:], b)
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return u.String()
}

func buildUsers() []user {
	us := make([]user, numUsers)
	for i := range us {
		h := hash64(7, uint64(i))
		u := &us[i]
		u.distinctID = uuidFrom(h, hash64(8, uint64(i)))
		if i%10 < aliasFrac {
			u.anonID = "$anon:" + uuidFrom(hash64(9, uint64(i)), hash64(10, uint64(i)))
		}
		// ~95% of rows land in project 1: activity is rank-based, so project is
		// decided by rank, not uniformly.
		u.project = 1
		if i%20 == 19 {
			u.project = 2 + int64(h%5)
		}
		// Newer versions more common: version index skewed to the end.
		vi := len(appVersions) - 1 - int(math.Floor(math.Pow(float64(h%1000)/1000, 2.2)*float64(len(appVersions))))
		u.appVersion = appVersions[vi]
		u.build = strconv.Itoa(300 + vi*4 + int(h>>20)%2)
		if h%10 < 6 {
			u.platform, u.os = "ios", "iOS"
			u.osVersion = []string{"17.7", "18.5", "18.6", "26.0", "26.1"}[(h>>8)%5]
			u.device = iosModels[(h>>12)%uint64(len(iosModels))]
		} else {
			u.platform, u.os = "android", "Android"
			u.osVersion = []string{"12", "13", "14", "15", "16"}[(h>>8)%5]
			u.device = androidModels[(h>>12)%uint64(len(androidModels))]
		}
		li := (h >> 16) % uint64(len(locales))
		u.locale, u.country = locales[li], countries[li]
		u.tz = 540
		if u.country == "US" {
			u.tz = -300
		} else if u.country != "JP" && u.country != "KR" {
			u.tz = 480
		}
		u.env = "production"
		if h%100 == 0 {
			u.env = "debug"
		} else if h%100 == 1 {
			u.env = "staging"
		}
	}
	return us
}

// Row is one generated event in a storage-neutral form.
type Row struct {
	ProjectID  int64
	EventID    string
	TS         time.Time
	ClientTS   time.Time
	ReceivedAt time.Time
	Name       string
	DistinctID string
	SessionID  string
	U          *user
	PropsJSON  []byte            // raw JSON object
	PropsMap   map[string]string // key → raw JSON value text
	Import     string
}

type generator struct {
	r      *rand.Rand
	users  []user
	events []eventDef
	zUser  *rand.Zipf
	zName  *rand.Zipf
	hourW  [24]float64 // cumulative, JST hours
	buf    []byte
}

func newGenerator(seed uint64) *generator {
	r := rand.New(rand.NewPCG(seed, seed^0xdeadbeef))
	g := &generator{r: r, users: buildUsers(), events: buildEvents()}
	// v flattens the head: the top user gets ~0.3% of rows, the median ~30
	// rows over 30M, the tail ~14.
	g.zUser = rand.NewZipf(r, 1.05, 50, numUsers-1)
	g.zName = rand.NewZipf(r, 1.1, 1.5, numNames-1)
	sum := 0.0
	for h := range 24 {
		// Peak ~21:00 JST, trough ~04:00.
		w := 1 + 0.8*math.Sin(2*math.Pi*float64(h-15)/24)
		sum += w
		g.hourW[h] = sum
	}
	for h := range 24 {
		g.hourW[h] /= sum
	}
	return g
}

func (g *generator) hour() int {
	x := g.r.Float64()
	for h, c := range g.hourW {
		if x < c {
			return h
		}
	}
	return 23
}

// next fills row with a fresh event. wantMap/wantJSON pick which props forms
// to build (both may be needed).
func (g *generator) next(row *Row, wantJSON, wantMap bool) {
	u := &g.users[g.zUser.Uint64()]
	ev := &g.events[g.zName.Uint64()]
	day := g.r.IntN(numDays)
	ts := rangeStart.AddDate(0, 0, day).Add(time.Duration(g.hour())*time.Hour +
		time.Duration(g.r.Int64N(int64(time.Hour/time.Millisecond)))*time.Millisecond).UTC()

	row.ProjectID = u.project
	row.EventID = uuidFrom(g.r.Uint64(), g.r.Uint64())
	row.TS, row.ClientTS = ts, ts
	if g.r.IntN(200) == 0 { // clock-corrected record
		row.ClientTS = ts.Add(-time.Duration(15+g.r.IntN(600)) * time.Minute)
	}
	delay := time.Duration(200+g.r.IntN(4000)) * time.Millisecond
	if g.r.IntN(50) == 0 { // offline backlog
		delay = time.Duration(g.r.IntN(48*3600)) * time.Second
	}
	row.ReceivedAt = ts.Add(delay)
	row.Name = ev.name
	row.DistinctID = u.distinctID
	if u.anonID != "" && g.r.IntN(5) == 0 {
		row.DistinctID = u.anonID
	}
	row.SessionID = fmt.Sprintf("%s-%d-%d", u.distinctID[:8], day, ts.Hour()/4)
	row.U = u
	row.Import = ""
	if day < 3 && g.r.IntN(4) == 0 {
		row.Import = "mixpanel"
	}

	b := g.buf[:0]
	if wantJSON {
		b = append(b, '{')
	}
	if wantMap {
		if row.PropsMap == nil {
			row.PropsMap = make(map[string]string, 12)
		}
		clear(row.PropsMap)
	}
	for i, k := range ev.keys {
		vs := len(b)
		if wantJSON {
			if i > 0 {
				b = append(b, ',')
			}
			b = strconv.AppendQuote(b, k.name)
			b = append(b, ':')
			vs = len(b)
		}
		b = g.value(b, k, u)
		if wantMap {
			row.PropsMap[k.name] = string(b[vs:])
		}
		if !wantJSON {
			b = b[:vs]
		}
	}
	if wantJSON {
		b = append(b, '}')
		row.PropsJSON = append(row.PropsJSON[:0], b...)
	}
	g.buf = b
}

var planValues = []string{"free", "free", "free", "free", "free", "free", "free", "pro", "pro", "trial"}

func (g *generator) value(b []byte, k propKey, u *user) []byte {
	switch k.typ {
	case pString:
		if k.name == "plan" {
			return strconv.AppendQuote(b, planValues[g.r.IntN(len(planValues))])
		}
		n := min(int(math.Floor(math.Pow(g.r.Float64(), 2)*float64(k.card))), k.card-1)
		return strconv.AppendQuote(b, k.name+"_"+strconv.Itoa(n))
	case pID:
		return strconv.AppendQuote(b, strconv.FormatUint(g.r.Uint64()>>20, 36))
	case pInt:
		return strconv.AppendInt(b, int64(g.r.IntN(1000)), 10)
	case pFloat:
		return strconv.AppendFloat(b, math.Round(g.r.ExpFloat64()*1500*100)/100, 'f', -1, 64)
	case pBool:
		return strconv.AppendBool(b, g.r.IntN(4) == 0 || (k.name == "is_vip" && u.build[len(u.build)-1] == '1'))
	case pObject:
		switch k.name {
		case "utm":
			b = append(b, `{"source":`...)
			b = strconv.AppendQuote(b, []string{"organic", "twitter", "tiktok", "asa", "google"}[g.r.IntN(5)])
			b = append(b, `,"campaign":`...)
			b = strconv.AppendQuote(b, "c"+strconv.Itoa(g.r.IntN(20)))
			return append(b, '}')
		case "ab":
			b = append(b, `{"exp":"paywall_v`...)
			b = strconv.AppendInt(b, int64(g.r.IntN(3)), 10)
			b = append(b, `","variant":`...)
			b = strconv.AppendQuote(b, []string{"control", "a", "b"}[g.r.IntN(3)])
			return append(b, '}')
		default:
			b = append(b, `{"battery":`...)
			b = strconv.AppendFloat(b, float64(g.r.IntN(100))/100, 'f', -1, 64)
			b = append(b, `,"low_power":`...)
			b = strconv.AppendBool(b, g.r.IntN(5) == 0)
			b = append(b, `,"thermal":`...)
			b = strconv.AppendInt(b, int64(g.r.IntN(4)), 10)
			return append(b, '}')
		}
	}
	return append(b, "null"...)
}
