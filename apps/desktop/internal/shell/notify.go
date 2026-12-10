package shell

import (
	"slices"
	"time"

	"github.com/egoist/mygo"

	"github.com/austiecodes/solax/apps/desktop/internal/data/work"
	"github.com/austiecodes/solax/apps/desktop/internal/kit/text"
	"github.com/austiecodes/solax/apps/desktop/internal/route"
	"github.com/austiecodes/solax/apps/desktop/locales"
	"github.com/austiecodes/solax/pkg/protocol"
)

func (s *Shell) TaskEnded(j protocol.Task, notify bool) {
	if j.WorkflowID != "" {
		return
	}
	if !s.mark(j.ID, j.UpdatedAt, notify) || !notify || s.focused || j.State == protocol.TaskCancelled {
		return
	}
	title, body := locales.NotifyDone(j.Agent), j.Title
	body = j.Label(body)
	if j.State == protocol.TaskFailed {
		title = locales.NotifyFailed(j.Agent)
		if j.Error != "" {
			body += ": " + text.Clip(j.Error, 140)
		}
	}
	s.sendNote(route.Task(j.ID), title, body)
}

func (s *Shell) RunStopped(w protocol.Workflow, notify bool) {
	if !s.mark(w.ID, w.UpdatedAt, notify) || !notify || s.focused {
		return
	}
	title, body := "", w.Title
	switch w.State {
	case protocol.WorkflowWaiting:
		title = locales.NotifyRunAsks()
	case protocol.WorkflowDone:
		title = locales.NotifyRunDone()
	case protocol.WorkflowFailed:
		title = locales.NotifyRunFailed()
		if w.Error != "" {
			body += ": " + text.Clip(w.Error, 140)
		}
	default:
		return
	}
	s.sendNote(route.Workflow(w.ID), title, body)
}

func (s *Shell) mark(id string, at time.Time, notify bool) bool {
	if !notify {
		if seen := s.inb.SeenAt(); seen.IsZero() || !at.After(seen) {
			return false
		}
	}
	if s.watching(id) {
		return false
	}
	if s.inb.MarkUnread(id) {
		s.updateBadge()
	}
	return true
}

func (s *Shell) DataChanged() { s.updateBadge() }

func (s *Shell) TasksSynced(first bool) {
	tasks, runs := s.rem.Tasks(), s.rem.Workflows().Runs
	gone := s.inb.Keep(func(id string) bool {
		return slices.ContainsFunc(tasks, func(j protocol.Task) bool { return j.ID == id }) ||
			slices.ContainsFunc(runs, func(w protocol.Workflow) bool { return w.ID == id })
	})
	if gone || first {
		s.updateBadge()
	}
}

func (s *Shell) openItem() (string, bool) {
	path := s.peekDetailPath()
	if id, ok := route.TaskID(path); ok {
		return id, true
	}
	return route.WorkflowRef(path)
}

func (s *Shell) watching(id string) bool {
	open, ok := s.openItem()
	return s.focused && ok && open == id
}

func (s *Shell) markRead() {
	if id, ok := s.openItem(); ok && s.inb.MarkRead(id) {
		s.updateBadge()
	}
}

func (s *Shell) setFocused(f bool) {
	s.focused = f
	if f {
		s.markRead()
	}
}

func (s *Shell) updateBadge() {
	n := len(work.Split(s.rem.Tasks(), s.rem.Workflows().Runs, s.inb.Unread).Needs)
	if n != s.badge {
		s.badge = n
		s.setBadge(n)
	}
}

func (s *Shell) systemNote(loc, title, body string) {
	if !mygo.NotificationsSupported() {
		return
	}
	gen := s.gen.Peek()
	n := mygo.NewNotification(mygo.NotificationOptions{ID: loc, Group: "solax", Title: title, Body: body})
	n.OnClick(func() {
		s.Update(func() {
			if s.gen.Peek() == gen {
				s.Open(loc)
			}
			s.show()
		})
		n.Close()
	})
	go n.Show()
}
