package workflows

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/austiecodes/solax/apps/desktop/internal/data/local"
	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/protocol"
)

const prefsSection = "workflows"

type prefs struct {
	WorkflowView string `json:"workflowView,omitempty"`
}

type Page struct {
	rem     *remote.State
	store   *local.Store
	confirm *widget.Confirm
	errText func(error) string
	report  func(string)
	open    func(loc string)
	code    markdown.Options

	view   *ui.Signal[string]
	args   *ui.Signal[string]
	answer *ui.Signal[string]
	tab    *ui.Signal[string]
	busy   *ui.Signal[bool]
	unfold *ui.Set[string]
	rounds *ui.Signal[map[string]int]
}

func New(rem *remote.State, store *local.Store, confirm *widget.Confirm, errText func(error) string, report func(string), open func(loc string)) *Page {
	var pr prefs
	store.Read(prefsSection, &pr)
	v := pr.WorkflowView
	if v != viewRail {
		v = viewGraph
	}
	return &Page{
		rem: rem, store: store, confirm: confirm, errText: errText, report: report, open: open,
		code: markdown.Options{
			Theme:     &markdown.Theme{FontSize: 13},
			CodeBlock: func(b *markdown.CodeBlockView) { b.Body() },
		},
		view:   ui.NewSignal(v),
		args:   ui.NewSignal(""),
		answer: ui.NewSignal(""),
		tab:    ui.NewSignal(""),
		busy:   ui.NewSignal(false),
		unfold: ui.NewSet[string](),
		rounds: ui.NewSignalFunc(map[string]int{}, nil),
	}
}

func (p *Page) Reset() {
	p.args.Set("")
	p.answer.Set("")
	p.tab.Set("")
	p.busy.Set(false)
	p.unfold.Clear()
	p.rounds.Set(map[string]int{})
}

func (p *Page) Entered(loc string) {
	if loc == route.Workflows() {
		p.rem.ReloadWorkflows()
	}
}

func (p *Page) setView(v string) {
	p.view.Set(v)
	p.store.Write(prefsSection, prefs{WorkflowView: v})
}

func (p *Page) Status() {
	rev := widget.Track(p.rem)
	type stat struct {
		live int
		asks bool
	}
	st := ui.NewMemo(func() stat {
		_ = rev.Get()
		var out stat
		for _, w := range p.rem.Workflows().Runs {
			if w.State.Active() {
				out.live++
			}
			out.asks = out.asks || w.State == protocol.WorkflowWaiting
		}
		return out
	})
	ui.Show(func() bool { return st.Get().asks }, func() {
		widget.StatusIcon("waiting", false, 12)
	}, func() {
		ui.Show(func() bool { return st.Get().live > 0 }, func() {
			ui.Text(func() string { return text.Count(st.Get().live) }).Style(
				s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"),
			)
		})
	})
}

func (p *Page) List(r *ui.Route) {
	r.Title(locales.NavWorkflows())
	p.list()
}

func (p *Page) View(r *ui.Route) {
	ref := r.Param("ref")
	inPanel := widget.InPanel()
	rev := widget.Track(p.rem)
	rt := widget.Router()

	// Clear per-item form fields when opening a new workflow ref.
	if p.answer.Peek() != "" || p.args.Peek() != "" {
		c := ui.Current()
		c.Post(func() {
			p.answer.Set("")
			p.args.Set("")
		})
	}

	r.Title(func() string {
		_ = rev.Get()
		switch it, _ := p.rem.Workflow(ref); {
		case it.Run != nil && it.Run.ID == ref:
			return it.Run.Title
		case it.Saved != nil && it.Saved.Name == ref:
			return it.Saved.Name
		default:
			return ref
		}
	})

	kind := ui.NewMemo(func() string {
		_ = rev.Get()
		switch it, _ := p.rem.Workflow(ref); {
		case it.Run != nil && it.Run.ID == ref:
			return "run"
		case it.Saved != nil && it.Saved.Name == ref:
			return "saved"
		default:
			return "missing"
		}
	})

	ui.DynamicOn(kind.Get, func(k string) {
		widget.WithPanelIf(inPanel, func() {
			switch k {
			case "run":
				p.runDetail(ref, rev, rt)
			case "saved":
				p.savedDetail(ref, rev, rt)
			default:
				widget.Missing(func() widget.MissingSpec {
					_ = rev.Get()
					conn := p.rem.Conn()
					return widget.MissingSpec{
						Icon: icon.Workflow, ID: ref,
						Loaded: p.rem.Loaded(), Offline: conn.State == remote.Disconnected,
						Gone: p.rem.WorkflowNotFound(ref), Error: p.errText(conn.Err),
						Title: locales.WorkflowNotFound(), Open: p.open,
					}
				})
			}
		})
	})
}

func (p *Page) list() {
	rev := widget.Track(p.rem)
	rt := widget.Router()
	list := func() protocol.WorkflowList {
		_ = rev.Get()
		return p.rem.Workflows()
	}
	runs := func() []protocol.Workflow { return list().Runs }
	saved := func() []protocol.SavedWorkflow { return list().Saved }
	empty := ui.NewMemo(func() bool {
		l := list()
		return len(l.Runs) == 0 && len(l.Saved) == 0
	})
	spec := widget.PageSpec{
		Icon: icon.Workflow, Title: locales.NavWorkflows(), Sub: locales.WorkflowsSubtitle(),
		Actions: func() { widget.IconButton(icon.Reload, locales.Refresh(), p.rem.ReloadWorkflows) },
	}
	ui.Show(empty, func() {
		widget.TopBar(spec.Actions)
		widget.EmptyState(widget.EmptySpec{
			Icon: icon.Workflow, Title: locales.WorkflowsEmptyTitle(), Detail: locales.WorkflowsEmptyDetail(),
			Command: "solax workflow run review.ts",
			Action:  locales.ChatPlaceholder(), Run: func() {
				if rt != nil {
					rt.Push(route.Chat())
				}
			},
		})
	}, func() {
		widget.ShowPage(spec, func() {
			widget.Section("runs", widget.SectionSpec{
				Title:     locales.WorkflowRuns(),
				CountFunc: func() string { return text.Count(len(runs())) },
			}, func() { runList(p.open, runs) })
			widget.Section("saved", widget.SectionSpec{
				Title:     locales.WorkflowSaved(),
				CountFunc: func() string { return text.Count(len(saved())) },
				Desc:      locales.WorkflowSavedHelp(),
			}, func() { savedList(p.open, saved) })
		})
	})
}

type runRow struct {
	ID, Name, Title string
	State           protocol.WorkflowState
	CreatedAt       time.Time
}

func runList(open func(loc string), runs func() []protocol.Workflow) {
	ui.Show(func() bool { return len(runs()) == 0 }, func() {
		widget.Note(locales.WorkflowRunsEmpty())
	})
	ui.ForStore(func() []runRow {
		items := runs()
		rows := make([]runRow, len(items))
		for i, w := range items {
			rows[i] = runRow{ID: w.ID, Name: w.Name, Title: w.Title, State: w.State, CreatedAt: w.CreatedAt}
		}
		return rows
	}, func(w runRow) string { return w.ID }, func(w *ui.Store[runRow]) {
		id := w.Peek().ID
		target := route.Workflow(id)
		title := w.Select(func(w *runRow) string { return w.Title })
		name := w.Select(func(w *runRow) string { return w.Name })
		state := w.Select(func(w *runRow) protocol.WorkflowState { return w.State })
		at := w.Select(func(w *runRow) time.Time { return w.CreatedAt })
		widget.ListItem(id, func() bool { return widget.PanelShows(target) }, title, func() {
			if open != nil {
				open(target)
			}
		}, func() {
			widget.StatusIconDynamic(func() string { return string(state.Get()) }, func() bool { return false }, 15)
			ui.Text(title).Style(s.FontSize(13.5), s.TextColor(theme.Text), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
			ui.Show(func() bool { return state.Get() == protocol.WorkflowWaiting }, func() {
				widget.Chip(locales.WorkflowAsks(), widget.MarkWarn)
			})
			ui.Show(func() bool { return name.Get() != "" && name.Get() != title.Get() }, func() {
				widget.Chip(name, widget.MarkQuiet)
			})
			ui.Text(func() string { return text.Ago(at.Get()) }).Style(
				s.FontSize(12), s.TextColor(theme.TextFaint), s.FontFeatures("tnum"),
				s.SingleLine(true), s.TextAlign(s.End), s.Width(80), s.NoShrink(true),
			)
		})
	})
}

type savedRow struct{ Name, Description string }

func savedList(open func(loc string), saved func() []protocol.SavedWorkflow) {
	ui.Show(func() bool { return len(saved()) == 0 }, func() {
		widget.Note(locales.WorkflowSavedEmpty())
	})
	ui.ForStore(func() []savedRow {
		items := saved()
		rows := make([]savedRow, len(items))
		for i, w := range items {
			rows[i] = savedRow{Name: w.Name, Description: w.Description}
		}
		return rows
	}, func(w savedRow) string { return w.Name }, func(w *ui.Store[savedRow]) {
		name := w.Peek().Name
		target := route.Workflow(name)
		desc := w.Select(func(w *savedRow) string { return w.Description })
		widget.ListItem("saved-"+name, func() bool { return widget.PanelShows(target) }, name, func() {
			if open != nil {
				open(target)
			}
		}, func() {
			ui.Text(name).Style(s.FontSize(13.5), s.FontWeight(600), s.TextColor(theme.Text), s.SingleLine(true), s.NoShrink(true))
			ui.Text(desc).Style(s.FontSize(13), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
		})
	})
}

func (p *Page) savedDetail(ref string, rev *ui.Signal[uint64], rt *ui.Router) {
	item := func() (protocol.SavedWorkflow, []protocol.Workflow) {
		_ = rev.Get()
		it, _ := p.rem.Workflow(ref)
		if it.Saved == nil {
			return protocol.SavedWorkflow{}, nil
		}
		return *it.Saved, it.Runs
	}
	push := func(loc string) {
		if rt != nil {
			rt.Push(loc)
		} else if p.open != nil {
			p.open(loc)
		}
	}
	widget.ShowPage(widget.PageSpec{
		Icon: icon.Workflow,
		TitleFunc: func() string {
			sw, _ := item()
			return sw.Name
		},
		SubFunc: func() string {
			sw, _ := item()
			return sw.Description
		},
	}, func() {
		widget.Section("start", widget.SectionSpec{
			Title: locales.WorkflowRunTitle(), Desc: locales.WorkflowRunHelp(),
			Footer: func() {
				widget.Button(locales.WorkflowRun(), widget.PrimaryButton, p.busy, func() {
					if it, ok := p.rem.Workflow(ref); ok && it.Saved != nil {
						p.startSaved(it.Saved.Name)
					}
				})
			},
		}, func() {
			ui.Dynamic(func() {
				sw, _ := item()
				if sw.Meta.WhenToUse != "" {
					widget.Row("when", locales.WorkflowWhen(), sw.Meta.WhenToUse, nil)
				}
				for i, ph := range sw.Meta.Phases {
					widget.Row("phase-"+ph.Title, locales.WorkflowPhase(i+1, ph.Title), ph.Detail, nil)
				}
			})
			widget.StackRow("args", locales.WorkflowArgs(), locales.WorkflowArgsHelp(), func() {
				widget.TextArea(p.args, `{"goal": "…"}`, 72)
			})
		})
		runs := func() []protocol.Workflow { _, list := item(); return list }
		widget.Section("runs", widget.SectionSpec{
			Title:     locales.WorkflowRuns(),
			CountFunc: func() string { return text.Count(len(runs())) },
		}, func() { runList(push, runs) })

		ui.Dynamic(func() {
			sw, _ := item()
			if sw.Source != "" {
				widget.Section("script", widget.SectionSpec{Title: locales.WorkflowScript()}, func() {
					p.codeView("ts", sw.Source)
				})
			}
		})
	})
}

func (p *Page) startSaved(name string) {
	req := protocol.StartWorkflowRequest{Name: name}
	if a := strings.TrimSpace(p.args.Peek()); a != "" {
		if !json.Valid([]byte(a)) {
			p.report(locales.WorkflowArgsInvalid())
			return
		}
		req.Args = json.RawMessage(a)
	}
	p.start(req)
}

func (p *Page) resume(w protocol.Workflow) {
	p.start(protocol.StartWorkflowRequest{Resume: w.ID})
}

func (p *Page) start(req protocol.StartWorkflowRequest) {
	p.busy.Set(true)
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		w, err := c.StartWorkflow(ctx, req)
		return func() {
			p.rem.UpsertWorkflow(w)
			p.open(route.Workflow(w.ID))
		}, err
	}, func(error) { p.busy.Set(false) })
}

func (p *Page) cancel(id string) {
	p.confirm.Ask(widget.Question{
		Title: locales.WorkflowCancelQuestion(), Detail: locales.WorkflowCancelDetail(),
		Action: locales.WorkflowCancel(), Keep: locales.WorkflowKeep(), Destroy: true,
		Run: func() {
			p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
				nw, err := c.CancelWorkflow(ctx, id)
				return func() { p.rem.UpsertWorkflow(nw) }, err
			}, nil)
		},
	})
}
