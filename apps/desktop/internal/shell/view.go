package shell

import (
	"math"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
)

var sidebarMotion = ui.Animation{Duration: 260 * time.Millisecond, Ease: ui.CubicBezier(0.25, 1, 0.5, 1)}

func (sh *Shell) View() {
	c := ui.Current()
	theme.SyncDark(c)
	remRev := widget.Track(sh.rem)
	tb := c.TitleBar()
	winSize := c.Size()

	sideAnim := ui.AnimateTo(func() float32 { return b2f(!sh.sidebarHidden.Get()) }, sidebarMotion)
	sideW := ui.NewMemo(func() float32 { return round(sh.sidebarWidth.Get() * unit(sideAnim.Get())) })
	shown := ui.NewMemo(func() float32 {
		w := sh.sidebarWidth.Get()
		if w == 0 {
			return 0
		}
		return sideW.Get() / w
	})
	full := ui.NewMemo(func() float32 {
		winW := winSize.Get().Width
		wanted := sh.panelWidthSig.Get()
		if sh.panel.wide.Get() {
			wanted = winW
		}
		return panelWidth(winW-sideW.Get(), wanted)
	})
	panelAnim := ui.AnimateTo(func() float32 { return b2f(sh.panel.shown.Get()) }, sidebarMotion)
	panelW := ui.NewMemo(func() float32 { return round(full.Get() * unit(panelAnim.Get())) })

	type routers struct {
		main  *ui.Router
		panel *ui.Router
	}
	ui.Watch(func() routers {
		return routers{main: sh.main.Get(), panel: sh.panel.router.Get()}
	}, func(rt, _ routers) {
		ch := widget.Chrome{
			SidebarShown:  shown.Get,
			ToggleSidebar: func() { sh.Run("sidebar.toggle") },
			Main:          rt.main,
			Panel:         rt.panel,
			PanelShown:    sh.panel.shown.Get,
			PanelWide:     sh.panel.wide.Get,
			WidenPanel:    sh.panel.widen,
			ClosePanel:    sh.panel.close,
		}
		if rt.panel != nil {
			ch.ShowPanel = sh.panel.toggle
		}
		widget.SetChrome(ch)
	})

	ui.Watch(func() place {
		cur := place{Location: sh.main.Get().Location()}
		if loc, ok := sh.panel.location(); ok {
			cur.Detail = loc
		}
		return cur
	}, func(cur, _ place) {
		sh.handleRoute(cur)
	})

	ui.Themed(func() *ui.Theme {
		base := c.Theme()
		return theme.UI(base, theme.ForDark(base.Dark))
	}).Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Transparent)).Children(func() {
		row := ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch))
		theme.Backdrop(row)
		row.Children(func() {
			ui.Row().Key("sidebar").Style(
				s.Width(func() s.Length { return s.Px(sideW.Get()) }),
				s.NoShrink(true), s.Align(s.Stretch), s.Overflow(s.ClipX),
			).Children(func() {
				ui.Show(func() bool { return sideW.Get() > 0 }, func() {
					ui.Column().Style(
						s.Width(func() s.Length { return s.Px(sh.sidebarWidth.Get()) }),
						s.NoShrink(true),
						s.Dynamic(func() s.Attr {
							return s.Margin(0, 0, 0, sideW.Get()-sh.sidebarWidth.Get())
						}),
						s.Opacity(func() float32 { return 0.4 + 0.6*shown.Get() }),
					).Children(func() { sh.sidebar(tb, remRev) })
				})
			})

			ui.Column().Key("main").Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Show(func() bool { return shown.Get() > 0.01 }, func() {
					sh.resizeHandle()
				})
				ui.Column().Key("pane").Style(
					s.Grow(1), s.MinHeight(0), s.Background(theme.Card), s.Overflow(s.Clip),
					s.Dynamic(func() s.Attr {
						if sideW.Get() > 0 {
							return s.Of(s.BorderWidth(0, 0, 0, 1), s.BorderColor(theme.For().Divider))
						}
						return s.BorderWidth(0)
					}),
				).Children(func() {
					sh.bannerView()
					ui.DynamicOn(sh.gen.Get, func(_ int) {
						sh.main.Peek().View(func(r *ui.Route) { sh.mainPage(r) })
					})
				})
			})

			ui.Show(func() bool { return panelW.Get() > 0 && sh.panel.router.Get() != nil }, func() {
				ui.Row().Key("panel").Style(
					s.Width(func() s.Length { return s.Px(panelW.Get()) }),
					s.NoShrink(true), s.Align(s.Stretch), s.Overflow(s.ClipX),
				).Children(func() {
					ui.Column().Style(
						s.Width(func() s.Length { return s.Px(full.Get()) }),
						s.NoShrink(true), s.Background(theme.Card),
						s.BorderWidth(0, 0, 0, 1), s.BorderColor(theme.Divider), s.Overflow(s.Clip),
					).Children(func() {
						sh.panelHandle(full)
						ui.DynamicOn(sh.panel.gen.Get, func(_ int) {
							if rt := sh.panel.router.Peek(); rt != nil {
								rt.View(func(r *ui.Route) {
									widget.WithPanel(func() { sh.detailPage(r) })
								})
							}
						})
					})
				})
			})
		})

		for _, view := range sh.overlays {
			view()
		}
	})
}

func (sh *Shell) mainPage(r *ui.Route) {
	for _, p := range sh.pages {
		if p.pane == Main && r.Match(p.pattern) {
			p.view(r)
			return
		}
	}
	c := ui.Current()
	loc := ui.Untrack(sh.main.Peek().Location)
	c.Post(func() {
		if sh.paneOf(loc) == Detail {
			sh.panel.open(loc)
		}
		sh.main.Peek().Replace(route.Chat())
	})
}

func (sh *Shell) detailPage(r *ui.Route) {
	for _, p := range sh.pages {
		if p.pane == Detail && r.Match(p.pattern) {
			p.view(r)
			return
		}
	}
	c := ui.Current()
	rt := sh.panel.router.Peek()
	var loc string
	if rt != nil {
		loc = ui.Untrack(rt.Location)
	}
	c.Post(func() {
		if loc != "" && sh.paneOf(loc) == Main {
			sh.main.Peek().Push(loc)
		}
		sh.panel.clear()
	})
}

func (sh *Shell) detailPath() string {
	if loc, shown := sh.panel.location(); shown {
		return pathOf(loc)
	}
	return ""
}

func (sh *Shell) peekDetailPath() string {
	if loc, shown := sh.panel.peekLocation(); shown {
		return pathOf(loc)
	}
	return ""
}

func (sh *Shell) sidebar(tb ui.Reader[ui.TitleBar], remRev *ui.Signal[uint64]) {
	mainPath := func() string { return sh.main.Get().Path() }
	ui.Row().DragWindow().Style(
		s.Height(widget.HeaderH), s.NoShrink(true), s.Align(s.Center), s.Gap(6),
		s.Dynamic(func() s.Attr {
			return s.Padding(0, 10, 0, max(tb.Get().Left, 16))
		}),
	).Children(func() {
		ui.Spacer()
		widget.IconButton(icon.Sidebar, text.Tip(locales.HideSidebar(), "sidebar.toggle"), func() { sh.Run("sidebar.toggle") })
	})
	ui.Column().Key("nav").Style(s.NoShrink(true), s.Padding(0, 8), s.Gap(1)).Children(func() {
		for _, n := range sh.nav {
			sh.navRow(n, mainPath)
		}
	})
	ui.ScrollView().Key("sections").DragWindow().Style(
		s.Grow(1), s.Padding(0, 8, 12, 8), s.Gap(1),
	).Children(func() {
		for _, sec := range sh.sections {
			sec(sh.detailPath)
		}
	})
	sh.footer(mainPath, remRev)
}

func (sh *Shell) navRow(n NavItem, mainPath func() string) {
	label := text.ActionTitle(n.Action)
	selected := func() bool {
		p := mainPath()
		return p == n.Path || (n.Path == "/chat" && strings.HasPrefix(p, "/chat/"))
	}
	row := widget.SideRow(n.Path, selected).Label(label).Tooltip(text.Tip(label, n.Action))
	row.Children(func() {
		ui.Icon(n.Icon).Style(
			s.Width(14), s.Height(14), s.NoShrink(true),
			s.TextColor(func() s.Color {
				pal := theme.For()
				if selected() {
					return pal.Text
				}
				return pal.TextMuted
			}),
		)
		ui.Text(label).Style(
			s.FontSize(13), s.TextColor(theme.Text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0),
		)
		if n.Status != nil {
			n.Status()
		}
	})
	row.OnClick(func() {
		if ui.Untrack(mainPath) != n.Path {
			sh.Open(n.Path)
		}
	})
}

func (sh *Shell) footer(mainPath func() string, remRev *ui.Signal[uint64]) {
	ui.Row().DragWindow().Style(
		s.Height(44), s.NoShrink(true), s.Padding(0, 8, 4, 8), s.Gap(2), s.Align(s.Center),
	).Children(func() {
		gear := widget.IconButton(icon.Gear, text.Tip(locales.Settings(), "settings.open"), func() { sh.Run("settings.open") })
		gear.Style(s.Dynamic(func() s.Attr {
			if mainPath() == route.Settings() {
				pal := theme.For()
				return s.Of(s.Background(pal.RowSelected), s.TextColor(pal.Text))
			}
			return s.Attr{}
		}))
		if sh.Handles("palette.open") {
			widget.IconButton(icon.Search, text.Tip(locales.GoTo(), "palette.open"), func() { sh.Run("palette.open") })
		}
		widget.IconButton(icon.Reload, text.Tip(locales.ActionReload(), "data.reload"), func() { sh.Run("data.reload") })
		ui.Spacer()
		ui.Show(func() bool {
			_ = remRev.Get()
			return sh.rem.Conn().State != remote.Connected
		}, func() {
			sh.connNote(remRev)
		})
	})
}

func (sh *Shell) connNote(remRev *ui.Signal[uint64]) {
	conn := ui.NewMemo(func() remote.Conn {
		_ = remRev.Get()
		return sh.rem.Conn()
	})
	tip := func() string {
		cn := conn.Get()
		t := cn.Server
		if cn.Err != nil {
			t += "\n" + ErrorText(cn.Err)
		}
		return t
	}
	ui.Row().Key("conn").Tooltip(tip).Style(
		s.Gap(7), s.Padding(0, 6), s.Align(s.Center), s.MinWidth(0), s.Shrink(1),
	).Children(func() {
		ui.Box().Style(
			s.Width(7), s.Height(7), s.Radius(3.5), s.NoShrink(true),
			s.Background(func() s.Color {
				pal := theme.For()
				if conn.Get().State == remote.Connecting {
					return pal.Attention
				}
				return pal.Danger
			}),
		)
		ui.Text(func() string { return text.StateWord(conn.Get().State) }).Style(
			s.FontSize(12), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
		)
	})
}

func (sh *Shell) resizeHandle() {
	var dragging bool
	var startX, startW float32
	ui.Box().Key("resize").KeepFocus().Style(
		s.Position(s.Absolute), s.Left(-4), s.Top(0), s.Bottom(0), s.Width(9), s.Cursor(s.CursorResizeColumn),
	).OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Clicks == 2 {
				dragging = false
				sh.look.SidebarWidth = defaultSidebar
				sh.saveLook()
				return
			}
			dragging = true
			startX = ev.Window.X
			startW = sh.sidebarWidth.Peek()
		case ui.PointerMove:
			if !dragging {
				return
			}
			w := min(max(startW+(ev.Window.X-startX), minSidebar), maxSidebar)
			sh.look.SidebarWidth = w
			sh.sidebarWidth.Set(w)
		case ui.PointerRelease, ui.PointerCancel:
			if dragging {
				dragging = false
				sh.saveLook()
			}
		}
	})
}

func panelWidth(room, wanted float32) float32 {
	return max(min(wanted, room-minMain), min(minPanel, round(room*panelShare)))
}

func (sh *Shell) panelHandle(full *ui.Memo[float32]) {
	var dragging bool
	var startX, startW float32
	ui.Box().Key("panel-resize").KeepFocus().Style(
		s.Position(s.Absolute), s.Left(0), s.Top(0), s.Bottom(0), s.Width(6), s.Cursor(s.CursorResizeColumn),
	).OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Clicks == 2 {
				dragging = false
				sh.look.PanelWidth = defaultPanel
				sh.panel.wide.Set(false)
				sh.saveLook()
				return
			}
			dragging = true
			startX = ev.Window.X
			startW = full.Peek()
			sh.panel.wide.Set(false)
		case ui.PointerMove:
			if !dragging {
				return
			}
			w := min(max(startW-(ev.Window.X-startX), minPanel), maxPanel)
			sh.look.PanelWidth = w
			sh.panelWidthSig.Set(w)
		case ui.PointerRelease, ui.PointerCancel:
			if dragging {
				dragging = false
				sh.saveLook()
			}
		}
	})
}

func unit(v float32) float32 { return min(max(v, 0), 1) }

func b2f(b bool) float32 {
	if b {
		return 1
	}
	return 0
}

func round(v float32) float32 { return float32(math.Round(float64(v))) }
