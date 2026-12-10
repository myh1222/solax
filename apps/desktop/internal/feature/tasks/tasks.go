package tasks

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/transcript"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

type Page struct {
	rem     *remote.State
	confirm *widget.Confirm
	errText func(error) string
	open    func(loc string)

	viewer   transcript.Viewer
	draft    *ui.Signal[string]
	stopping bool
}

func New(rem *remote.State, confirm *widget.Confirm, errText func(error) string, open func(loc string)) *Page {
	return &Page{
		rem: rem, confirm: confirm, errText: errText, open: open,
		viewer: transcript.Viewer{Task: rem.Task, Run: rem.Run},
		draft:  ui.NewSignal(""),
	}
}

func (p *Page) Reset() {
	p.draft.Set("")
	p.viewer.Reset()
}

func (p *Page) View(r *ui.Route) {
	id := r.Param("id")
	inPanel := widget.InPanel()
	rev := widget.Track(p.rem)

	// Each route page is mounted once per task ID, so reset the draft for a newly opened task.
	draft := p.draft
	if draft.Peek() != "" {
		c := ui.Current()
		c.Post(func() { draft.Set("") })
	}
	r.Title(func() string {
		_ = rev.Get()
		if j, ok := p.rem.Task(id); ok {
			return j.Label(j.Title)
		}
		return id
	})

	found := ui.NewMemo(func() bool {
		_ = rev.Get()
		_, ok := p.rem.Task(id)
		return ok
	})

	ui.Show(found, func() {
		widget.WithPanelIf(inPanel, func() { p.detail(id, rev) })
	}, func() {
		widget.WithPanelIf(inPanel, func() {
			widget.Missing(func() widget.MissingSpec {
				_ = rev.Get()
				conn := p.rem.Conn()
				return widget.MissingSpec{
					Icon: icon.Tasks, ID: id,
					Loaded: p.rem.Loaded(), Offline: conn.State == remote.Disconnected,
					Gone: p.rem.TaskNotFound(id), Error: p.errText(conn.Err),
					Title: locales.TaskNotFound(), Open: p.open,
				}
			})
		})
	})
}

func (p *Page) detail(id string, rev *ui.Signal[uint64]) {
	task := func() protocol.Task {
		_ = rev.Get()
		j, _ := p.rem.Task(id)
		return j
	}
	peekTask := func() protocol.Task {
		j, _ := p.rem.Task(id)
		return j
	}

	widget.Header(widget.PageSpec{
		TitleFunc: func() string { return task().Title },
		SubFunc: func() string {
			j := task()
			sub := j.Agent + " · " + text.StateWord(string(j.State))
			return j.Label(sub)
		},
		Actions: func() {
			ui.Show(func() bool { return task().State.Active() }, func() {
				widget.Button(locales.TaskCancel(), widget.PlainButton, false, func() {
					p.askCancel(peekTask())
				})
			})
		},
	})

	p.viewer.View(func() []transcript.Block {
		j := task()
		ses := p.rem.Session(j.SessionID)
		return transcript.WithWorking(
			transcript.TaskBlocks(j, ses.Events, transcript.LiveItems(ses.Live)),
			j.State.Active(),
		)
	}, nil)

	canSteer := func() bool {
		j := task()
		return j.State == protocol.TaskRunning && p.rem.TaskCanSteer(j)
	}

	widget.PendingTray(widget.PendingSpec{
		Inputs: func() []protocol.PendingInput {
			return p.rem.Session(task().SessionID).Inputs
		},
		CanSteer: canSteer,
		ShowFrom: true,
		Steer:    func(inputID string) { p.steerInput(peekTask().SessionID, inputID) },
		Cancel:   func(inputID string) { p.cancelInput(peekTask().SessionID, inputID) },
	})

	widget.Composer{
		Key: "follow-up",
		PlaceholderFunc: func() string {
			j := task()
			switch {
			case j.State == protocol.TaskCancelled:
				return locales.TaskWasCancelled()
			case j.State == protocol.TaskRunning:
				return locales.TaskQueue(j.Agent)
			}
			return locales.TaskFollowUp(j.Agent)
		},
		Draft:    p.draft,
		Commands: func() []ir.Command { return p.rem.TaskCommands(task()) },
		Disabled: func() bool { return task().State == protocol.TaskCancelled },
		CanStop:  func() bool { return task().State == protocol.TaskRunning },
		Info: func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				p.place(task)
			})
		},
		Send: func(body string) { p.followUp(id, body) },
		Stop: func() { p.interrupt(id) },
	}.View()
}

func (p *Page) askCancel(j protocol.Task) {
	id := j.ID
	p.confirm.Ask(widget.Question{
		Title: locales.TaskCancelQuestion(), Detail: locales.TaskCancelDetail(j.Agent, j.Title),
		Action: locales.TaskCancel(), Keep: locales.TaskKeep(), Destroy: true,
		Run: func() {
			p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
				nj, err := c.CancelTask(ctx, id)
				return func() { p.rem.UpsertTask(nj) }, err
			}, nil)
		},
	})
}

func (p *Page) followUp(id, body string) {
	p.draft.Set("")
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		nj, err := c.FollowUp(ctx, id, body)
		return func() { p.rem.UpsertTask(nj) }, err
	}, nil)
}

func (p *Page) interrupt(id string) {
	if p.stopping {
		return
	}
	p.stopping = true
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		nj, err := c.InterruptTask(ctx, id)
		return func() { p.rem.UpsertTask(nj) }, err
	}, func(error) { p.stopping = false })
}

func (p *Page) steerInput(sessionID, inputID string) {
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		return nil, c.SteerSessionInput(ctx, sessionID, inputID)
	}, nil)
}

func (p *Page) cancelInput(sessionID, inputID string) {
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		return nil, c.CancelSessionInput(ctx, sessionID, inputID)
	}, nil)
}

func (p *Page) place(task func() protocol.Task) {
	part := func(svg *ui.SVG, label func() string) {
		ui.Icon(svg).Style(s.Width(13), s.Height(13), s.TextColor(theme.TextMuted), s.NoShrink(true))
		ui.Text(label).Selectable().Style(s.FontSize(12.5), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0))
	}
	part(icon.Agent, func() string { return task().Agent })
	ui.Show(func() bool { return task().Project != "" }, func() {
		part(icon.Folder, func() string { return task().Project })
	})
	machine := ui.NewMemo(func() string {
		j := task()
		if a, ok := agentOf(j, p.rem.Agents()); ok {
			return a.Machine
		}
		return ""
	})
	ui.Show(func() bool { return machine.Get() != "" }, func() {
		part(icon.Machine, machine.Get)
	})
}

func agentOf(j protocol.Task, agents []protocol.Agent) (protocol.Agent, bool) {
	for _, a := range agents {
		if j.AgentID != "" && a.ID == j.AgentID {
			return a, true
		}
	}
	for _, a := range agents {
		if a.Name == j.Agent {
			return a, true
		}
	}
	return protocol.Agent{}, false
}
