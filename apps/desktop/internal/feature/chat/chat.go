package chat

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/austiecodes/solax/apps/desktop/internal/data/remote"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/icon"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/theme"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/transcript"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/widget"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

type Page struct {
	rem      *remote.State
	open     func(loc string)
	viewer   transcript.Viewer
	states   map[string]*chatState
	creating *ui.Signal[bool]
}

type chatState struct {
	draft    *ui.Signal[string]
	sending  *ui.Signal[bool]
	stopping bool
}

func New(rem *remote.State, open func(loc string)) *Page {
	return &Page{
		rem:      rem,
		open:     open,
		viewer:   transcript.Viewer{Task: rem.Task, Run: rem.Run, Open: open},
		states:   make(map[string]*chatState),
		creating: ui.NewSignal(false),
	}
}

func (p *Page) state(id string) *chatState {
	if st, ok := p.states[id]; ok {
		return st
	}
	st := &chatState{draft: ui.NewSignal(""), sending: ui.NewSignal(false)}
	p.states[id] = st
	return st
}

func (p *Page) Reset() {
	for _, st := range p.states {
		st.draft.Set("")
	}
	clear(p.states)
	p.creating.Set(false)
	p.viewer.Reset()
}

func (p *Page) Status() {
	rev := widget.Track(p.rem)
	ui.Show(func() bool {
		_ = rev.Get()
		if len(p.rem.Chats()) == 0 && p.rem.Super().Busy {
			return true
		}
		for _, ch := range p.rem.Chats() {
			if ch.Busy {
				return true
			}
		}
		return false
	}, func() {
		widget.StatusIcon("running", false, 12)
	})
}

func (p *Page) resolveChat(id string) (protocol.Chat, bool) {
	if id != "" {
		return p.rem.Chat(id)
	}
	if len(p.rem.Chats()) != 0 {
		return protocol.Chat{}, false
	}
	sup := p.rem.Super()
	return protocol.Chat{SessionID: sup.Session, Busy: sup.Busy}, true
}

func (p *Page) View(r *ui.Route) {
	r.Title(locales.NavChat())
	id := r.Param("id")
	rev := widget.Track(p.rem)
	rt := widget.Router()
	if id == "" && rt != nil {
		ui.Watch(func() string {
			_ = rev.Get()
			ch, _ := p.rem.DefaultChat()
			return ch.ID
		}, func(id, _ string) {
			if id != "" && rt.Location() == route.Chat() {
				rt.Replace(route.ChatID(id))
			}
		})
	}
	st := p.state(id)
	selected := func() (protocol.Chat, bool) {
		_ = rev.Get()
		return p.resolveChat(id)
	}
	ready := ui.NewMemo(func() bool {
		_, ok := p.rem.SuperAgent()
		_, found := selected()
		return ok && found
	})
	working := ui.NewMemo(func() bool {
		ch, _ := selected()
		return ch.Busy || (id == "" && len(p.rem.Chats()) == 0 && p.rem.ChatWaiting(ch.SessionID))
	})
	busy := ui.NewMemo(func() bool { return st.sending.Get() || working.Get() })
	renameOpen := ui.NewSignal(false)
	renameTitle := ui.NewSignal("")
	renameSaving := ui.NewSignal(false)

	widget.Header(widget.PageSpec{
		TitleFunc: func() string {
			ch, _ := selected()
			if ch.Title != "" {
				return ch.Title
			}
			return locales.NavChat()
		},
		SubFunc: func() string {
			ch, found := selected()
			switch {
			case id != "" && !found:
				return locales.ChatNotFound()
			case !ready.Get():
				return locales.ChatNotSetUp()
			case busy.Get():
				return locales.ChatWorking()
			case ch.Queued:
				return locales.ChatQueued()
			case len(p.rem.MessagesInChat(ch.ID)) > 0:
				return locales.ChatMessages(len(p.rem.MessagesInChat(ch.ID)))
			}
			return ""
		},
		Actions: func() {
			ui.Show(func() bool {
				ch, _ := selected()
				return ch.ID != ""
			}, func() {
				widget.IconButton(icon.Pencil, locales.ChatRename(), func() {
					if ch, ok := p.resolveChat(id); ok {
						renameTitle.Set(ch.Title)
						renameOpen.Set(true)
					}
				})
			})
			ui.Show(ready, func() {
				ui.Dynamic(func() {
					widget.Button(locales.ChatNew(), widget.PlainButton, p.creating.Get(), p.newChat)
				})
			})
		},
	})

	p.viewer.View(func() []transcript.Block {
		ch, found := selected()
		if !found {
			return nil
		}
		ses := p.rem.Session(ch.SessionID)
		return transcript.WithWorking(
			transcript.ChatBlocks(p.rem.MessagesInChat(ch.ID), ses.Events, transcript.LiveItems(ses.Live), ch.Busy, ses.Inputs...),
			busy.Get(),
		)
	}, func() {
		ui.Show(func() bool {
			_, found := selected()
			return found
		}, func() { p.empty(ready, rt, st.draft) })
	})

	widget.PendingTray(widget.PendingSpec{
		Inputs: func() []protocol.PendingInput {
			ch, _ := selected()
			return p.rem.Session(ch.SessionID).Inputs
		},
		CanSteer: func() bool {
			ch, _ := selected()
			return ch.Busy && p.rem.SuperCanSteer(ch.SessionID)
		},
		Steer: func(id string) {
			ch, _ := selected()
			p.steerInput(ch.SessionID, id)
		},
		Cancel: func(id string) {
			ch, _ := selected()
			p.cancelInput(ch.SessionID, id)
		},
	})

	widget.Composer{
		Key:         "composer",
		Placeholder: locales.ChatPlaceholder(),
		Draft:       st.draft,
		Commands: func() []ir.Command {
			ch, _ := selected()
			return p.rem.SuperCommands(ch.SessionID)
		},
		Disabled: func() bool { return !ready.Get() },
		Busy:     st.sending.Get,
		CanStop:  func() bool { return working.Get() && ready.Get() },
		Focus:    true,
		Send:     func(text string) { p.send(id, text) },
		Stop:     func() { p.interrupt(id) },
		Info: func() {
			ui.Show(ready, func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinWidth(0)).Children(func() {
					ui.Icon(icon.Sparkles).Style(s.Width(13), s.Height(13), s.TextColor(theme.TextMuted))
					ui.Text(func() string {
						_ = rev.Get()
						sa, _ := p.rem.SuperAgent()
						return locales.ChatAgentOn(sa.Name, sa.Machine)
					}).Selectable().Style(
						s.FontSize(12.5), s.TextColor(theme.TextMuted), s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0),
					)
				})
			})
		},
	}.View()
	p.renameDialog(id, renameOpen, renameTitle, renameSaving)
}

func (p *Page) renameDialog(id string, open *ui.Signal[bool], title *ui.Signal[string], saving *ui.Signal[bool]) {
	save := func() {
		proposed := strings.TrimSpace(title.Peek())
		if proposed == "" || utf8.RuneCountInString(proposed) > 60 || saving.Peek() {
			return
		}
		if _, ok := p.rem.Chat(id); !ok {
			return
		}
		saving.Set(true)
		p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
			chat, err := c.RenameSuperChat(ctx, id, proposed)
			return func() {
				p.rem.ApplyChatTitle(chat.ID, chat.Title)
				open.Set(false)
			}, err
		}, func(error) { saving.Set(false) })
	}
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(theme.Overlay))
		panel.Label(locales.ChatRename()).Style(s.Width(400), s.Padding(20), s.Gap(12), s.Radius(16), s.Background(theme.Popover), theme.Floating())
		ui.Text(locales.ChatRename()).Style(s.FontSize(14), s.FontWeight(600), s.TextColor(theme.Text))
		widget.TextField(title, locales.ChatTitle()).ReadOnly(saving.Get).OnSubmit(save).AutoFocus()
		ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
			widget.Button(locales.Cancel(), widget.PlainButton, saving.Get, func() { open.Set(false) })
			widget.Button(locales.Save(), widget.PrimaryButton, func() bool {
				text := strings.TrimSpace(title.Get())
				return saving.Get() || text == "" || utf8.RuneCountInString(text) > 60
			}, save)
		})
	})
}

type suggestion struct {
	icon *ui.SVG
	text func() string
}

var suggestions = []suggestion{
	{icon.Pencil, locales.ChatSuggestionReadme},
	{icon.Agent, locales.ChatSuggestionDoing},
	{icon.Tasks, locales.ChatSuggestionFailed},
}

func (p *Page) empty(ready *ui.Memo[bool], rt *ui.Router, draft *ui.Signal[string]) {
	ui.Show(func() bool { return !ready.Get() }, func() {
		widget.EmptyState(widget.EmptySpec{
			Icon: icon.Sparkles, Title: locales.ChatNoSolaxTitle(),
			Detail: locales.ChatNoSolaxDetail(),
			Action: locales.OpenAgents(), Run: func() {
				if rt != nil {
					rt.Push(route.Agents())
				}
			},
		})
	}, func() {
		ui.Column().Key("empty").Style(
			s.Width(s.Fill), s.Height(s.Fill), s.Padding(0, widget.Gutter, 14, widget.Gutter),
		).Children(func() {
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
				ui.Icon(icon.Sparkles).Style(s.Width(28), s.Height(28), s.TextColor(theme.Text), s.Margin(0, 0, 6, 0))
				ui.Text(locales.ChatEmptyTitle()).Style(s.FontSize(26), s.FontWeight(600), s.TextColor(theme.Text), s.TextAlign(s.Center))
				ui.Text(locales.ChatEmptyDetail()).Style(
					s.FontSize(14), s.TextColor(theme.TextMuted), s.MaxWidth(440), s.TextAlign(s.Center), s.LineHeight(1.45),
				)
			})
			ui.Row().Style(s.Justify(s.Center)).Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.MaxWidth(widget.ReadW), s.Gap(10), s.Align(s.Stretch)).Children(func() {
					for i, sg := range suggestions {
						p.suggestionCard(i, sg, draft)
					}
				})
			})
		})
	})
}

func (p *Page) suggestionCard(i int, sg suggestion, draft *ui.Signal[string]) {
	txt := sg.text()
	ui.ButtonBase().Key(i).Label(txt).Style(
		s.Grow(1), s.Basis(0), s.MinWidth(0), s.Direction(s.Vertical),
		s.Align(s.Start), s.Justify(s.Start), s.Padding(12, 14), s.Gap(8), s.Radius(14),
		s.BorderWidth(1), s.BorderColor(theme.Divider),
		s.Dynamic(func() s.Attr {
			return s.Hover(s.Background(theme.For().RowHover))
		}),
	).Children(func() {
		ui.Icon(sg.icon).Style(s.Width(14), s.Height(14), s.TextColor(theme.TextMuted))
		ui.Text(txt).Style(
			s.FontSize(13), s.LineHeight(1.4), s.TextColor(theme.Text), s.TextAlign(s.Start),
			s.MaxLines(2), s.Ellipsis("…"),
		)
	}).OnClick(func() {
		draft.Set(txt)
	})
}

func (p *Page) newChat() {
	if p.creating.Peek() {
		return
	}
	p.creating.Set(true)
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		ch, err := c.CreateSuperChat(ctx, "")
		return func() {
			p.rem.UpsertChat(ch)
			if p.open != nil && ch.ID != "" {
				p.open(route.ChatID(ch.ID))
			}
		}, err
	}, func(error) {
		p.creating.Set(false)
	})
}

func (p *Page) send(id, text string) {
	ch, ok := p.resolveChat(id)
	if !ok {
		return
	}
	st := p.state(id)
	if st.sending.Peek() {
		return
	}
	before := st.draft.Peek()
	legacy := id == ""
	wasBusy := ch.Busy || ch.Queued || (legacy && p.rem.ChatWaiting(ch.SessionID))
	st.sending.Set(true)
	if legacy {
		p.rem.SetChatWaiting(ch.SessionID, true)
	}
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		m, err := c.SendToSuperChat(ctx, id, text, "")
		return func() {
			if st.draft.Peek() == before {
				st.draft.Set("")
			}
			if !wasBusy {
				p.rem.AddMessage(m)
			}
		}, err
	}, func(err error) {
		st.sending.Set(false)
		if legacy && err != nil && !errors.Is(err, remote.ErrStale) {
			p.rem.SetChatWaiting(ch.SessionID, false)
		}
	})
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

func (p *Page) interrupt(id string) {
	ch, ok := p.resolveChat(id)
	if !ok {
		return
	}
	st := p.state(id)
	if st.stopping {
		return
	}
	st.stopping = true
	p.rem.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		err := c.InterruptSuperChat(ctx, id)
		return func() {
			if id == "" {
				p.rem.SetChatWaiting(ch.SessionID, false)
			}
		}, err
	}, func(error) { st.stopping = false })
}
