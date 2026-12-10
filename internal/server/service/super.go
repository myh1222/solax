package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func SendToSuper(ctx context.Context, a model.Actor, text string) (model.Message, error) {
	return SendToSuperChat(ctx, a, "", text, "")
}

func SendToSuperMode(ctx context.Context, a model.Actor, text string, mode ir.InputMode) (model.Message, error) {
	return SendToSuperChat(ctx, a, "", text, mode)
}

func SuperChats(ctx context.Context, a model.Actor) ([]protocol.Chat, error) {
	if err := requireManager(a); err != nil {
		return nil, err
	}
	out := []protocol.Chat{}
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		chats, err := model.ListChats(ctx, tx, a.OwnerID, 200)
		if err != nil {
			return err
		}
		if len(chats) == 0 {
			ag, err := superAgent(ctx, tx)
			if errors.Is(err, errs.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			c, err := ensureDefaultChat(ctx, tx, a.OwnerID, ag.ID)
			if err != nil {
				return err
			}
			chats = []model.Chat{c}
		}
		for _, c := range chats {
			ch, err := wireChatState(ctx, tx, c)
			if err != nil {
				return err
			}
			out = append(out, ch)
		}
		return nil
	})
	return out, err
}

func CreateChat(ctx context.Context, a model.Actor, title string) (model.Chat, error) {
	if err := requireHuman(a); err != nil {
		return model.Chat{}, err
	}
	title = clip(firstLine(title), 60)
	var c model.Chat
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		now := clock()
		var sesID model.ID
		if ag, err := superAgent(ctx, tx); err == nil {
			sesID = model.NewIDAt(model.PrefixSession, now)
			if err := model.SaveSession(ctx, tx, model.Session{
				ID: sesID, AgentID: ag.ID, State: model.SessionStopped, UpdatedAt: now,
			}); err != nil {
				return err
			}
		} else if !errors.Is(err, errs.ErrNotFound) {
			return err
		}
		c = model.Chat{
			ID: model.NewIDAt(model.PrefixChat, now), OwnerID: a.OwnerID, SessionID: sesID, Title: title,
			CreatedAt: now, UpdatedAt: now,
		}
		return model.SaveChat(ctx, tx, c)
	})
	if err != nil {
		return model.Chat{}, err
	}
	Publish(ctx, a.OwnerID, PushChat, model.WireChat(c, false))
	return c, nil
}

func RenameChat(ctx context.Context, a model.Actor, chatID model.ID, title string) (protocol.Chat, error) {
	if err := requireHuman(a); err != nil {
		return protocol.Chat{}, err
	}
	title = firstLine(title)
	if title == "" || len([]rune(title)) > 60 {
		return protocol.Chat{}, fmt.Errorf("%w: chat title must have 1 to 60 characters", errs.ErrInvalid)
	}
	var out protocol.Chat
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		c, err := model.GetChat(ctx, tx, chatID)
		if err != nil {
			return err
		}
		if err := owned(a, c.OwnerID); err != nil {
			return err
		}
		c.Title = title
		if err := model.SaveChat(ctx, tx, c); err != nil {
			return err
		}
		out, err = wireChatState(ctx, tx, c)
		return err
	})
	if err == nil {
		Publish(ctx, a.OwnerID, PushChat, out)
	}
	return out, err
}

func wireChatState(ctx context.Context, db model.Querier, c model.Chat) (protocol.Chat, error) {
	out := model.WireChat(c, false)
	if c.SessionID == "" {
		return out, nil
	}
	ses, err := model.GetSession(ctx, db, c.SessionID)
	if errors.Is(err, errs.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	sent, queued, err := model.ChatInputActivity(ctx, db, ses.ID)
	out.Busy = ses.Live && (ses.State == ir.SessionBusy || sent)
	out.Queued = queued
	return out, err
}

func queueChatUpdate(ctx context.Context, db model.Querier, ses model.Session, post *afterCommit) error {
	if ses.TaskID != "" {
		return nil
	}
	c, err := model.GetChatBySession(ctx, db, ses.ID)
	if errors.Is(err, errs.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return queueChatPush(ctx, db, c, post)
}

func queueChatPush(ctx context.Context, db model.Querier, c model.Chat, post *afterCommit) error {
	out, err := wireChatState(ctx, db, c)
	if err != nil {
		return err
	}
	post.add(func() { Publish(context.WithoutCancel(ctx), c.OwnerID, PushChat, out) })
	return nil
}

func SendToSuperChat(ctx context.Context, a model.Actor, chatID model.ID, text string, mode ir.InputMode) (model.Message, error) {
	if err := requireHuman(a); err != nil {
		return model.Message{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return model.Message{}, fmt.Errorf("%w: empty message", errs.ErrInvalid)
	}
	switch mode {
	case "", ir.ModeFollowUp, ir.ModeSteer:
	default:
		return model.Message{}, fmt.Errorf("%w: mode %q: want follow_up or steer", errs.ErrInvalid, mode)
	}
	var (
		m    model.Message
		chat model.Chat
		post afterCommit
	)
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		post = nil
		ag, err := superAgent(ctx, tx)
		if err != nil {
			return err
		}
		if chatID != "" {
			chat, err = model.GetChat(ctx, tx, chatID)
			if err != nil {
				return err
			}
			if err := owned(a, chat.OwnerID); err != nil {
				return err
			}
		} else {
			chat, err = ensureDefaultChat(ctx, tx, a.OwnerID, ag.ID)
			if err != nil {
				return err
			}
		}
		ses, err := ensureChatSession(ctx, tx, &chat, ag.ID)
		if err != nil {
			return err
		}
		if err := permitCommand(ctx, tx, ag, ses.ID, text); err != nil {
			return err
		}
		busy, err := chatBusy(ctx, tx, ses)
		if err != nil {
			return err
		}
		inMode := ir.ModePrompt
		if busy {
			inMode = ir.ModeFollowUp
			if mode == ir.ModeSteer {
				inMode = ir.ModeSteer
			}
		}
		now := clock()
		if chat.Title == "" && !strings.HasPrefix(text, "/") {
			chat.Title = clip(firstLine(text), 60)
		}
		chat.UpdatedAt = now
		if err := model.SaveChat(ctx, tx, chat); err != nil {
			return err
		}
		m, err = model.AppendMessage(ctx, tx, model.Message{
			ID: model.NewIDAt(model.PrefixMessage, now), OwnerID: a.OwnerID, ChatID: chat.ID, Author: a.Author(), Kind: model.MessageChat, Text: text, CreatedAt: now,
		})
		if err != nil {
			return err
		}
		if err := model.AddInput(ctx, tx, model.Input{
			ID: model.NewIDAt(model.PrefixInput, now), SessionID: ses.ID, Mode: inMode, Author: a.Kind, Text: text, MessageID: m.ID, CreatedAt: now,
		}); err != nil {
			return err
		}
		return queueSessionInputsFor(ctx, tx, a.OwnerID, ses, ag, &post)
	})
	if err != nil {
		return model.Message{}, err
	}
	post.run()
	Publish(ctx, a.OwnerID, PushMessage, model.WireMessage(m))
	Wake()
	return m, nil
}

func SuperReply(ctx context.Context, a model.Actor, text string) (model.Message, error) {
	if a.Kind != model.AuthorSuper {
		return model.Message{}, errs.ErrForbidden
	}
	var m model.Message
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		chatID := resolveChatID(ctx, tx, a.OwnerID, a.SessionID)
		var err error
		m, err = appendSuper(ctx, tx, a.OwnerID, chatID, model.Author{Kind: model.AuthorSuper, ID: a.ID}, model.MessageChat, text)
		return err
	})
	if err == nil {
		Publish(ctx, a.OwnerID, PushMessage, model.WireMessage(m))
	}
	return m, err
}

func chatBusy(ctx context.Context, tx *sql.Tx, ses model.Session) (bool, error) {
	if ses.Live && ses.State == ir.SessionBusy {
		return true, nil
	}
	return model.HasActiveInput(ctx, tx, ses.ID)
}

func ensureDefaultChat(ctx context.Context, tx *sql.Tx, ownerID, agentID model.ID) (model.Chat, error) {
	c, err := model.DefaultChat(ctx, tx, ownerID)
	if err == nil {
		return c, nil
	}
	if !errors.Is(err, errs.ErrNotFound) {
		return model.Chat{}, err
	}
	now := clock()
	ses, err := ensureSuperSession(ctx, tx, agentID)
	if err != nil {
		return model.Chat{}, err
	}
	c = model.Chat{
		ID: model.NewIDAt(model.PrefixChat, now), OwnerID: ownerID, SessionID: ses.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	return c, model.SaveChat(ctx, tx, c)
}

func ensureChatSession(ctx context.Context, tx *sql.Tx, chat *model.Chat, agentID model.ID) (model.Session, error) {
	if chat.SessionID != "" {
		ses, err := model.GetSession(ctx, tx, chat.SessionID)
		if err == nil {
			if ses.AgentID == agentID {
				return ses, nil
			}
		} else if !errors.Is(err, errs.ErrNotFound) {
			return model.Session{}, err
		}
	}
	now := clock()
	ses := model.Session{ID: model.NewIDAt(model.PrefixSession, now), AgentID: agentID, State: model.SessionStopped, UpdatedAt: now}
	if err := model.SaveSession(ctx, tx, ses); err != nil {
		return model.Session{}, err
	}
	chat.SessionID = ses.ID
	if err := model.SaveChat(ctx, tx, *chat); err != nil {
		return model.Session{}, err
	}
	return ses, nil
}

func resolveChatID(ctx context.Context, tx *sql.Tx, ownerID, sessionID model.ID) model.ID {
	if sessionID != "" {
		if c, err := model.GetChatBySession(ctx, tx, sessionID); err == nil {
			return c.ID
		}
	}
	if c, err := model.DefaultChat(ctx, tx, ownerID); err == nil {
		return c.ID
	}
	return ""
}

func superSession(ctx context.Context, tx *sql.Tx) (model.Session, error) {
	ag, err := superAgent(ctx, tx)
	if err != nil {
		return model.Session{}, err
	}
	return ensureSuperSession(ctx, tx, ag.ID)
}

func ensureSuperSession(ctx context.Context, tx *sql.Tx, agentID model.ID) (model.Session, error) {
	ses, err := model.GetSessionFor(ctx, tx, agentID, "")
	if err == nil {
		return ses, nil
	}
	if !errors.Is(err, errs.ErrNotFound) {
		return model.Session{}, err
	}
	now := clock()
	ses = model.Session{ID: model.NewIDAt(model.PrefixSession, now), AgentID: agentID, State: model.SessionStopped, UpdatedAt: now}
	return ses, model.SaveSession(ctx, tx, ses)
}

func appendSuper(ctx context.Context, tx *sql.Tx, owner, chatID model.ID, author model.Author, kind model.MessageKind, text string) (model.Message, error) {
	now := clock()
	return model.AppendMessage(ctx, tx, model.Message{
		ID: model.NewIDAt(model.PrefixMessage, now), OwnerID: owner, ChatID: chatID, Author: author, Kind: kind, Text: text, CreatedAt: now,
	})
}

func superEvent(ctx context.Context, tx *sql.Tx, ses model.Session, ev ir.Event, post *afterCommit) error {
	var (
		author model.Author
		kind   model.MessageKind
		text   string
	)
	switch {
	case ev.Type == ir.SessionReset:
		author, kind, text = model.Author{Kind: model.AuthorSystem}, model.MessageSessionReset, "New session started."
	case ev.Type == ir.ItemCompleted && ev.Item != nil && ev.Item.Kind == ir.ItemAgentMessage:
		author, kind, text = model.Author{Kind: model.AuthorSuper, ID: ses.AgentID}, model.MessageChat, strings.TrimSpace(ev.Item.Text)
	}
	if text == "" {
		return nil
	}
	ag, err := model.GetAgent(ctx, tx, ses.AgentID)
	if err != nil {
		return err
	}
	m, err := model.GetMachine(ctx, tx, ag.MachineID)
	if err != nil {
		return err
	}
	chatID := resolveChatID(ctx, tx, m.OwnerID, ses.ID)
	msg, err := appendSuper(ctx, tx, m.OwnerID, chatID, author, kind, text)
	if err != nil {
		return err
	}
	if chat, err := model.GetChat(ctx, tx, chatID); err == nil {
		chat.UpdatedAt = clock()
		if err := model.SaveChat(ctx, tx, chat); err != nil {
			return err
		}
		if err := queueChatPush(ctx, tx, chat, post); err != nil {
			return err
		}
	} else if chatID != "" {
		return err
	}
	post.add(func() { Publish(context.WithoutCancel(ctx), m.OwnerID, PushMessage, model.WireMessage(msg)) })
	return nil
}

func taskFinished(ctx context.Context, tx *sql.Tx, j model.Task, ag model.Agent, post *afterCommit) error {
	if j.WorkflowID != "" {
		post.add(func() { WakeWorkflow(j.WorkflowID) })
	}
	mode := finishMode(j)
	if mode == "" {
		return nil
	}
	head := fmt.Sprintf("[task %s] agent %s: %s", taskTag(j), ag.Name, j.State)
	var b strings.Builder
	b.WriteString(head)
	if j.Error != "" {
		b.WriteString("\nerror: ")
		b.WriteString(j.Error)
	}
	if j.Result != "" {
		b.WriteString("\nresult:\n")
		b.WriteString(j.Result)
	}
	text := b.String()
	if mode == ir.ModeNote {
		text = clip(text, noteClip)
	}
	return toSuper(ctx, tx, j.OwnerID, j.ChatID, head, text, mode, post)
}

func toSuper(ctx context.Context, tx *sql.Tx, owner, chatID model.ID, head, text string, mode ir.InputMode, post *afterCommit) error {
	if text == "" {
		text = head
	}
	resolvedChatID, err := superInput(ctx, tx, owner, chatID, mode, text)
	if err != nil {
		return err
	}
	if resolvedChatID == "" {
		resolvedChatID = resolveChatID(ctx, tx, owner, "")
	}
	msg, err := appendSuper(ctx, tx, owner, resolvedChatID, model.Author{Kind: model.AuthorSystem}, model.MessageSystem, head)
	if err != nil {
		return err
	}
	post.add(func() { Publish(context.WithoutCancel(ctx), owner, PushMessage, model.WireMessage(msg)) })
	if resolvedChatID != "" {
		chat, err := model.GetChat(ctx, tx, resolvedChatID)
		if err != nil {
			return err
		}
		return queueChatPush(ctx, tx, chat, post)
	}
	return nil
}

func superInput(ctx context.Context, tx *sql.Tx, owner, chatID model.ID, mode ir.InputMode, text string) (model.ID, error) {
	var ses model.Session
	if chatID != "" {
		chat, err := model.GetChat(ctx, tx, chatID)
		if err == nil && chat.SessionID != "" {
			ses, err = model.GetSession(ctx, tx, chat.SessionID)
			if err == nil {
				now := clock()
				return chat.ID, model.AddInput(ctx, tx, model.Input{ID: model.NewIDAt(model.PrefixInput, now), SessionID: ses.ID, Mode: mode, Text: text, System: true, CreatedAt: now})
			}
		}
	}
	ag, err := superAgent(ctx, tx)
	if errors.Is(err, errs.ErrNotFound) {
		return chatID, nil
	}
	if err != nil {
		return "", err
	}
	chat, err := ensureDefaultChat(ctx, tx, owner, ag.ID)
	if err != nil {
		return "", err
	}
	ses, err = ensureChatSession(ctx, tx, &chat, ag.ID)
	if err != nil {
		return "", err
	}
	now := clock()
	return chat.ID, model.AddInput(ctx, tx, model.Input{ID: model.NewIDAt(model.PrefixInput, now), SessionID: ses.ID, Mode: mode, Text: text, System: true, CreatedAt: now})
}

type afterCommit []func()

func (p *afterCommit) add(fn func()) { *p = append(*p, fn) }

func (p *afterCommit) run() {
	for _, fn := range *p {
		fn()
	}
}

func SuperMessages(ctx context.Context, a model.Actor, chatID model.ID, since int64, limit int) ([]model.Message, error) {
	if err := requireManager(a); err != nil {
		return nil, err
	}
	return model.ListMessages(ctx, model.ReadDB, a.OwnerID, chatID, since, limit)
}
