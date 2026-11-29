package filterbar

import (
	"context"
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// metaLimit is how many names and keys a page loads for its suggestions;
// the fields filter them as the user types.
const metaLimit = 1000

// Environments suggested for the environment field; any may be typed.
var Environments = []string{"production", "staging", "development"}

// Meta is the suggestions of a page's pickers: the project's event names
// and property keys. Call Use every frame, before the pickers.
type Meta struct {
	names kit.Resource[[]api.EventName]
	keys  kit.Resource[[]api.PropertyKey]
}

// Use loads the project's names and keys (again when it changes).
func (m *Meta) Use(c *ui.Context, pc nav.PageContext) {
	p := pc.Project()
	if p == nil {
		return
	}
	slug := p.Slug
	m.names.Fetch = func(ctx context.Context, cl *client.Client) ([]api.EventName, error) {
		r, err := cl.EventNames(ctx, api.EventNamesRequest{Project: slug, Limit: metaLimit})
		if err != nil {
			return nil, err
		}
		return r.Names, nil
	}
	m.keys.Fetch = func(ctx context.Context, cl *client.Client) ([]api.PropertyKey, error) {
		r, err := cl.PropertyKeys(ctx, api.PropertyKeysRequest{Project: slug, Limit: metaLimit})
		if err != nil {
			return nil, err
		}
		return r.Keys, nil
	}
	m.names.Use(c, pc, slug)
	m.keys.Use(c, pc, slug)
}

// EventNames are the project's event names, most frequent first.
func (m *Meta) EventNames() []string {
	v, _ := m.names.Value()
	out := make([]string, 0, len(v))
	for _, n := range v {
		out = append(out, n.Name)
	}
	return out
}

// PropNames are the suggestions of a property field: the promoted
// columns, the event keys, then person:<key>.
func (m *Meta) PropNames() []string {
	out := slices.Clone(api.Columns)
	v, _ := m.keys.Value()
	for _, k := range v {
		if k.Kind == api.PropEvent {
			out = append(out, PropText(api.PropRef{Kind: api.PropEvent, Name: k.Name}))
		}
	}
	for _, k := range v {
		if k.Kind == api.PropPerson {
			out = append(out, PersonPrefix+k.Name)
		}
	}
	return out
}

// Types are the JSON types seen of a property, nil when unknown (and for
// columns, which compare as text).
func (m *Meta) Types(prop string) []api.ValueType {
	p := ParseProp(prop)
	v, _ := m.keys.Value()
	for _, k := range v {
		if k.Kind == p.Kind && k.Name == p.Name {
			return k.Types
		}
	}
	return nil
}

// EventPicker is a field for one event name, suggesting the project's.
// It reports a change.
func EventPicker(c *ui.Context, m *Meta, name *string, label, placeholder string) bool {
	return ui.Autocomplete(c, name, m.EventNames()).Label(label).Placeholder(placeholder).Width(200).Changed()
}

// EventsField is a field of event names as tokens. It reports a change.
func EventsField(c *ui.Context, m *Meta, names *[]string, label, placeholder string) bool {
	return ui.TokenField(c, names, m.EventNames()).Label(label).Placeholder(placeholder).MinWidth(260).Changed()
}

// PropPicker is a field for one property (breakdowns). It reports a
// change.
func PropPicker(c *ui.Context, m *Meta, prop *string, label, placeholder string) bool {
	return ui.Autocomplete(c, prop, m.PropNames()).Label(label).Placeholder(placeholder).Width(200).Changed()
}

var opLabels = func() []string {
	out := make([]string, len(Ops))
	for i, o := range Ops {
		out[i] = OpLabel(o)
	}
	return out
}()

// Bar draws the rows of s, 添加过滤, the environment and 包含内部用户.
// Every field is named for tests and VoiceOver: 过滤属性 1, 操作符 1,
// 过滤值 1, 删除过滤 1.
func Bar(c *ui.Context, m *Meta, s *State) {
	t := c.Theme()
	ui.Column(c).Gap(8).Children(func() {
		RowsView(c, m, &s.Rows, "")
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			AddButton(c, &s.Rows, "")
			ui.Text(c, "环境").FontSize(12).TextColor(t.TextMuted)
			ui.Autocomplete(c, &s.Env, Environments).Label("环境").Placeholder("全部").Width(140)
			ui.Checkbox(c, &s.IncludeInternal, "包含内部用户")
		})
	})
}

// AddButton adds an empty row; prefix tells the rows of a funnel step
// apart in the names ("第 2 步").
func AddButton(c *ui.Context, rows *[]Row, prefix string) {
	if ui.Button(c, "＋ 过滤条件").Label(prefix+"添加过滤").Disabled(len(*rows) >= 20).Clicked() {
		*rows = append(*rows, Row{Op: api.OpEq})
	}
}

// RowsView draws the rows, each with 移除.
func RowsView(c *ui.Context, m *Meta, rows *[]Row, prefix string) {
	remove := -1
	for i := range *rows {
		r := &(*rows)[i]
		n := i + 1
		ui.Row(c.Key(i)).Gap(8).AlignItems(ui.Center).Transition(style.TransitionCollapse()).Children(func() {
			if ui.Autocomplete(c, &r.Prop, m.PropNames()).Label(fmt.Sprintf("%s过滤属性 %d", prefix, n)).
				Placeholder("属性，如 platform、person:plan").Width(220).Changed() {
				r.Types = m.Types(r.Prop)
			}
			if r.Types == nil {
				r.Types = m.Types(r.Prop)
			}
			if r.Op == "" {
				r.Op = api.OpEq
			}
			op := OpLabel(r.Op)
			if ui.Select(c, &op, opLabels).Label(fmt.Sprintf("%s操作符 %d", prefix, n)).Width(120).Changed() {
				r.Op = OpOf(op)
			}
			if r.Op.NeedsValue() {
				ph := "值"
				if r.Op == api.OpIn || r.Op == api.OpNotIn {
					ph = "值，用逗号分开"
				}
				ui.TextInput(c, &r.Value).Label(fmt.Sprintf("%s过滤值 %d", prefix, n)).Placeholder(ph).Width(200)
			}
			if ui.Button(c, "移除").Label(fmt.Sprintf("%s删除过滤 %d", prefix, n)).Clicked() {
				remove = i
			}
		})
	}
	if remove >= 0 {
		*rows = slices.Delete(*rows, remove, remove+1)
	}
}
