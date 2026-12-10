package launcher

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/actions"
	"github.com/austiecodes/solax/apps/desktop/internal/data/inbox"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/protocol"
)

const recentTasks = 6

type Actions struct {
	Run     func(id string) bool
	Handles func(id string) bool
	Open    func(loc string)
}

type Overlay struct {
	rem  *remote.State
	inb  *inbox.State
	acts Actions

	open      *ui.Signal[bool]
	query     *ui.Signal[string]
	index     *ui.Signal[int]
	revealSeq *ui.Signal[int]
}

type item struct {
	group  string
	title  string
	detail string
	keys   string
	icon   *ui.SVG
	task   *protocol.Task
	run    func()
	score  int
}

func New(rem *remote.State, inb *inbox.State, acts Actions) *Overlay {
	return &Overlay{
		rem: rem, inb: inb, acts: acts,
		open:      ui.NewSignal(false),
		query:     ui.NewSignal(""),
		index:     ui.NewSignal(0),
		revealSeq: ui.NewSignal(0),
	}
}

func (o *Overlay) Open() {
	o.Reset()
	o.open.Set(true)
	o.revealSeq.Update(func(n int) int { return n + 1 })
}

func (o *Overlay) Reset() {
	o.open.Set(false)
	o.query.Set("")
	o.index.Set(0)
}

func (o *Overlay) items() []item {
	return slices.Concat(o.taskItems(), o.actionItems(), o.agentItems())
}

func (o *Overlay) taskItems() []item {
	var out []item
	tasks := o.rem.Tasks()
	for i := range tasks {
		j := &tasks[i]
		id := j.ID
		detail := j.Agent + " · " + text.StateWord(string(j.State)) + " · " + text.Ago(j.CreatedAt)
		detail = j.Label(detail)
		out = append(out, item{
			group: locales.NavTasks(), title: j.Title,
			detail: detail,
			task:   j, run: func() { o.acts.Open(route.Task(id)) },
		})
	}
	return out
}

func (o *Overlay) actionItems() []item {
	var out []item
	for _, a := range actions.All {
		id := a.ID
		if id == "palette.open" || !o.acts.Handles(id) {
			continue
		}
		out = append(out, item{
			group: locales.PaletteActions(), title: strings.TrimSuffix(text.ActionTitle(id), "…"),
			detail: text.MenuTitle(a.Menu),
			keys:   actions.Glyphs(a.Keys), icon: cmp.Or(icon.Action(id), icon.Return),
			run: func() { o.acts.Run(id) },
		})
	}
	return out
}

func (o *Overlay) agentItems() []item {
	var out []item
	for _, a := range o.rem.Agents() {
		detail := string(a.Runtime) + " · " + a.Machine
		if a.Role == "super" {
			detail = locales.NavChat() + " · " + detail
		}
		name := a.Name
		out = append(out, item{
			group: locales.NavAgents(), title: a.Name, detail: detail, icon: icon.Agent,
			run: func() { o.acts.Open(route.Agent(name)) },
		})
	}
	return out
}

func matches(items []item, query string) []item {
	var out []item
	tasks := 0
	for _, it := range items {
		if query == "" {
			if it.task != nil {
				if tasks++; tasks > recentTasks {
					continue
				}
			}
			out = append(out, it)
			continue
		}
		sc := fuzzy(query, it.title+" "+it.detail)
		if t := fuzzy(query, it.title); t >= 0 {
			sc = max(sc, t+50)
		}
		if sc < 0 {
			continue
		}
		it.score = sc
		out = append(out, it)
	}
	if query != "" {
		slices.SortStableFunc(out, func(x, y item) int { return y.score - x.score })
	}
	return out
}

func fuzzy(query, str string) int {
	if query == "" {
		return 0
	}
	q := []rune(strings.ToLower(query))
	r := []rune(strings.ToLower(str))
	score, qi, run := 0, 0, 0
	for i := 0; i < len(r) && qi < len(q); i++ {
		if q[qi] == ' ' {
			qi++
			continue
		}
		if r[i] == q[qi] {
			bonus := 1
			if i == 0 || !unicode.IsLetter(r[i-1]) && !unicode.IsDigit(r[i-1]) {
				bonus += 6
			}
			run++
			score += bonus + run*2
			qi++
		} else {
			run = 0
		}
	}
	for qi < len(q) && q[qi] == ' ' {
		qi++
	}
	if qi < len(q) {
		return -1
	}
	return score*10 - len(r)
}

func (o *Overlay) View() {
	ui.DialogBase(o.open, func(backdrop, panel ui.Element) {
		remRev := widget.Track(o.rem)
		inbRev := widget.Track(o.inb)

		results := ui.NewMemoFunc(func() []item {
			_ = remRev.Get()
			return matches(o.items(), o.query.Get())
		}, nil)

		choose := func(fn func()) {
			if fn == nil {
				return
			}
			o.open.Set(false)
			fn()
		}
		chooseCurrent := func() {
			its := results.Peek()
			if len(its) == 0 {
				return
			}
			idx := min(max(o.index.Peek(), 0), len(its)-1)
			choose(its[idx].run)
		}
		move := func(delta int) {
			its := results.Peek()
			if len(its) == 0 {
				return
			}
			idx := min(max(o.index.Peek()+delta, 0), len(its)-1)
			o.index.Set(idx)
			o.revealSeq.Update(func(n int) int { return n + 1 })
		}

		ui.Shortcut(0, ui.KeyDown, func() { move(1) })
		ui.Shortcut(ui.Ctrl, ui.KeyN, func() { move(1) })
		ui.Shortcut(0, ui.KeyUp, func() { move(-1) })
		ui.Shortcut(ui.Ctrl, ui.KeyP, func() { move(-1) })
		ui.Shortcut(0, ui.KeyEnter, chooseCurrent)

		backdrop.Style(s.Background(theme.Overlay), s.Justify(s.Start), s.Padding(96, 0, 0, 0))
		panel.Label(locales.GoTo()).Style(
			s.Width(560), s.MaxHeight(440), s.Radius(14),
			s.Background(theme.Popover), s.Overflow(s.Clip),
			theme.Floating(),
		)

		ui.Row().Style(s.Height(46), s.NoShrink(true), s.Padding(0, 14), s.Gap(10), s.Align(s.Center)).Children(func() {
			ui.Icon(icon.Search).Style(s.Width(15), s.Height(15), s.TextColor(theme.TextFaint))
			in := ui.TextInputBase(o.query).Placeholder(locales.PalettePlaceholder()).
				OnChange(func() {
					o.index.Set(0)
					o.revealSeq.Update(func(n int) int { return n + 1 })
				}).
				OnSubmit(chooseCurrent)
			in.Key("q").Label(locales.PaletteSearch()).AutoFocus().Style(s.Grow(1), s.FontSize(14))
		})
		ui.Box().Style(s.Height(1), s.NoShrink(true), s.Background(theme.Divider))

		ui.ScrollView().Key("results").Style(s.Grow(1), s.MinHeight(0), s.Padding(6)).Children(func() {
			ui.Dynamic(func() {
				_ = inbRev.Get()
				its := results.Get()
				if len(its) == 0 {
					ui.Text(locales.PaletteNoMatches()).Style(s.FontSize(13), s.TextColor(theme.TextFaint), s.Padding(12))
					return
				}
				showGroups := o.query.Get() == ""
				group := ""
				for i, it := range its {
					idx, cur := i, it
					if showGroups && cur.group != group {
						group = cur.group
						ui.Text(group).Style(
							s.FontSize(12), s.FontWeight(500), s.TextColor(theme.TextFaint), s.Padding(10, 10, 4, 10),
						)
					}
					row := ui.Row().Key(idx).Label(cur.title).Style(
						s.Height(34), s.Padding(0, 10), s.Gap(10), s.Align(s.Center), s.Radius(8),
						s.Dynamic(func() s.Attr {
							pal := theme.For()
							if o.index.Get() == idx {
								return s.Background(pal.RowSelected)
							}
							return s.Hover(s.Background(pal.RowHover))
						}),
					)
					ui.Effect(func() {
						_ = o.revealSeq.Get()
						if o.index.Get() == idx {
							row.ScrollIntoView(ui.ScrollIntoViewOptions{})
						}
					})
					row.OnClick(func() { choose(cur.run) })
					row.Children(func() {
						if cur.task != nil {
							widget.StatusIcon(string(cur.task.State), o.inb.Unread(cur.task.ID), 14)
						} else {
							ui.Icon(cur.icon).Style(s.Width(14), s.Height(14), s.TextColor(theme.TextFaint))
						}
						ui.Text(cur.title).Style(
							s.FontSize(13), s.TextColor(theme.Text), s.SingleLine(true), s.Ellipsis("…"), s.NoShrink(true), s.MaxWidth(300),
						)
						ui.Text(cur.detail).Style(
							s.FontSize(12.5), s.TextColor(theme.TextFaint), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0),
						)
						if cur.keys != "" {
							widget.Kbd(cur.keys)
						}
					})
				}
			})
		})

		ui.Row().Style(
			s.Height(34), s.NoShrink(true), s.Padding(0, 14), s.Gap(14), s.Align(s.Center),
			s.BorderWidth(1, 0, 0, 0), s.BorderColor(theme.Divider),
		).Children(func() {
			for _, k := range [][2]string{{"↑↓", locales.PaletteMove()}, {"↩", locales.PaletteOpen()}, {"esc", locales.Close()}} {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					widget.Kbd(k[0])
					ui.Text(k[1]).Style(s.FontSize(12), s.TextColor(theme.TextFaint), s.SingleLine(true))
				})
			}
		})
	})
}
