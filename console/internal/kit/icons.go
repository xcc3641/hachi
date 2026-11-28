package kit

import "github.com/egoist/mygo/ui"

// icon makes a line icon on a 24-unit box from SVG shapes, stroked in
// the text color: one stroke width, round caps and joins, 2-unit corner
// radii, so the set reads as one family. Drawn for hachi, no icon set.
func icon(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

// starPath is a five-pointed star with round joins.
const starPath = `<path d="M12 3.6l2.6 5.3 5.8.8-4.2 4.1 1 5.8L12 16.9l-5.2 2.7 1-5.8-4.2-4.1 5.8-.8z"/>`

// Sidebar and toolbar icons.
var (
	IconOverview  = icon(`<rect x="3.5" y="3.5" width="7" height="7" rx="2"/><rect x="13.5" y="3.5" width="7" height="7" rx="2"/><rect x="3.5" y="13.5" width="7" height="7" rx="2"/><rect x="13.5" y="13.5" width="7" height="7" rx="2"/>`)
	IconTrends    = icon(`<path d="M3.5 16.5l5-5 4 4 8-8"/><path d="M15 7.5h5.5V13"/>`)
	IconFunnel    = icon(`<path d="M4 5h16l-6 7.5V18l-4 2v-7.5z"/>`)
	IconRetention = icon(`<rect x="3.5" y="3.5" width="17" height="17" rx="2"/><path d="M3.5 9.5h17"/><path d="M3.5 15h11"/><path d="M9.5 3.5v17"/><path d="M15 3.5v11.5"/>`)
	IconEvents    = icon(`<path d="M9 6.5h11"/><path d="M9 12h11"/><path d="M9 17.5h11"/><circle cx="4.75" cy="6.5" r=".75"/><circle cx="4.75" cy="12" r=".75"/><circle cx="4.75" cy="17.5" r=".75"/>`)
	IconUsers     = icon(`<circle cx="9" cy="8.5" r="3.5"/><path d="M3 20a6 6 0 0 1 12 0"/><path d="M15.5 5.2a3.5 3.5 0 0 1 0 6.6"/><path d="M18 14.6A6 6 0 0 1 21 20"/>`)
	IconWeb       = icon(`<circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17"/><path d="M12 3.5c2.4 2.4 3.5 5.2 3.5 8.5s-1.1 6.1-3.5 8.5c-2.4-2.4-3.5-5.2-3.5-8.5S9.6 5.9 12 3.5z"/>`)
	IconIssues    = icon(`<path d="M10.3 4.3a2 2 0 0 1 3.4 0l7 12.2a2 2 0 0 1-1.7 3H5a2 2 0 0 1-1.7-3z"/><path d="M12 10v3.5"/><path d="M12 16.5h.01"/>`)
	IconReleases  = icon(`<path d="M3.5 11.6V5.5a2 2 0 0 1 2-2h6.1a2 2 0 0 1 1.4.6l7.4 7.4a2 2 0 0 1 0 2.8l-6.1 6.1a2 2 0 0 1-2.8 0L4.1 13a2 2 0 0 1-.6-1.4z"/><circle cx="8.5" cy="8.5" r="1.25"/>`)
	IconSettings  = icon(`<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`)
	IconGallery   = icon(`<rect x="3.5" y="4.5" width="17" height="15" rx="2"/><path d="M3.5 15.5l4.5-4.5 4 4 3-3 5.5 5.5"/>`)
	IconChevron   = icon(`<path d="M6.5 9.5l5.5 5.5 5.5-5.5"/>`)
	IconUpDown    = icon(`<path d="M8 9l4-4 4 4"/><path d="M8 15l4 4 4-4"/>`)
	IconCheck     = icon(`<path d="M5 12.5l4.5 4.5L19 7.5"/>`)
	IconRefresh   = icon(`<path d="M20 11.5a8 8 0 1 0-2.3 5.7"/><path d="M20.5 4.5v6.5H14"/>`)
	IconInbox     = icon(`<path d="M3.5 13.5l2.6-7.2A2 2 0 0 1 8 5h8a2 2 0 0 1 1.9 1.3l2.6 7.2"/><path d="M3.5 13.5V18a2 2 0 0 0 2 2h13a2 2 0 0 0 2-2v-4.5h-5l-1.5 2.5h-4L8.5 13.5z"/>`)
	IconHome      = icon(`<path d="M3.5 10.5L12 3.5l8.5 7"/><path d="M5.5 9v9.5a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2V9"/><path d="M10 20.5v-5.5h4v5.5"/>`)
	IconStar      = icon(starPath)
	IconStarOn    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor" stroke="currentColor" stroke-width="1.7" stroke-linejoin="round">` + starPath + `</svg>`))
	IconArrow     = icon(`<path d="M9 5.5l6.5 6.5L9 18.5"/>`)
	IconAlert     = icon(`<circle cx="12" cy="12" r="8.5"/><path d="M12 7.5v5"/><path d="M12 16h.01"/>`)
)
