package web

import (
	_ "embed"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
)

// Input is everything the mapping needs about one request. It carries the
// visitor hash, never the address.
type Input struct {
	ProjectID int64
	Now       time.Time
	Visitor   string // VisitorID
	VisitID   string // events only
	UA        string
	Country   string // already gated by the project's geo setting
	Payload   Payload
}

// EventRecord maps a "type":"event" payload to the analytics queue record
// (D29): $pageview without a name, else the custom event name; platform web,
// environment production; id = a new UUID, ts = receive time.
func EventRecord(in Input) (analytics.Record, error) {
	p := in.Payload
	pg, err := ParsePage(p)
	if err != nil {
		return analytics.Record{}, err
	}
	data, err := DecodeData(p.Data)
	if err != nil {
		return analytics.Record{}, err
	}
	c := ParseUA(in.UA, p.Screen)
	props := Props(pg, c, p.Screen, p.Language, p.Tag, data)
	rec := base(in, analytics.KindTrack)
	rec.Name = EventName(p.Name)
	rec.DistinctID = in.Visitor
	rec.SessionID = in.VisitID
	rec.Props = props
	rec.OS = c.OS
	rec.Locale = truncRunes(strings.TrimSpace(p.Language), MaxLanguage)
	return rec, nil
}

// IdentifyRecords maps "type":"identify". With an id: an identify record
// that merges the visitor into that id (people pipeline, alias). With data:
// a people_set on the id (or on the visitor when there is no id).
func IdentifyRecords(in Input) ([]analytics.Record, error) {
	data, err := DecodeData(in.Payload.Data)
	if err != nil {
		return nil, err
	}
	id := truncRunes(strings.TrimSpace(in.Payload.ID), MaxDistinct)
	delete(data, "id") // umami.identify({id, …}) puts the id inside data too
	var out []analytics.Record
	target := in.Visitor
	if id != "" && id != in.Visitor {
		r := base(in, analytics.KindIdentify)
		r.DistinctID, r.AnonID = id, in.Visitor
		out = append(out, r)
		target = id
	}
	if len(data) > 0 {
		r := base(in, analytics.KindPeopleSet)
		r.DistinctID, r.Props = target, data
		out = append(out, r)
	}
	return out, nil
}

func base(in Input, kind analytics.Kind) analytics.Record {
	ms := in.Now.UnixMilli()
	id := uuid.NewString()
	return analytics.Record{
		V: analytics.Version, Kind: kind, ProjectID: in.ProjectID, ID: id,
		TS: ms, ClientTS: ms, ReceivedAt: ms, BatchID: id,
		Platform: "web", Env: "production", SDK: SDK, Country: in.Country,
	}
}

//go:embed script.js
var scriptJS []byte

// ScriptJS is the tracker served at /script.js.
func ScriptJS() []byte { return scriptJS }

func serveScript(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Type", "application/javascript; charset=utf-8")
	hd.Set("Cache-Control", "public, max-age=3600")
	hd.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "script.js", startTime, strings.NewReader(string(scriptJS)))
}

// startTime is the Last-Modified of the embedded script (process start).
var startTime = time.Now()
