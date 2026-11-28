package app

import (
	"encoding/json"
	"testing"

	"github.com/xcc3641/hachi/console/internal/servers"
)

func TestMigrateConfig(t *testing.T) {
	var old Config
	if err := json.Unmarshal([]byte(`{"server":"http://127.0.0.1:18100","project":"demo","appearance":2,"range":"30d"}`), &old); err != nil {
		t.Fatal(err)
	}
	c := Migrate(old)
	if c.Server != "" || c.Project != "" || c.Range != "" || c.Appearance != 2 {
		t.Fatalf("old fields kept: %+v", c)
	}
	cur := c.Cur()
	if cur.ID != servers.LocalID || cur.Project != "demo" || cur.Range != "30d" || len(c.Servers) != 2 || !c.Seeded {
		t.Fatalf("migrated %+v", c.List)
	}
	b, _ := json.Marshal(c)
	var back Config
	_ = json.Unmarshal(b, &back)
	if again := Migrate(back); len(again.Servers) != 2 || again.Current != servers.LocalID || again.Cur().Project != "demo" {
		t.Fatalf("a saved config migrated again: %s", b)
	}
}
