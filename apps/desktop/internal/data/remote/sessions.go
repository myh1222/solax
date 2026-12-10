package remote

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

const maxSessions = 20

type Live struct {
	Kind string
	Text string
}

type Session struct {
	Events []ir.Event
	Live   map[string]Live
	Inputs []protocol.PendingInput
}

type session struct {
	guard
	events    []ir.Event
	cmds      []ir.Command
	caps      *ir.Caps
	live      map[string]Live
	inputs    []protocol.PendingInput
	inputsGen uint64
	upTo      uint64
	used      uint64
}

func (s *State) Session(id string) Session {
	ses := s.touch(id)
	if ses == nil {
		return Session{}
	}
	return Session{Events: ses.events, Live: ses.live, Inputs: ses.inputs}
}

func (s *State) touch(id string) *session {
	d := &s.data
	ses := d.sessions[id]
	if ses == nil {
		if id == "" || !s.canLoad() {
			return nil
		}
		ses = s.addSession(id)
	}
	d.tick++
	ses.used = d.tick
	if s.canLoad() && ses.due() {
		s.loadSession(id, ses)
	}
	return ses
}

func (s *State) SuperCommands(sessionID string) []ir.Command {
	ag, ok := s.SuperAgent()
	if !ok {
		return nil
	}
	return ir.FilterCommands(s.commandsFor(ag, sessionID), ir.CommandScopeSuper)
}

func (s *State) TaskCommands(j protocol.Task) []ir.Command {
	i := slices.IndexFunc(s.data.agents, func(a protocol.Agent) bool {
		return (j.AgentID != "" && a.ID == j.AgentID) || a.Name == j.Agent
	})
	if i < 0 {
		return ir.FilterCommands(s.sessionCommands(j.SessionID), ir.CommandScopeAll)
	}
	return ir.FilterCommands(s.commandsFor(s.data.agents[i], j.SessionID), ir.CommandScopeAll)
}

func (s *State) commandsFor(ag protocol.Agent, sessionID string) []ir.Command {
	if cmds := s.sessionCommands(sessionID); len(cmds) > 0 {
		return cmds
	}
	for _, m := range s.data.machines {
		if (ag.MachineID != "" && m.ID == ag.MachineID) || (ag.MachineID == "" && m.Name == ag.Machine) {
			for _, rt := range m.Runtimes {
				if rt.Kind == ag.Runtime {
					return rt.Commands
				}
			}
		}
	}
	return nil
}

func (s *State) sessionCommands(id string) []ir.Command {
	if ses := s.touch(id); ses != nil {
		return ses.cmds
	}
	return nil
}

func (s *State) SuperCanSteer(sessionID string) bool {
	ag, ok := s.SuperAgent()
	if !ok {
		return false
	}
	return s.capsFor(ag, sessionID).Native[ir.ModeSteer]
}

func (s *State) TaskCanSteer(j protocol.Task) bool {
	i := slices.IndexFunc(s.data.agents, func(a protocol.Agent) bool {
		return (j.AgentID != "" && a.ID == j.AgentID) || a.Name == j.Agent
	})
	if i < 0 {
		if ses := s.touch(j.SessionID); ses != nil && ses.caps != nil {
			return ses.caps.Native[ir.ModeSteer]
		}
		return false
	}
	return s.capsFor(s.data.agents[i], j.SessionID).Native[ir.ModeSteer]
}

func (s *State) capsFor(ag protocol.Agent, sessionID string) ir.Caps {
	if ses := s.touch(sessionID); ses != nil && ses.caps != nil {
		return *ses.caps
	}
	for _, m := range s.data.machines {
		if (ag.MachineID != "" && m.ID == ag.MachineID) || (ag.MachineID == "" && m.Name == ag.Machine) {
			for _, rt := range m.Runtimes {
				if rt.Kind == ag.Runtime {
					return rt.Caps
				}
			}
		}
	}
	return ir.Caps{}
}

func (ses *session) setEvents(evs []ir.Event) {
	ses.events, ses.cmds, ses.caps = evs, nil, nil
	for i := len(evs) - 1; i >= 0 && (ses.cmds == nil || ses.caps == nil); i-- {
		ses.noteSession(evs[i])
	}
}

func (ses *session) noteSession(e ir.Event) {
	switch e.Type {
	case ir.SessionStarted, ir.SessionUpdated, ir.SessionReset:
		if e.Session == nil {
			return
		}
		if ses.cmds == nil && len(e.Session.Commands) > 0 {
			ses.cmds = e.Session.Commands
		}
		if ses.caps == nil && e.Session.Caps != nil {
			cp := *e.Session.Caps
			ses.caps = &cp
		}
	}
}

func (ses *session) noteCommands(e ir.Event) {
	switch e.Type {
	case ir.SessionStarted, ir.SessionUpdated, ir.SessionReset:
		if e.Session == nil {
			return
		}
		if len(e.Session.Commands) > 0 {
			ses.cmds = e.Session.Commands
		}
		if e.Session.Caps != nil {
			cp := *e.Session.Caps
			ses.caps = &cp
		}
	}
}

func (s *State) loadSession(id string, ses *session) {
	var after uint64
	if ses.loaded {
		after = ses.upTo
	}
	gen := ses.inputsGen
	ses.start()
	s.Do(func(ctx context.Context, c *client.Client) (func(), error) {
		evs, err := c.SessionEvents(ctx, id, int64(after))
		if err != nil {
			return nil, err
		}
		ins, ierr := c.SessionInputs(ctx, id)
		if ierr != nil {
			var ce *client.Error
			if !errors.As(ierr, &ce) || ce.Status != http.StatusNotFound {
				return nil, ierr
			}
			ins = nil
		}
		return func() {
			ses.merge(after, evs)
			if ses.inputsGen == gen {
				ses.inputs = ins
			}
			if id == s.data.super.Session {
				s.syncSuperBusy(ses.events)
			}
		}, nil
	}, ses.settle)
}

func (ses *session) merge(after uint64, fetched []ir.Event) {
	last := max(after, lastSeq(fetched))
	evs := make([]ir.Event, 0, len(ses.events)+len(fetched))
	var newer []ir.Event
	for _, e := range ses.events {
		switch {
		case e.Seq <= after:
			evs = append(evs, e)
		case e.Seq > last:
			newer = append(newer, e)
		}
	}
	for _, e := range fetched {
		if e.Seq > after {
			evs = append(evs, e)
		}
	}
	evs = append(evs, newer...)
	ses.setEvents(evs)
	ses.prune(fetched, newer)
	ses.finish()
	ses.upTo = last
	if !ses.dirty {
		ses.upTo = max(last, lastSeq(evs))
	}
}

func (ses *session) prune(batches ...[]ir.Event) {
	var turn ir.EventType
	for _, evs := range batches {
		for _, e := range evs {
			switch e.Type {
			case ir.ItemCompleted:
				if e.Item != nil {
					delete(ses.live, e.Item.ID)
				}
			case ir.TurnStarted, ir.TurnCompleted, ir.SessionExitedEvent:
				turn = e.Type
			}
		}
	}
	if turn == ir.TurnCompleted || turn == ir.SessionExitedEvent {
		clear(ses.live)
	}
}

func (s *State) syncSuperBusy(evs []ir.Event) {
	for i := len(evs) - 1; i >= 0; i-- {
		switch evs[i].Type {
		case ir.TurnStarted:
			s.data.super.Busy = true
			return
		case ir.TurnCompleted, ir.CommandCompleted, ir.SessionExitedEvent:
			if s.data.super.Busy {
				s.data.super.Busy = false
				s.data.super.Waiting = false
			}
			return
		}
	}
}

func (s *State) sessionEvent(n protocol.SessionEventNote) {
	d := &s.data
	e := n.Event
	if n.Super {
		if n.SessionID != "" && d.super.Session == "" {
			d.super.Session = n.SessionID
		}
		switch e.Type {
		case ir.TurnStarted:
			if n.SessionID == d.super.Session || d.super.Session == "" {
				d.super.Busy = true
			}
			for i := range d.chats {
				if d.chats[i].SessionID == n.SessionID {
					d.chats[i].Busy = true
				}
			}
		case ir.TurnCompleted, ir.CommandCompleted, ir.SessionExitedEvent:
			if n.SessionID == d.super.Session || d.super.Session == "" {
				d.super.Busy, d.super.Waiting = false, false
			}
			delete(d.waiting, n.SessionID)
			for i := range d.chats {
				if d.chats[i].SessionID == n.SessionID {
					d.chats[i].Busy = false
				}
			}
		}
	}
	if n.SessionID == "" {
		if n.Super {
			s.notify()
		}
		return
	}
	ses := d.sessions[n.SessionID]
	if ses == nil || !(ses.loaded || ses.loading) {
		if n.SessionID != d.super.Session && !n.Super {
			return
		}
		if ses == nil {
			ses = s.addSession(n.SessionID)
		}
	}
	ses.add(e)
	s.notify()
}

func (s *State) sessionInputs(n protocol.SessionInputsNote) {
	d := &s.data
	if n.Super && n.SessionID != "" && d.super.Session == "" {
		d.super.Session = n.SessionID
	}
	if n.SessionID == "" {
		if n.Super {
			s.notify()
		}
		return
	}
	ses := d.sessions[n.SessionID]
	if ses == nil {
		if n.SessionID != d.super.Session && !n.Super {
			return
		}
		ses = s.addSession(n.SessionID)
	}
	ses.inputs = slices.Clone(n.Inputs)
	ses.inputsGen++
	s.notify()
}

func (ses *session) add(e ir.Event) {
	if e.Type == ir.ItemDelta && e.Delta != nil {
		l, ok := ses.live[e.Delta.ItemID]
		if !ok {
			l.Kind = e.Delta.Kind
		}
		l.Text += e.Delta.Text
		ses.live[e.Delta.ItemID] = l
		return
	}
	if e.Type == ir.ItemCompleted && e.Item != nil {
		delete(ses.live, e.Item.ID)
	}
	if n := len(ses.events); n > 0 && ses.events[n-1].Seq >= e.Seq {
		return
	}
	if e.Type == ir.TurnCompleted || e.Type == ir.SessionExitedEvent {
		clear(ses.live)
	}
	ses.events = append(ses.events, e)
	ses.noteCommands(e)
	if ses.inSync() {
		ses.upTo = e.Seq
	}
}

func (s *State) addSession(id string) *session {
	d := &s.data
	d.tick++
	ses := &session{live: map[string]Live{}, used: d.tick}
	d.sessions[id] = ses
	if len(d.sessions) > maxSessions {
		s.evict(id)
	}
	return ses
}

func (s *State) evict(keep string) {
	d := &s.data
	spare := d.activeSessions()
	spare[keep], spare[d.super.Session] = true, true
	victim, oldest := "", uint64(0)
	for id, ses := range d.sessions {
		if spare[id] || ses.loading {
			continue
		}
		if victim == "" || ses.used < oldest {
			victim, oldest = id, ses.used
		}
	}
	if victim != "" {
		delete(d.sessions, victim)
	}
}

func lastSeq(evs []ir.Event) uint64 {
	if n := len(evs); n > 0 {
		return evs[n-1].Seq
	}
	return 0
}
