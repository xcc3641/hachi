package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func init() { samplePaths[api.PathQueryWeb] = "web" }

// TestQueryWebGolden: --json is the server body byte for byte; the request
// sent and the text output are pinned.
func TestQueryWebGolden(t *testing.T) {
	fs := newFakeServer(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "clipapp-web"})
	args := []string{"web", "--from", "2026-11-21", "--to", "2026-11-22", "--where", "device = mobile", "--top", "pages,referrers,events", "--limit", "3"}
	a := run(e, queryMain, append(args, "--json")...)
	b := run(e, queryMain, append(args, "--json")...)
	if a.code != 0 || a.stderr != "" || a.stdout != b.stdout {
		t.Fatalf("exit %d, stderr %s", a.code, a.stderr)
	}
	var sent bytes.Buffer
	_ = json.Indent(&sent, []byte(fs.body(api.PathQueryWeb)), "", "  ")
	text := run(e, queryMain, args...).stdout
	goldenFile(t, "query_web", "## request\n"+sent.String()+"\n## --json\n"+a.stdout+"## text\n"+text)

	def := run(e, queryMain, "web", "--json")
	var req api.WebRequest
	_ = json.Unmarshal([]byte(fs.body(api.PathQueryWeb)), &req)
	if def.code != 0 || len(req.Top) != len(api.WebRankings) || req.Interval != api.IntervalDay {
		t.Errorf("defaults: %d %+v", def.code, req)
	}
	for _, bad := range [][]string{{"web", "--top", "nope"}, {"web", "--interval", "week"}, {"web", "--limit", "101"}} {
		if r := run(e, queryMain, bad...); r.code != exitUsage {
			t.Errorf("%v: exit %d", bad, r.code)
		}
	}
}
