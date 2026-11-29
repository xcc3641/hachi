package settings

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// ingestTab is GET /v1/stats/ingest, refreshed by hand.
type ingestTab struct {
	s     *state
	stats kit.Resource[*api.IngestStats]
}

func (g *ingestTab) init(s *state) {
	g.s = s
	g.stats = kit.Resource[*api.IngestStats]{
		Fetch: func(ctx context.Context, cl *client.Client) (*api.IngestStats, error) {
			return cl.IngestStats(ctx, api.IngestStatsRequest{})
		},
	}
}

// Bytes is a size in words: 0 B, 12.3 KB, 4.0 GB.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (g *ingestTab) view(c *ui.Context) {
	pc := g.s.pc
	g.stats.Use(c, pc)
	t := c.Theme()
	kit.ScrollPage(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			since := ""
			if v, ok := g.stats.Value(); ok {
				since = "自 " + when(v.SinceMs, pc.TZ()) + " 起（最近 24 小时）"
			}
			ui.Text(c, since).FontSize(12).TextColor(t.TextMuted).Grow(1)
			if ui.Button(c, "刷新").Label("刷新摄入状态").Disabled(g.stats.Loading()).Clicked() {
				g.stats.Refresh()
			}
		})
		g.stats.View(c, func(v *api.IngestStats) {
			ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
				for _, sp := range v.Spool {
					g.spool(c, sp)
				}
			})
			ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
				kit.Card(c, func() {
					ui.Text(c, "分析事件").Bold()
					kv(c, "接收", widgets.FormatInt(float64(v.BatchAccepted)))
					counts(c, "拒收（按原因）", v.BatchRejected)
					counts(c, "整批拒绝（按错误码）", v.BatchRefused)
					counts(c, "SDK 上报的丢弃", v.SDKDropped)
					if ec := v.EventsConsumer; ec != nil {
						kv(c, "写入 ClickHouse", fmt.Sprintf("%s 行（失败 %d，跳过 %d，丢弃 %d）", widgets.FormatInt(float64(ec.Written)), ec.Failures, ec.Skipped, ec.Dropped))
						if ec.Retrying {
							ui.Text(c, "当前批次在重试").FontSize(12).TextColor(t.Warning)
						}
					}
				}).Grow(1).Basis(0).MinWidth(0).Label("分析事件")
				kit.Card(c, func() {
					ui.Text(c, "崩溃（Sentry）").Bold()
					kv(c, "事件", widgets.FormatInt(float64(v.SentryEvents)))
					kv(c, "附件", widgets.FormatInt(float64(v.SentryAttachments)))
					counts(c, "丢弃的 item（按类型）", v.SentryItemsDropped)
				}).Grow(1).Basis(0).MinWidth(0).Label("崩溃摄入")
			})
		})
	})
}

func (g *ingestTab) spool(c *ui.Context, sp api.SpoolStats) {
	pc := g.s.pc
	t := c.Theme()
	kit.Card(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "队列 "+sp.Topic).Bold().Grow(1)
			if sp.Full {
				tag(c, "已满", t.Danger)
			} else {
				tag(c, "正常", t.Success)
			}
		})
		frac := 0.0
		if sp.CapacityBytes > 0 {
			frac = float64(sp.BacklogBytes) / float64(sp.CapacityBytes)
		}
		kv(c, "积压", fmt.Sprintf("%s / %s（%.1f%%）", Bytes(sp.BacklogBytes), Bytes(sp.CapacityBytes), frac*100))
		kv(c, "段数", fmt.Sprint(sp.Segments))
		kv(c, "最早待处理", when(sp.OldestPendingMs, pc.TZ()))
		for _, cs := range sp.Consumers {
			kv(c, "消费者 "+cs.Name, fmt.Sprintf("积压 %d 条 · %s", cs.Backlog, Bytes(cs.BacklogBytes)))
		}
	}).Grow(1).Basis(0).MinWidth(0).Label("队列 " + sp.Topic)
}

// kv is a label and a value, the labels wider than kit.KeyValue's.
func kv(c *ui.Context, key, value string) {
	kit.KeyValueWidth(c, 150, key, value)
}

// counts is a map of counts as one line, biggest first; 无 for none.
func counts(c *ui.Context, label string, m map[string]int64) {
	kv(c, label, CountsText(m))
}

// CountsText: "too_old 12 · bad_name 3", biggest first, or 无.
func CountsText(m map[string]int64) string {
	if len(m) == 0 {
		return "无"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if m[a] != m[b] {
			if m[a] > m[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, " · ")
}
