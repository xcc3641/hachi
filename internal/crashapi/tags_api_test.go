package crashapi_test

import (
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestIssueTagsEndpoint(t *testing.T) {
	e := newEnv(t)
	id := e.issue(e.demo, seed{num: 5, title: "recording save failed"})
	e.event(e.demo, id, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb1", now.Add(-2*time.Hour), "app@1.0+1", "production", "", []byte(`{"tags":{"fail_step":"save"}}`))
	e.event(e.demo, id, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb2", now.Add(-time.Hour), "app@1.0+2", "production", "", []byte(`{"tags":[["fail_step","copy"]]}`))
	c := e.client(e.viewer)
	r, err := c.IssueTags(e.ctx, "demo-5", api.IssueTagsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]api.IssueTag{}
	for _, tg := range r.Tags {
		keys[tg.Key] = tg
	}
	if r.Events != 2 || keys["fail_step"].Total != 2 || len(keys["fail_step"].Values) != 2 ||
		keys["release"].Total != 2 || keys["environment"].Values[0] != (api.IssueTagValue{Value: "production", Count: 2}) ||
		keys["level"].Values[0].Value != "error" {
		t.Errorf("tags: %+v", r)
	}
	_, err = c.IssueTags(e.ctx, "DEMO-5", api.IssueTagsRequest{Limit: 51})
	wantCode(t, "limit", err, api.CodeInvalidRequest)
	_, err = e.client(e.otherViewer).IssueTags(e.ctx, "DEMO-5", api.IssueTagsRequest{})
	wantCode(t, "cross project", err, api.CodeNotFound)
}
