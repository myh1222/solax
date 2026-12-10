package widget

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/locales"
)

const (
	Gutter     = 20
	SectionPad = 16
	FieldW     = 260
	ReadW      = 720
	HeaderH    = 52

	pageW = 760
	wideW = 1040
	itemH = 44
	rowH  = 30
)

type PageSpec struct {
	Icon      *ui.SVG
	Title     string
	TitleFunc func() string
	Sub       string
	SubFunc   func() string
	Actions   func()
	Wide      bool
}

func (p PageSpec) titleText() func() string {
	if p.TitleFunc != nil {
		return p.TitleFunc
	}
	return func() string { return p.Title }
}

func (p PageSpec) subText() func() string {
	if p.SubFunc != nil {
		return p.SubFunc
	}
	return func() string { return p.Sub }
}

func ShowPage(p PageSpec, body func()) {
	if InPanel() {
		Header(p)
		ui.ScrollView().Key("page").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Padding(8, 16, 32, 16), s.Gap(28)).Children(body)
		})
		return
	}
	bar(false, func() { ui.Spacer() })
	ui.ScrollView().Key("page").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
		ui.Row().Style(s.Justify(s.Center), s.Padding(4, Gutter, 32, Gutter)).Children(func() {
			w := float32(pageW)
			if p.Wide {
				w = wideW
			}
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MaxWidth(w), s.Gap(28)).Children(func() {
				ui.Column().Key("title").Style(s.Gap(6), s.Padding(0, 2)).Children(func() {
					ui.Row().Style(s.Gap(10), s.Align(s.Center), s.MinHeight(30)).Children(func() {
						ui.Text(p.titleText()).Selectable().Style(
							s.FontSize(22), s.FontWeight(600), s.TextColor(theme.Text),
							s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0),
						)
						if p.Actions != nil {
							ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(p.Actions)
						}
					})
					subFn := p.subText()
					ui.Show(func() bool { return subFn() != "" }, func() {
						ui.Text(subFn).Selectable().Style(s.FontSize(13), s.LineHeight(1.45), s.TextColor(theme.TextMuted))
					})
				})
				body()
			})
		})
	})
}

func TopBar(actions func()) {
	bar(false, func() {
		ui.Spacer()
		if actions != nil {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(actions)
		}
	})
}

func Header(p PageSpec) {
	bar(InPanel(), func() {
		c := ui.Current()
		copyText := func(value func() string) func(*ui.Menu) {
			return func(m *ui.Menu) {
				if raw := ui.Untrack(value); raw != "" {
					m.Item(locales.CopyHeaderText()).OnClick(func() { c.WriteClipboard(raw) })
				}
			}
		}
		if p.Icon != nil {
			ui.Icon(p.Icon).Style(s.Width(14), s.Height(14), s.TextColor(theme.TextMuted), s.NoShrink(true))
		}
		ui.Text(p.titleText()).ContextMenu(copyText(p.titleText())).Style(
			s.FontSize(13), s.FontWeight(600), s.TextColor(theme.Text),
			s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
		)
		ui.Text(p.subText()).ContextMenu(copyText(p.subText())).Style(
			s.FontSize(13), s.TextColor(theme.TextFaint),
			s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.Shrink(2), s.MinWidth(0),
		)
		if p.Actions != nil {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(p.Actions)
		}
	})
}

func bar(panel bool, body func()) {
	c := ui.Current()
	tb := c.TitleBar()
	hasBack := func() bool {
		ch := currentChrome()
		return panel && ch.Panel != nil && ch.Panel.CanGoBack()
	}
	showSidebarBtn := func() bool {
		if panel {
			return false
		}
		ch := currentChrome()
		if ch.SidebarShown == nil {
			return false
		}
		return ch.SidebarShown() < 0.5
	}
	ui.Row().Key("header").DragWindow().Style(
		s.Height(HeaderH), s.NoShrink(true), s.Gap(8), s.Align(s.Center),
		s.Dynamic(func() s.Attr {
			left := float32(Gutter)
			switch {
			case hasBack():
				left = 8
			case panel:
				left = 16
			}
			return s.Padding(0, 10, 0, left)
		}),
	).Children(func() {
		ui.Show(hasBack, func() {
			IconButton(icon.Back, locales.ActionBack(), func() {
				if ch := chrome.Peek(); ch.Panel != nil {
					ch.Panel.Back()
				}
			})
		}, func() {
			ui.Show(showSidebarBtn, func() {
				ui.Show(func() bool { return tb.Get().Left > 0 }, func() {
					ui.Box().Style(s.NoShrink(true), s.Width(func() s.Length {
						return s.Px(max(tb.Get().Left-Gutter, 0))
					}))
				})
				ui.Show(func() bool { return currentChrome().ToggleSidebar != nil }, func() {
					IconButton(icon.Sidebar, text.Tip(locales.ShowSidebar(), "sidebar.toggle"), func() {
						if fn := chrome.Peek().ToggleSidebar; fn != nil {
							fn()
						}
					})
				})
			})
		})
		body()
		if panel {
			ui.Show(func() bool { return currentChrome().WidenPanel != nil }, func() {
				IconButtonDynamic(func() *ui.SVG {
					if ch := currentChrome(); ch.PanelWide != nil && ch.PanelWide() {
						return icon.Narrow
					}
					return icon.Widen
				}, func() string {
					if ch := currentChrome(); ch.PanelWide != nil && ch.PanelWide() {
						return locales.NarrowPanel()
					}
					return locales.WidenPanel()
				}, func() {
					if fn := chrome.Peek().WidenPanel; fn != nil {
						fn()
					}
				})
			})
			ui.Show(func() bool { return currentChrome().ClosePanel != nil }, func() {
				IconButton(icon.Close, text.Tip(locales.ClosePanel(), "panel.toggle"), func() {
					if fn := chrome.Peek().ClosePanel; fn != nil {
						fn()
					}
				})
			})
		} else {
			ui.Show(func() bool {
				ch := currentChrome()
				shown := ch.PanelShown != nil && ch.PanelShown()
				return !shown && ch.ShowPanel != nil
			}, func() {
				IconButton(icon.Panel, text.Tip(locales.ShowPanel(), "panel.toggle"), func() {
					if fn := chrome.Peek().ShowPanel; fn != nil {
						fn()
					}
				})
			})
		}
	})
}

type SectionSpec struct {
	Title     string
	TitleFunc func() string
	Count     string
	CountFunc func() string
	Desc      string
	Lead      func()
	Actions   func()
	Footer    func()
}

func Section(key string, spec SectionSpec, body func()) {
	hasTitle := spec.Title != "" || spec.TitleFunc != nil
	titleFn := spec.TitleFunc
	if titleFn == nil {
		titleFn = func() string { return spec.Title }
	}
	ui.Column().Key(key).Style(s.Gap(10)).Children(func() {
		if hasTitle || spec.Actions != nil || spec.Desc != "" {
			ui.Column().Style(s.Gap(2), s.Padding(0, 2)).Children(func() {
				if hasTitle || spec.Actions != nil {
					ui.Row().Style(s.Gap(8), s.Align(s.Center), s.MinHeight(28)).Children(func() {
						if spec.Lead != nil {
							spec.Lead()
						}
						ui.Text(titleFn).Selectable().Style(
							s.FontSize(14), s.FontWeight(600), s.TextColor(theme.Text),
							s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
						)
						if spec.CountFunc != nil {
							ui.Show(func() bool { return spec.CountFunc() != "" }, func() {
								ui.Text(spec.CountFunc).Style(
									s.FontSize(13), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"),
									s.SingleLine(true), s.NoShrink(true),
								)
							})
						} else if spec.Count != "" {
							ui.Text(spec.Count).Style(
								s.FontSize(13), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"),
								s.SingleLine(true), s.NoShrink(true),
							)
						}
						ui.Spacer()
						if spec.Actions != nil {
							ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(spec.Actions)
						}
					})
				}
				if spec.Desc != "" {
					ui.Text(spec.Desc).Selectable().Style(s.FontSize(12.5), s.LineHeight(1.45), s.TextColor(theme.TextMuted))
				}
			})
		}
		ui.Column().Dividers(s.Rule{Width: 1, Color: s.Palette.Border}).Style(
			s.Radius(12), s.BorderWidth(1), s.BorderColor(theme.Divider),
			s.Background(theme.Panel), s.Overflow(s.Clip),
		).Children(body)
		if spec.Footer != nil {
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Align(s.Center)).Children(spec.Footer)
		}
	})
}

func Row(key, label, help string, control func()) {
	ui.Row().Key(key).Style(s.Gap(20), s.Align(s.Center), s.MinHeight(52), s.Padding(10, SectionPad)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(label).Selectable().Style(s.FontSize(13), s.TextColor(theme.Text))
			if help != "" {
				ui.Text(help).Selectable().Style(s.FontSize(12), s.LineHeight(1.4), s.TextColor(theme.TextMuted))
			}
		})
		if control != nil {
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.NoShrink(true)).Children(control)
		}
	})
}

func StackRow(key, label, help string, control func()) {
	ui.Column().Key(key).Style(s.Gap(8), s.Padding(12, SectionPad)).Children(func() {
		ui.Column().Style(s.Gap(2)).Children(func() {
			ui.Text(label).Selectable().Style(s.FontSize(13), s.TextColor(theme.Text))
			if help != "" {
				ui.Text(help).Selectable().Style(s.FontSize(12), s.LineHeight(1.4), s.TextColor(theme.TextMuted))
			}
		})
		control()
	})
}

func ValueText[V ui.StringValue](value V, mono bool) ui.Element {
	attrs := []s.Attr{
		s.FontSize(13), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MaxWidth(380),
	}
	if mono {
		attrs = append(attrs, s.Font("monospace"), s.FontSize(12))
	}
	return ui.Text(value).Selectable().Style(attrs...)
}

func ListItem[L ui.StringValue](key string, selected func() bool, label L, onClick func(), fn func()) ui.Element {
	r := ui.ButtonBase().Key(key).Label(label).Style(
		s.MinHeight(itemH), s.Padding(0, SectionPad), s.Gap(10), s.Align(s.Center),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 110 * time.Millisecond}, Colors: true}),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			if selected != nil && selected() {
				return s.Background(pal.RowSelected)
			}
			return s.Of(s.Background(s.Transparent), s.Hover(s.Background(pal.RowHover)))
		}),
	).Children(fn)
	if onClick != nil {
		r.OnClick(onClick)
	}
	return r
}

func SideRow(key string, selected func() bool) ui.Element {
	return ui.ButtonBase().Key(key).Style(
		s.Height(rowH), s.Padding(0, 8), s.Gap(8), s.Align(s.Center), s.Radius(7), s.NoShrink(true),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 110 * time.Millisecond}, Colors: true}),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			if selected != nil && selected() {
				return s.Background(pal.RowSelected)
			}
			return s.Of(s.Background(s.Transparent), s.Hover(s.Background(pal.RowHover)))
		}),
	)
}

func Note[V ui.StringValue](msg V) {
	ui.Text(msg).Selectable().Style(s.FontSize(13), s.LineHeight(1.45), s.TextColor(theme.TextMuted), s.Padding(14, SectionPad))
}

type Mark int

const (
	MarkQuiet Mark = iota
	MarkAccent
	MarkGood
	MarkWarn
	MarkBad
)

func (m Mark) Color(pal *theme.Palette) s.Color {
	switch m {
	case MarkAccent:
		return pal.Accent
	case MarkGood:
		return pal.Success
	case MarkWarn:
		return pal.Attention
	case MarkBad:
		return pal.Danger
	}
	return pal.TextMuted
}

func Chip[V ui.StringValue](label V, m Mark) ui.Element {
	return ChipDynamic(label, func() Mark { return m })
}

func ChipDynamic[V ui.StringValue](label V, mark func() Mark) ui.Element {
	return ui.Text(label).Style(
		s.FontSize(11.5), s.FontWeight(500), s.SingleLine(true), s.NoShrink(true),
		s.Padding(2, 7), s.Radius(6),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			m := mark()
			col := m.Color(pal)
			bg := col.Alpha(0.14)
			if m == MarkQuiet {
				bg = pal.Chip
			}
			return s.Of(s.TextColor(col), s.Background(bg))
		}),
	)
}

func Dot(m Mark) ui.Element {
	return DotDynamic(func() Mark { return m })
}

func DotDynamic(mark func() Mark) ui.Element {
	return ui.Box().Style(
		s.Width(8), s.Height(8), s.Radius(4), s.NoShrink(true),
		s.Background(func() s.Color {
			pal := theme.For()
			m := mark()
			if m == MarkQuiet {
				return pal.TextFaint
			}
			return m.Color(pal)
		}),
	)
}

func Avatar(svg *ui.SVG, m Mark) {
	AvatarDynamic(func() *ui.SVG { return svg }, func() Mark { return m })
}

func AvatarDynamic(svg func() *ui.SVG, mark func() Mark) {
	ui.Box().Style(
		s.Width(24), s.Height(24), s.Radius(7), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			col := mark().Color(pal)
			return s.Of(s.Background(col.Alpha(0.14)), s.TextColor(col))
		}),
	).Children(func() {
		ui.Icon(svg).Style(s.Width(13), s.Height(13))
	})
}

func OnOff(online bool) (Mark, string) {
	if online {
		return MarkGood, locales.Online()
	}
	return MarkQuiet, locales.Offline()
}

type EmptySpec struct {
	Icon          *ui.SVG
	Title, Detail string
	Command       string
	Action        string
	Run           func()
}

func EmptyState(e EmptySpec) {
	ui.Column().Key("empty").Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(24), s.Gap(8),
	).Children(func() {
		ui.Icon(e.Icon).Style(s.Width(28), s.Height(28), s.TextColor(theme.TextFaint), s.Margin(0, 0, 8, 0))
		ui.Text(e.Title).Style(s.FontSize(17), s.FontWeight(600), s.TextColor(theme.Text), s.TextAlign(s.Center))
		ui.Text(e.Detail).Style(s.FontSize(13), s.TextColor(theme.TextMuted), s.MaxWidth(400), s.TextAlign(s.Center), s.LineHeight(1.45))
		if e.Command != "" {
			ui.Text(e.Command).Selectable().Style(
				s.Font("monospace"), s.FontSize(12), s.TextColor(theme.Text),
				s.Padding(8, 12), s.Radius(8), s.Background(theme.Panel),
				s.BorderWidth(1), s.BorderColor(theme.Divider), s.Margin(10, 0, 0, 0),
			)
		}
		if e.Action != "" {
			ui.Row().Style(s.Margin(10, 0, 0, 0)).Children(func() {
				Button(e.Action, PrimaryButton, false, e.Run)
			})
		}
	})
}
