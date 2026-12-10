package activity

import (
	"context"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/inbox"
	"github.com/austiecodes/solax/apps/desktop/internal/data/local"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/data/work"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/protocol"
)

const prefsSection = "activity"

const (
	needsShown   = 5
	workingShown = 8
	endedShown   = 10
)

type prefs struct {
	Workspace string `json:"workspace,omitempty"`
}

type Sidebar struct {
	rem   *remote.State
	inb   *inbox.State
	store *local.Store
	open  func(loc string)

	now func() time.Time

	space  *ui.Signal[string]
	more   *ui.Set[string]
	spaces *ui.Signal[bool]
}

func New(rem *remote.State, inb *inbox.State, store *local.Store, open func(loc string)) *Sidebar {
	sb := &Sidebar{
		rem: rem, inb: inb, store: store, open: open, now: time.Now,
		space:  ui.NewSignal(""),
		more:   ui.NewSet[string](),
		spaces: ui.NewSignal(false),
	}
	sb.Reset()
	return sb
}

func (sb *Sidebar) Reset() {
	var p prefs
	sb.store.ReadProfile(prefsSection, &p)
	sb.space.Set(p.Workspace)
	sb.more.Clear()
	sb.spaces.Set(false)
}

func (sb *Sidebar) setSpace(id string) {
	sb.space.Set(id)
	sb.store.WriteProfile(prefsSection, prefs{Workspace: id})
}

func (sb *Sidebar) project(id string) (protocol.Project, bool) {
	for _, p := range sb.rem.Projects() {
		if p.ID == id {
			return p, true
		}
	}
	return protocol.Project{}, false
}

func (sb *Sidebar) View(detail func() string) {
	c := ui.Current()
	remRev := widget.Track(sb.rem)
	inbRev := widget.Track(sb.inb)
	tick := ui.NewSignal[uint64](0)
	hidden := c.WindowHidden()

	hasWorking := ui.NewMemo(func() bool {
		_ = remRev.Get()
		_ = inbRev.Get()
		all := work.Split(sb.rem.Tasks(), sb.rem.Workflows().Runs, sb.inb.Unread)
		sp := ""
		if p, ok := sb.project(sb.space.Get()); ok {
			sp = p.ID
		}
		return len(all.In(sp).Working) > 0
	})

	ui.Effect(func() {
		if !hasWorking.Get() || hidden.Get() {
			return
		}
		var cancel func()
		var schedule func()
		schedule = func() {
			cancel = c.After(time.Second, func() {
				tick.Update(func(v uint64) uint64 { return v + 1 })
				schedule()
			})
		}
		schedule()
		ui.OnCleanup(func() {
			if cancel != nil {
				cancel()
			}
		})
	})

	ui.Dynamic(func() {
		_ = remRev.Get()
		_ = inbRev.Get()
		chats := sb.rem.Chats()
		if len(chats) > 0 {
			sb.chats(chats)
		}
		tasks, runs := sb.rem.Tasks(), sb.rem.Workflows().Runs
		if len(tasks) == 0 && len(runs) == 0 {
			return
		}
		all := work.Split(tasks, runs, sb.inb.Unread)
		sp := ""
		proj, hasProj := sb.project(sb.space.Get())
		if hasProj {
			sp = proj.ID
		}
		sb.workspaces(all, sp)
		l := all.In(sp)
		sb.list("needs", locales.SideNeedsYou(), all.Needs, needsShown, detail, sb.needsRow)
		sb.list("working", locales.SideWorking(), l.Working, workingShown, detail, func(it work.Item, detail func() string) {
			sb.workingRow(it, detail, tick)
		})
		today, yesterday, earlier := days(l.Ended, sb.now())
		sb.list("today", locales.SideToday(), today, endedShown, detail, sb.endedRow)
		sb.list("yesterday", locales.SideYesterday(), yesterday, endedShown, detail, sb.endedRow)
		sb.list("earlier", locales.SideEarlier(), earlier, endedShown, detail, sb.endedRow)
		if hasProj && len(l.Working)+len(l.Ended) == 0 {
			ui.Text(locales.SideEmptyIn(proj.Name)).Style(
				s.FontSize(12.5), s.TextColor(theme.TextFaint), s.Padding(10, 10, 0, 10),
			)
		}
	})
}

func (sb *Sidebar) chats(chats []protocol.Chat) {
	ui.Row().Key("head-chats").Style(
		s.Height(28), s.Margin(8, 0, 2, 0), s.Padding(0, 4, 0, 8), s.Gap(6), s.Align(s.Center),
	).Children(func() {
		ui.Text(locales.SideChats()).Style(s.FontSize(12), s.FontWeight(500), s.TextColor(theme.TextFaint), s.SingleLine(true))
		ui.Textf("%d", len(chats)).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"))
		ui.Spacer()
		widget.IconButton(icon.Plus, locales.ChatNew(), sb.newChat)
	})
	open := sb.more.Has("chats")
	for i, ch := range chats {
		if i == 5 && !open {
			break
		}
		sb.chatRow(ch)
	}
	if len(chats) > 5 {
		moreButton("chats", len(chats)-5, open, func() { sb.more.Toggle("chats") })
	}
}

func (sb *Sidebar) chatRow(ch protocol.Chat) {
	title := ch.Title
	if title == "" {
		title = locales.ChatUntitled()
	}
	target := route.ChatID(ch.ID)
	row := widget.SideRow("chat-"+ch.ID, nil).Label(title).Tooltip(title)
	row.Children(func() {
		ui.Row().Style(s.Width(14), s.NoShrink(true), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
			if ch.Busy {
				widget.StatusIcon("running", false, 12)
				return
			}
			sym := icon.Sparkles
			if ch.Queued {
				sym = icon.Clock
			}
			ui.Icon(sym).Style(s.Width(13), s.Height(13), s.TextColor(theme.TextFaint))
		})
		ui.Text(title).Style(s.FontSize(13), s.TextColor(theme.Text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
		status := text.Since(ch.UpdatedAt)
		if ch.Queued && !ch.Busy {
			status = locales.ChatQueued()
		}
		ui.Text(status).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
	})
	row.OnClick(func() { sb.open(target) })
}

func (sb *Sidebar) newChat() {
	sb.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		ch, err := c.CreateSuperChat(ctx, "")
		return func() {
			sb.rem.UpsertChat(ch)
			if ch.ID != "" {
				sb.open(route.ChatID(ch.ID))
			}
		}, err
	}, nil)
}

func days(items []work.Item, now time.Time) (today, yesterday, earlier []work.Item) {
	y, m, d := now.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	for _, it := range items {
		switch at := it.At(); {
		case !at.Before(start):
			today = append(today, it)
		case !at.Before(start.AddDate(0, 0, -1)):
			yesterday = append(yesterday, it)
		default:
			earlier = append(earlier, it)
		}
	}
	return today, yesterday, earlier
}

func heading(key, title string, n int) {
	ui.Row().Key("head-"+key).Style(
		s.Height(28), s.Margin(14, 0, 2, 0), s.Padding(0, 8, 0, 8), s.Gap(6), s.Align(s.Center),
	).Children(func() {
		ui.Text(title).Style(s.FontSize(12), s.FontWeight(500), s.TextColor(theme.TextFaint), s.SingleLine(true))
		if n > 0 {
			ui.Textf("%d", n).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"))
		}
	})
}

type rowView func(it work.Item, detail func() string)

func (sb *Sidebar) list(key, title string, items []work.Item, shown int, detail func() string, row rowView) {
	if len(items) == 0 {
		return
	}
	heading(key, title, len(items))
	open := sb.more.Has(key)
	for i, it := range items {
		if i == shown && !open {
			break
		}
		row(it, detail)
	}
	if len(items) > shown {
		moreButton(key, len(items)-shown, open, func() { sb.more.Toggle(key) })
	}
}

func moreButton(key string, hidden int, open bool, onClick func()) {
	label := locales.ShowMore(hidden)
	if open {
		label = locales.ShowLess()
	}
	ui.ButtonBase().Key("more-"+key).Label(label).Style(
		s.Height(26), s.Radius(7), s.Align(s.Center), s.Justify(s.Center),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			return s.Of(s.TextColor(pal.TextFaint), s.Hover(s.TextColor(pal.TextMuted)))
		}),
	).Children(func() {
		ui.Text(label).Style(s.FontSize(12))
	}).OnClick(onClick)
}

func loc(it work.Item) string {
	if it.Run != nil {
		return route.Workflow(it.Run.ID)
	}
	return route.Task(it.Task.ID)
}

func tip(it work.Item) string {
	if it.Run != nil {
		if it.Run.Name != "" && it.Run.Name != it.Run.Title {
			return it.Run.Name + "\n" + it.Run.Title
		}
		return it.Run.Title
	}
	return taskTip(*it.Task)
}

func taskTip(j protocol.Task) string {
	return j.Label(j.Agent) + "\n" + text.Clip(j.Prompt, 300)
}

func (sb *Sidebar) item(it work.Item, detail func() string, lead, tail func()) {
	target := loc(it)
	selected := func() bool { return detail() == target }
	row := widget.SideRow(it.ID(), selected).Label(it.Title()).Tooltip(tip(it))
	row.Children(func() {
		ui.Row().Style(s.Width(14), s.NoShrink(true), s.Justify(s.Center), s.Align(s.Center)).Children(lead)
		if it.Task != nil && it.Task.Number > 0 {
			ui.Text(it.Task.Code()).Style(s.FontSize(11.5), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
		}
		attrs := []s.Attr{s.FontSize(13), s.TextColor(theme.Text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0)}
		if it.Unread {
			attrs = append(attrs, s.FontWeight(600))
		}
		ui.Text(it.Title()).Style(attrs...)
		tail()
	})
	row.OnClick(func() {
		if ui.Untrack(detail) != target {
			sb.open(target)
		}
	})
}

func (sb *Sidebar) needsRow(it work.Item, detail func() string) {
	sb.item(it, detail, func() { widget.StatusIcon(it.State(), true, 12) }, func() {
		if it.Asks() {
			widget.Chip(locales.TagAsks(), widget.MarkWarn)
			return
		}
		widget.Chip(locales.TagFailed(), widget.MarkBad)
	})
}

func (sb *Sidebar) workingRow(it work.Item, detail func() string, tick *ui.Signal[uint64]) {
	started := it.Started()
	sb.item(it, detail, func() { widget.StatusIcon(it.State(), false, 12) }, func() {
		ui.Text(func() string {
			_ = tick.Get()
			return text.Elapsed(sb.now().Sub(started))
		}).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
	})
	for _, j := range it.Tasks {
		sb.step(j, detail)
	}
}

func (sb *Sidebar) step(j protocol.Task, detail func() string) {
	target := route.Task(j.ID)
	selected := func() bool { return detail() == target }
	row := widget.SideRow(j.ID, selected).Label(j.Title).Tooltip(taskTip(j)).Style(
		s.Height(26), s.Padding(0, 8, 0, 30),
	)
	row.Children(func() {
		widget.StatusIcon(string(j.State), false, 11)
		if j.Number > 0 {
			ui.Text(j.Code()).Style(s.FontSize(11.5), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
		}
		ui.Text(j.Title).Style(s.FontSize(12.5), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
		ui.Text(j.Agent).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.SingleLine(true), s.NoShrink(true))
	})
	row.OnClick(func() {
		if ui.Untrack(detail) != target {
			sb.open(target)
		}
	})
}

func (sb *Sidebar) endedRow(it work.Item, detail func() string) {
	svg := icon.Agent
	if it.Run != nil {
		svg = icon.Workflow
	}
	sb.item(it, detail, func() {
		if it.Failed() {
			widget.StatusIcon(it.State(), false, 12)
			return
		}
		ui.Icon(svg).Style(s.Width(13), s.Height(13), s.TextColor(theme.TextFaint))
	}, func() {
		ui.Text(text.Since(it.At())).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
	})
}
