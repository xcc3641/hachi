package settings

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// alertsTab follows the contract (wire.md 8.7). A server without the
// routes yet (404 / 405) shows 服务端尚未支持 instead of an error.
type alertsTab struct {
	s    *state
	list kit.Resource[[]api.AlertRule]

	editing bool
	editID  int64 // 0 = new
	f       ruleForm

	deleting bool
	delRule  api.AlertRule
}

type ruleForm struct {
	name      string
	enabled   bool
	trigger   int
	format    int
	webhook   string
	cooldown  float64 // minutes
	level     string
	scope     map[string]bool
	spikeN    float64
	spikeMins float64
}

var triggers = []api.AlertTrigger{api.TriggerNewOrRegressed, api.TriggerNewIssue, api.TriggerRegressed, api.TriggerSpike}
var triggerLabels = []string{"新 issue 或回归", "新 issue", "回归", "突增"}
var formats = []api.WebhookFormat{api.WebhookJSON, api.WebhookDiscord}
var formatLabels = []string{"JSON", "Discord"}
var levelLabels = []string{"任何级别", "fatal", "error", "warning", "info"}

// TriggerLabel is a trigger in words.
func TriggerLabel(t api.AlertTrigger) string {
	for i, x := range triggers {
		if x == t {
			return triggerLabels[i]
		}
	}
	return string(t)
}

func (a *alertsTab) init(s *state) {
	a.s = s
	a.list = kit.Resource[[]api.AlertRule]{
		EmptyText: "还没有告警规则",
		Empty:     func(v []api.AlertRule) bool { return len(v) == 0 },
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.AlertRule, error) {
			r, err := cl.AlertRules(ctx)
			if err != nil {
				return nil, err
			}
			return r.Rules, nil
		},
	}
}

// unsupported: the server has no alert rules yet.
func unsupported(err error) bool {
	return client.IsCode(err, api.CodeNotFound) || client.IsCode(err, api.CodeMethodNotAllowed)
}

var ruleCols = []string{"启用", "名称", "触发", "格式", "Webhook", "冷却", "项目", ""}
var ruleWidths = []float32{44, 112, 96, 56, 0, 56, 90, 124}

func (a *alertsTab) view(c *ui.Context) {
	s, pc := a.s, a.s.pc
	if !s.admin() {
		kit.ScrollPage(c, func() { adminOnly(c, "告警规则") })
		return
	}
	a.list.Use(c, pc)
	t := c.Theme()
	kit.ScrollPage(c, func() {
		_, has := a.list.Value()
		if !has && unsupported(a.list.Err()) {
			kit.Card(c, func() {
				ui.Text(c, "服务端尚未支持告警规则").Bold()
				ui.Text(c, "这台 hachi 还没有 /v1/alert-rules（升级服务端后再看）。").FontSize(12).TextColor(t.TextMuted)
				if ui.Button(c, "重试").Clicked() {
					a.list.Refresh()
				}
			}).Label("服务端尚未支持告警规则")
			return
		}
		kit.Card(c, func() {
			header(c, "告警规则", func() {
				if ui.PrimaryButton(c, "新建规则").Clicked() {
					a.editing, a.editID = true, 0
					a.f = ruleForm{enabled: true, cooldown: 5, level: levelLabels[0], scope: map[string]bool{}, spikeN: 50, spikeMins: 60}
				}
			})
			ui.Text(c, "命中时向 webhook 发 JSON 或 Discord 消息；消息里的链接是 hachi://issue/<短 ID>。").FontSize(12).TextColor(t.TextMuted)
			a.list.View(c, func(list []api.AlertRule) {
				headRow(c, ruleCols, ruleWidths)
				for _, r := range list {
					row(c, fmt.Sprint("rule-", r.ID), !r.Enabled, func() {
						ui.Row(c).Width(ruleWidths[0]).Shrink(0).AlignItems(ui.Center).Children(func() {
							on := r.Enabled
							if ui.Switch(c, &on).Label("启用 " + r.Name).Disabled(s.busy).Changed() {
								id := r.ID
								s.run(func(ctx context.Context, cl *client.Client) error {
									_, err := cl.UpdateAlertRule(ctx, id, api.AlertRulePatch{Enabled: &on})
									return err
								}, a.list.Refresh)
							}
						})
						cell(c, ruleWidths[1], r.Name, false)
						cell(c, ruleWidths[2], TriggerLabel(r.Trigger), false)
						cell(c, ruleWidths[3], string(r.Format), true)
						mono(c, ruleWidths[4], r.WebhookURL)
						cell(c, ruleWidths[5], fmt.Sprintf("%d 分", r.CooldownMs/60000), true)
						cell(c, ruleWidths[6], scope(r.Projects), true)
						ui.Row(c).Width(ruleWidths[7]).Shrink(0).Gap(6).Justify(ui.End).AlignItems(ui.Center).Children(func() {
							if ui.Button(c, "编辑").Label("编辑 " + r.Name).Clicked() {
								a.edit(r)
							}
							if ui.Button(c, "删除").Label("删除 " + r.Name).Disabled(s.busy).Clicked() {
								a.deleting, a.delRule = true, r
							}
						})
					})
				}
			})
		}).Label("告警规则")
	})
	a.editDialog(c)
	a.deleteDialog(c)
}

func (a *alertsTab) edit(r api.AlertRule) {
	f := ruleForm{name: r.Name, enabled: r.Enabled, webhook: r.WebhookURL, cooldown: float64(r.CooldownMs) / 60000,
		level: levelLabels[0], scope: map[string]bool{}, spikeN: float64(r.SpikeThreshold), spikeMins: float64(r.SpikeWindowMs) / 60000}
	for i, x := range triggers {
		if x == r.Trigger {
			f.trigger = i
		}
	}
	for i, x := range formats {
		if x == r.Format {
			f.format = i
		}
	}
	if r.MinLevel != "" {
		f.level = string(r.MinLevel)
	}
	for _, p := range r.Projects {
		f.scope[p] = true
	}
	if f.spikeN <= 0 {
		f.spikeN = 50
	}
	if f.spikeMins <= 0 {
		f.spikeMins = 60
	}
	a.editing, a.editID, a.f = true, r.ID, f
}

func (a *alertsTab) editDialog(c *ui.Context) {
	s, pc := a.s, a.s.pc
	t := c.Theme()
	kit.Modal(c, &a.editing, func() {
		f := &a.f
		ui.Column(c).Width(520).Gap(14).Children(func() {
			title := "新建告警规则"
			if a.editID != 0 {
				title = "编辑告警规则"
			}
			ui.Text(c, title).FontWeight(650).FontSize(16)
			ui.Form(c, func() {
				ui.Field(c, "名称", func() { ui.TextInput(c, &f.name).Placeholder("Clipapp 崩溃").AutoFocus() })
				ui.Field(c, "启用", func() { ui.Switch(c, &f.enabled) })
				ui.Field(c, "触发", func() { ui.Segmented(c, &f.trigger, triggerLabels...) })
				if triggers[f.trigger] == api.TriggerSpike {
					ui.Field(c, "突增：事件数 ≥", func() { ui.NumberInput(c, &f.spikeN, 1, 1e6, 1).Width(140) })
					ui.Field(c, "突增：时间窗（分钟）", func() { ui.NumberInput(c, &f.spikeMins, 1, 1440, 1).Width(140) })
				}
				ui.Field(c, "最低级别", func() { ui.Select(c, &f.level, levelLabels).Width(140) })
				ui.Field(c, "项目", func() { projectPicks(c, pc.Projects(), f.scope) }).Description("不选 = 全部项目")
				ui.Field(c, "格式", func() { ui.Segmented(c, &f.format, formatLabels...) })
				ui.Field(c, "Webhook 地址", func() { ui.TextInput(c, &f.webhook).Placeholder("https://discord.com/api/webhooks/…") })
				ui.Field(c, "冷却（分钟）", func() { ui.NumberInput(c, &f.cooldown, 0, 1440, 1).Width(140) }).Description("同一规则、同一 issue 两次告警的最短间隔")
			})
			name, hook := strings.TrimSpace(f.name), strings.TrimSpace(f.webhook)
			ok := name != "" && hook != ""
			if !ok {
				ui.Text(c, "名称和 Webhook 地址必填").FontSize(12).TextColor(t.TextMuted)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					a.editing = false
				}
				if ui.PrimaryButton(c, "保存").Disabled(!ok || s.busy).Clicked() {
					a.save(name, hook)
				}
			})
		})
	})
}

func (a *alertsTab) save(name, hook string) {
	s, pc := a.s, a.s.pc
	f := a.f
	trig, format := triggers[f.trigger], formats[f.format]
	var level api.Level
	if f.level != levelLabels[0] {
		level = api.Level(f.level)
	}
	projects := picked(pc.Projects(), f.scope)
	cool := int64(f.cooldown * 60000)
	var spikeN, spikeMs int64
	if trig == api.TriggerSpike {
		spikeN, spikeMs = int64(f.spikeN), int64(f.spikeMins*float64(time.Minute/time.Millisecond))
	}
	id := a.editID
	s.run(func(ctx context.Context, cl *client.Client) error {
		if id == 0 {
			_, err := cl.CreateAlertRule(ctx, api.AlertRuleCreate{Name: name, Enabled: f.enabled, Trigger: trig, Projects: projects, MinLevel: level,
				SpikeThreshold: spikeN, SpikeWindowMs: spikeMs, CooldownMs: cool, WebhookURL: hook, Format: format})
			return err
		}
		if projects == nil {
			projects = []string{}
		}
		_, err := cl.UpdateAlertRule(ctx, id, api.AlertRulePatch{Name: &name, Enabled: &f.enabled, Trigger: &trig, Projects: &projects, MinLevel: &level,
			SpikeThreshold: &spikeN, SpikeWindowMs: &spikeMs, CooldownMs: &cool, WebhookURL: &hook, Format: &format})
		return err
	}, func() {
		a.editing = false
		a.list.Refresh()
		pc.Toast("已保存规则 " + name)
	})
}

func (a *alertsTab) deleteDialog(c *ui.Context) {
	s, pc := a.s, a.s.pc
	r := a.delRule
	if ui.AlertDialog(c, &a.deleting, "删除规则「"+r.Name+"」？", "删除后不再发这条规则的告警。", "取消", "删除") != 1 {
		return
	}
	id := r.ID
	s.run(func(ctx context.Context, cl *client.Client) error { return cl.DeleteAlertRule(ctx, id) }, func() {
		a.list.Refresh()
		pc.Toast("已删除规则 " + r.Name)
	})
}
