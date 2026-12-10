package remote

import (
	"cmp"
	"slices"

	"github.com/austiecodes/solax/pkg/protocol"
)

type Super struct {
	Session string
	Busy    bool
	Waiting bool
}

func (s *State) Chats() []protocol.Chat { return s.data.chats }

func (s *State) Chat(id string) (protocol.Chat, bool) {
	for _, c := range s.data.chats {
		if c.ID == id {
			return c, true
		}
	}
	return protocol.Chat{}, false
}

func (s *State) DefaultChat() (protocol.Chat, bool) {
	if len(s.data.chats) == 0 {
		return protocol.Chat{}, false
	}
	return s.data.chats[0], true
}

func (s *State) UpsertChat(c protocol.Chat) {
	d := &s.data
	if c.ID == "" {
		return
	}
	for i := range d.chats {
		if d.chats[i].ID == c.ID {
			d.chats[i] = c
			slices.SortStableFunc(d.chats, func(a, b protocol.Chat) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
			s.notify()
			return
		}
	}
	d.chats = append(d.chats, c)
	slices.SortStableFunc(d.chats, func(a, b protocol.Chat) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	s.notify()
}

func (s *State) ApplyChatTitle(id, title string) {
	for i, c := range s.data.chats {
		if c.ID == id {
			s.data.chats[i].Title = title
			s.notify()
			return
		}
	}
}

func (s *State) Messages() []protocol.Message { return s.data.messages }

func (s *State) MessagesInChat(chatID string) []protocol.Message {
	if chatID == "" || len(s.data.chats) == 0 {
		return s.data.messages
	}
	var out []protocol.Message
	for _, m := range s.data.messages {
		if m.ChatID == chatID || m.ChatID == "" {
			out = append(out, m)
		}
	}
	return out
}

func (s *State) AddMessage(m protocol.Message) {
	d := &s.data
	if slices.ContainsFunc(d.messages, func(x protocol.Message) bool { return x.ID == m.ID }) {
		return
	}
	d.messages = append(d.messages, m)
	slices.SortStableFunc(d.messages, func(a, b protocol.Message) int { return cmp.Compare(a.Seq, b.Seq) })
	s.notify()
}

func (s *State) RemoveMessage(id string) {
	d := &s.data
	n := len(d.messages)
	d.messages = slices.DeleteFunc(d.messages, func(m protocol.Message) bool { return m.ID == id })
	if len(d.messages) != n {
		s.notify()
	}
}

func (s *State) Super() Super { return s.data.super }

func (s *State) ChatWaiting(sessionID string) bool {
	if sessionID == "" {
		return s.data.super.Waiting
	}
	return s.data.waiting[sessionID]
}

func (s *State) SetChatWaiting(sessionID string, waiting bool) {
	if s.data.waiting == nil {
		s.data.waiting = map[string]bool{}
	}
	if sessionID != "" {
		if waiting {
			s.data.waiting[sessionID] = true
		} else {
			delete(s.data.waiting, sessionID)
		}
	}
	if sessionID == "" || sessionID == s.data.super.Session {
		s.data.super.Waiting = waiting
	}
	s.notify()
}

func (s *State) SetSuperWaiting(waiting bool) {
	s.SetChatWaiting(s.data.super.Session, waiting)
}
