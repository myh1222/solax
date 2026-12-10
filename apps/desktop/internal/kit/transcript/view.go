package transcript

import (
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

const (
	stepsW = 640
	stepsH = 240
	fadeH  = 24
	eventW = 520
)

var fadeEnds = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
	{Color: s.Transparent, At: 0}, {Color: s.RGB(0, 0, 0), At: 0.025},
	{Color: s.RGB(0, 0, 0), At: 0.95}, {Color: s.Transparent, At: 1},
}}

type fold struct {
	open *ui.Signal[bool]
	set  bool
}

type Viewer struct {
	Task func(id string) (protocol.Task, bool)
	Run  func(id string) (protocol.Workflow, bool)
	Open func(loc string)

	folds map[string]*fold
}

func (v *Viewer) Reset() { v.folds = nil }

func (v *Viewer) open(loc string) {
	if v.Open != nil {
		v.Open(loc)
	}
}

func (v *Viewer) foldFor(key string, auto bool) *fold {
	f := v.folds[key]
	if f == nil {
		if v.folds == nil {
			v.folds = map[string]*fold{}
		}
		f = &fold{open: ui.NewSignal(auto)}
		v.folds[key] = f
	}
	return f
}

func (v *Viewer) View(blocks func() []Block, empty func()) {
	all := ui.NewMemoFunc(blocks, blocksEqual)
	byKey := ui.NewMemoFunc(func() map[string]Block {
		bs := all.Get()
		m := make(map[string]Block, len(bs))
		for _, b := range bs {
			m[b.key] = b
		}
		return m
	}, nil)
	keys := ui.NewMemoFunc(func() []string {
		bs := all.Get()
		out := make([]string, len(bs))
		for i, b := range bs {
			out[i] = b.key
		}
		return out
	}, slices.Equal)

	ui.Column().Key("transcript").Style(s.Grow(1), s.MinHeight(0)).Children(func() {
		ui.Show(func() bool { return len(keys.Get()) == 0 && empty != nil }, func() {
			empty()
		}, func() {
			list := ui.List(keys, func(k string) string { return k }, func(k string, _ ui.ListRow) {
				blk := ui.NewMemoFunc(func() Block { return byKey.Get()[k] }, blockEqual)
				ui.Row().Style(s.Justify(s.Center)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MaxWidth(widget.ReadW)).Children(func() {
						v.blockView(k, blk)
					})
				})
			}).FollowEnd().FollowAnimation(ui.Smooth).Style(
				s.Grow(1), s.Padding(12, widget.Gutter, 28, widget.Gutter), s.Gap(18),
			)
			list.Mask(ui.Mask{Image: fadeEnds})

			ui.Show(func() bool { return len(keys.Get()) > 0 && !list.AtEnd() }, func() {
				ui.Row().Key("to-end").Style(
					s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(10), s.Justify(s.Center),
				).Children(func() {
					ui.ButtonBase().Key("end").Label(locales.ScrollToEnd()).Style(
						s.Width(32), s.Height(32), s.Radius(16), s.Align(s.Center), s.Justify(s.Center),
						s.Background(theme.Popover),
						theme.Floating(),
						s.Dynamic(func() s.Attr {
							pal := theme.For()
							return s.Of(s.TextColor(pal.TextMuted), s.Hover(s.TextColor(pal.Text)))
						}),
					).Children(func() {
						ui.Icon(icon.ArrowDown).Style(s.Width(14), s.Height(14))
					}).OnClick(func() { list.ScrollToEnd() })
				})
			})
		})
	})
}

func (v *Viewer) blockView(key string, blk *ui.Memo[Block]) {
	switch blk.Peek().kind {
	case blockUser:
		ui.Row().Style(s.Justify(s.End), s.Padding(0, 0, 0, 96)).Children(func() {
			ui.Text(func() string { return blk.Get().text }).Selectable().Style(
				s.FontSize(14), s.LineHeight(1.5), s.TextColor(theme.Text),
				s.Padding(8, 14), s.Radius(16), s.Background(theme.Chip), s.MinWidth(0),
			)
		})
	case blockReply:
		ui.Column().Selectable().Children(func() {
			if blk.Peek().live {
				markdown.Stream(
					func() string { return blk.Get().text },
					func() bool { return !blk.Get().live },
					&replyMarkdown,
				)
				return
			}
			markdown.View(func() string { return blk.Get().text }, &replyMarkdown)
		})
	case blockSteps:
		v.stepsView(key, blk)
	case blockNote:
		noteView(blk)
	case blockEvent:
		v.eventView(blk)
	case blockWorking:
		workingView()
	}
}

func noteView(blk *ui.Memo[Block]) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Show(func() bool { return blk.Get().warn }, func() {
			widget.StatusIcon("failed", true, 14)
		})
		ui.Text(func() string { return blk.Get().text }).Selectable().Style(
			s.FontSize(12.5), s.MinWidth(0),
			s.TextColor(func() s.Color {
				pal := theme.For()
				if blk.Get().warn {
					return pal.Danger
				}
				return pal.TextMuted
			}),
		)
	})
}

func (v *Viewer) eventView(blk *ui.Memo[Block]) {
	type eventInfo struct {
		svg      *ui.SVG
		name     string
		state    string
		detail   string
		action   string
		target   string
		question bool
	}
	info := ui.NewMemo(func() eventInfo {
		ev := blk.Get().ev
		out := eventInfo{
			svg:    icon.Agent,
			name:   ev.name,
			state:  ev.state,
			action: locales.OpenTask(),
			target: route.Task(ev.id),
		}
		switch ev.kind {
		case "task":
			code := ev.code
			if v.Task != nil {
				if j, ok := v.Task(ev.id); ok {
					out.detail = j.Title
					if j.Number > 0 {
						out.detail = j.Label(j.Title)
						return out
					}
				}
			}
			if code != "" {
				if out.detail != "" {
					out.detail = code + " · " + out.detail
				} else {
					out.detail = code
				}
			}
		case "workflow":
			out.svg, out.action, out.target = icon.Workflow, locales.OpenWorkflow(), route.Workflow(ev.id)
			var w protocol.Workflow
			var known bool
			if v.Run != nil {
				w, known = v.Run(ev.id)
			}
			switch {
			case ev.question != "":
				out.svg, out.detail, out.question = icon.Question, ev.question, true
				if !known || w.State == protocol.WorkflowWaiting {
					out.action = locales.WorkflowAnswer()
				} else {
					out.state = ""
				}
			case ev.state == "failed" && w.Error != "":
				out.detail = w.Error
			}
		}
		return out
	})

	card := ui.ButtonBase().Key("event").Group().Label(func() string {
		in := info.Get()
		return in.name + " " + text.StateWord(in.state) + " " + in.action
	}).Style(
		s.AlignSelf(s.Stretch), s.MaxWidth(eventW),
		s.Padding(10, 14, 10, 10), s.Gap(10), s.Align(s.Center), s.Radius(12), s.BorderWidth(1),
		s.Dynamic(func() s.Attr {
			pal := theme.For()
			if widget.PanelShows(info.Get().target) {
				return s.Of(s.Background(pal.RowSelected), s.BorderColor(s.Transparent))
			}
			return s.Of(s.BorderColor(pal.Divider), s.Hover(s.Background(pal.RowHover)))
		}),
	)
	card.Children(func() {
		widget.AvatarDynamic(
			func() *ui.SVG { return info.Get().svg },
			func() widget.Mark { return runMark(info.Get().state) },
		)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(func() string { return info.Get().name }).Style(
					s.FontSize(13.5), s.FontWeight(600), s.TextColor(theme.Text),
					s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
				)
				ui.Show(func() bool { return info.Get().state != "" }, func() {
					widget.ChipDynamic(
						func() string { return text.StateWord(info.Get().state) },
						func() widget.Mark { return runMark(info.Get().state) },
					)
				})
			})
			ui.Show(func() bool { return info.Get().detail != "" }, func() {
				ui.Text(func() string { return info.Get().detail }).Style(
					s.FontSize(12.5), s.LineHeight(1.4), s.TextColor(theme.TextMuted),
					s.Ellipsis("…"), s.MinWidth(0),
					s.MaxLines(func() int {
						if info.Get().question {
							return 2
						}
						return 1
					}),
				)
			})
		})
		ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true), s.Margin(0, 0, 0, 16)).Children(func() {
			ui.Text(func() string { return info.Get().action }).Style(
				s.FontSize(12.5), s.FontWeight(500), s.SingleLine(true),
				s.Dynamic(func() s.Attr {
					pal := theme.For()
					return s.Of(s.TextColor(pal.TextMuted), s.GroupHover(s.TextColor(pal.Text)))
				}),
			)
			ui.Icon(icon.Chevron).Style(s.Width(8), s.Height(8), s.TextColor(theme.TextFaint))
		})
	})
	card.OnClick(func() { v.open(info.Peek().target) })
}

func runMark(state string) widget.Mark {
	switch state {
	case "done":
		return widget.MarkGood
	case "failed":
		return widget.MarkBad
	case "waiting":
		return widget.MarkWarn
	case "running", "queued":
		return widget.MarkAccent
	}
	return widget.MarkQuiet
}

func (v *Viewer) stepsView(key string, blk *ui.Memo[Block]) {
	f := v.foldFor(key, blk.Peek().live)
	ui.Watch(func() bool { return blk.Get().live }, func(live, _ bool) {
		if !f.set {
			f.open.Set(live)
		}
	})

	p := ui.CollapsibleBase(f.open)
	tr := p.Trigger.Key(key).Group().Label(func() string { return stepsTitle(blk.Get()) }).Style(
		s.Gap(8), s.Align(s.Center), s.Padding(2, 0), s.AlignSelf(s.Start), s.Cursor(s.CursorPointer),
	)
	tr.OnChange(func() { f.set = true })
	tr.Children(func() {
		stepIcons(blk)
		ui.Text(func() string { return stepsTitle(blk.Get()) }).Style(
			s.FontSize(13), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
			s.Dynamic(func() s.Attr {
				pal := theme.For()
				return s.Of(s.TextColor(pal.TextMuted), s.GroupHover(s.TextColor(pal.Text)))
			}),
		)
		ui.Icon(icon.Chevron).Style(
			s.Width(8), s.Height(8), s.TextColor(theme.TextFaint), s.NoShrink(true),
			ui.Animate(&ui.Transition{Animation: ui.Snappy, Pose: true}),
			s.Dynamic(func() s.Attr {
				if f.open.Get() {
					return s.Rotate(90)
				}
				return s.Rotate(0)
			}),
		)
	})
	p.Panel(func(panel ui.Element) {
		stepByID := ui.NewMemoFunc(func() map[string]step {
			ss := blk.Get().steps
			m := make(map[string]step, len(ss))
			for _, st := range ss {
				m[st.id] = st
			}
			return m
		}, nil)
		stepIDs := ui.NewMemoFunc(func() []string {
			ss := blk.Get().steps
			out := make([]string, len(ss))
			for i, st := range ss {
				out[i] = st.id
			}
			return out
		}, slices.Equal)
		ui.Column().Style(
			s.Margin(8, 0, 2, 5), s.MaxWidth(stepsW),
			s.BorderWidth(0, 0, 0, 1), s.BorderColor(theme.Divider),
		).Children(func() {
			l := ui.List(stepIDs, func(id string) string { return id }, func(id string, _ ui.ListRow) {
				st := ui.NewMemoFunc(func() step { return stepByID.Get()[id] }, stepEqual)
				ui.Column().Style(s.Padding(5, 12, 5, 14)).Children(func() { v.stepView(id, st) })
			}).Style(s.MaxHeight(stepsH), s.NoShrink(true))
			if blk.Peek().live {
				l.FollowEnd().FollowAnimation(ui.Smooth)
			}
		})
	})
}

func stepIcons(blk *ui.Memo[Block]) {
	type iconBar struct {
		live  bool
		icons []*ui.SVG
	}
	bar := ui.NewMemoFunc(func() iconBar {
		b := blk.Get()
		var icons []*ui.SVG
		for _, st := range b.steps {
			ic := stepIcon(st)
			if len(icons) == 0 || icons[len(icons)-1] != ic {
				icons = append(icons, ic)
			}
		}
		if len(icons) > 4 {
			icons = icons[len(icons)-4:]
		}
		return iconBar{live: b.live, icons: icons}
	}, func(a, b iconBar) bool {
		return a.live == b.live && slices.Equal(a.icons, b.icons)
	})

	ui.Row().Style(s.NoShrink(true), s.Align(s.Center)).Children(func() {
		ui.Dynamic(func() {
			ib := bar.Get()
			coin := func(i int) ui.Element {
				attrs := []s.Attr{
					s.Width(24), s.Height(24), s.Radius(12), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true),
					s.Background(theme.Card), s.BorderWidth(1), s.BorderColor(theme.Divider), s.TextColor(theme.TextMuted),
				}
				if i > 0 {
					attrs = append(attrs, s.Margin(0, 0, 0, -10))
				}
				return ui.Box().Style(attrs...)
			}
			if ib.live {
				coin(0).Children(func() { widget.StatusIcon("running", false, 12) })
			}
			for i, svg := range ib.icons {
				n := i
				if ib.live {
					n++
				}
				ic := svg
				coin(n).Children(func() { ui.Icon(ic).Style(s.Width(12), s.Height(12)) })
			}
		})
	})
}

func stepIcon(st step) *ui.SVG {
	if st.kind == ir.ItemReasoning {
		return icon.Thought
	}
	switch st.tool.Class {
	case ir.ToolShell, ir.ToolScript:
		return icon.Agent
	case ir.ToolFileRead:
		return icon.Doc
	case ir.ToolFileSearch:
		return icon.Search
	case ir.ToolFileChange:
		return icon.Pencil
	case ir.ToolWeb:
		return icon.Globe
	case ir.ToolSubagent:
		return icon.Sparkles
	}
	return icon.Tool
}

func workingView() {
	ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(2, 0)).Children(func() {
		widget.StatusIcon("running", false, 12)
		ui.Text(locales.ChatWorking()).Style(s.FontSize(13), s.TextColor(theme.TextMuted), s.SingleLine(true))
	})
}

func (v *Viewer) stepView(id string, st *ui.Memo[step]) {
	if st.Peek().kind == ir.ItemReasoning {
		ui.Column().Style(s.Gap(3)).Children(func() {
			ui.Text(func() string {
				cur := st.Get()
				if cur.running() {
					return locales.ThinkingNow()
				}
				return thoughtFor(cur.took)
			}).Style(s.FontSize(13), s.FontWeight(500), s.TextColor(theme.Text))
			ui.Show(func() bool { return st.Get().text != "" }, func() {
				ui.Text(func() string { return st.Get().text }).Selectable().Style(
					s.FontSize(13), s.LineHeight(1.5), s.TextColor(theme.TextMuted),
				)
			})
		})
		return
	}

	hasMore := ui.NewMemo(func() bool {
		t := st.Get().tool
		if t == nil {
			return false
		}
		return strings.TrimSpace(t.Output) != "" || len(t.Files) > 0
	})

	head := func(open *ui.Signal[bool]) {
		ui.Text(func() string { return toolVerb(st.Get().tool) }).Style(
			s.FontSize(13), s.FontWeight(500), s.TextColor(theme.Text), s.SingleLine(true), s.NoShrink(true),
		)
		ui.Text(func() string { return toolArg(st.Get().tool) }).Style(
			s.FontSize(13), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
		)
		ui.Show(func() bool { return st.Get().running() }, func() {
			widget.StatusIcon("running", false, 11)
		}, func() {
			ui.Show(func() bool {
				cur := st.Get()
				return cur.status == ir.StatusFailed || cur.status == ir.StatusDeclined || exitFailed(cur.tool)
			}, func() {
				ui.Text(func() string { return failure(st.Get()) }).Style(
					s.FontSize(11.5), s.TextColor(theme.Danger), s.SingleLine(true), s.NoShrink(true),
				)
			})
		})
		ui.Show(func() bool {
			cur := st.Get()
			return cur.took >= time.Second && !cur.running()
		}, func() {
			ui.Text(func() string { return seconds(st.Get().took) }).Style(
				s.FontSize(11.5), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true),
			)
		})
		if open != nil {
			ui.Icon(icon.Chevron).Style(
				s.Width(8), s.Height(8), s.TextColor(theme.TextFaint), s.NoShrink(true),
				ui.Animate(&ui.Transition{Animation: ui.Snappy, Pose: true}),
				s.Dynamic(func() s.Attr {
					if open.Get() {
						return s.Rotate(90)
					}
					return s.Rotate(0)
				}),
			)
		}
	}

	ui.Show(hasMore, func() {
		f := v.foldFor("step-"+id, false)
		p := ui.CollapsibleBase(f.open)
		tr := p.Trigger.Key("step-"+id).Label(func() string {
			t := st.Get().tool
			return toolVerb(t) + " " + toolArg(t)
		}).Style(s.Gap(6), s.Align(s.Center), s.MinHeight(20), s.Cursor(s.CursorPointer))
		tr.OnChange(func() { f.set = true })
		tr.Children(func() { head(f.open) })
		p.Panel(func(panel ui.Element) {
			ui.Column().Style(
				s.Gap(4), s.Margin(6, 0, 0, 0), s.Padding(8, 10), s.Radius(8), s.Background(theme.Chip),
			).Children(func() {
				ui.Dynamic(func() {
					t := st.Get().tool
					if t == nil {
						return
					}
					for _, fc := range t.Files {
						ui.Text(fc.Op+" "+fc.Path).Selectable().Style(
							s.Font("monospace"), s.FontSize(11.5), s.TextColor(theme.TextMuted),
						)
					}
					if out := strings.TrimSpace(t.Output); out != "" {
						ui.Text(out).Selectable().Style(
							s.Font("monospace"), s.FontSize(11.5), s.LineHeight(1.4), s.TextColor(theme.Text), s.MaxLines(24),
						)
					}
				})
			})
		})
	}, func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinHeight(20)).Children(func() { head(nil) })
	})
}

func blocksEqual(a, b []Block) bool {
	return slices.EqualFunc(a, b, blockEqual)
}

func blockEqual(a, b Block) bool {
	if a.kind != b.kind || a.key != b.key || a.text != b.text || a.live != b.live || a.warn != b.warn || a.ev != b.ev {
		return false
	}
	return slices.EqualFunc(a.steps, b.steps, stepEqual)
}

func stepEqual(a, b step) bool {
	if a.id != b.id || a.kind != b.kind || a.text != b.text || a.status != b.status || a.took != b.took {
		return false
	}
	return toolEqual(a.tool, b.tool)
}

func toolEqual(a, b *ir.ToolCall) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Name != b.Name || a.Class != b.Class || a.Output != b.Output || string(a.Input) != string(b.Input) {
		return false
	}
	if (a.ExitCode == nil) != (b.ExitCode == nil) {
		return false
	}
	if a.ExitCode != nil && *a.ExitCode != *b.ExitCode {
		return false
	}
	return slices.Equal(a.Files, b.Files)
}

func exitFailed(t *ir.ToolCall) bool { return t != nil && t.ExitCode != nil && *t.ExitCode != 0 }

func failure(st step) string {
	switch {
	case st.status == ir.StatusDeclined:
		return locales.StepDeclined()
	case st.tool != nil && st.tool.ExitCode != nil && *st.tool.ExitCode != 0:
		return locales.StepExit(*st.tool.ExitCode)
	}
	return locales.StateFailed()
}

// Keep the default click behavior for web links and document anchors.
var replyMarkdown = markdown.Options{LinkMenu: localFileMenu}

func localLinkPath(dest string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(dest))
	if err != nil || u.Host != "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "" && scheme != "file" {
		return "", false
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.ContainsRune(u.Path, 0) {
		return "", false
	}
	return filepath.Clean(u.Path), true
}

func localFileMenu(m *ui.Menu, dest string) {
	path, ok := localLinkPath(dest)
	if !ok {
		return
	}
	c := ui.Current()
	m.EditItems()
	m.Item(locales.CopyLocalPath()).OnClick(func() { c.WriteClipboard(path) })
	if runtime.GOOS == "darwin" {
		m.Item(locales.RevealLocalFile()).OnClick(func() {
			// Finder reveals the path. It does not launch the file.
			go func() { _ = exec.Command("/usr/bin/open", "-R", path).Run() }()
		})
	}
}
