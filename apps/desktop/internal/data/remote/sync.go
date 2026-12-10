package remote

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/austiecodes/solax/pkg/client"
	"github.com/austiecodes/solax/pkg/protocol"
)

type Snapshot struct {
	Chats     []protocol.Chat
	Messages  []protocol.Message
	Tasks     []protocol.Task
	Agents    []protocol.Agent
	Projects  []protocol.Project
	Machines  []protocol.Machine
	Workflows protocol.WorkflowList

	Items    map[string]protocol.WorkflowItem
	Sessions map[string]Session
}

func (s *State) Seed(snap Snapshot) {
	s.reset(Conn{State: Connected})
	s.fill(snap)
	d := &s.data
	for ref, it := range snap.Items {
		e := &entry[protocol.WorkflowItem]{}
		e.set(it)
		d.items[ref] = e
	}
	for id, ses := range snap.Sessions {
		d.tick++
		x := &session{live: map[string]Live{}, used: d.tick}
		x.setEvents(ses.Events)
		maps.Copy(x.live, ses.Live)
		x.inputs = slices.Clone(ses.Inputs)
		x.finish()
		x.upTo = lastSeq(x.events)
		d.sessions[id] = x
	}
	s.report(true, nil, nil)
	s.notify()
}

func (s *State) Reload() {
	if s.client == nil {
		s.fail(ErrNoClient)
		return
	}
	d := &s.data
	d.gen++
	gen, id, c, parent := d.gen, s.conn.ID, s.client, s.ctx
	d.syncing, d.held = true, nil
	go func() {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		snap, err := read(ctx, c)
		s.on(id, func() { s.synced(gen, snap, err) })
	}()
}

func read(ctx context.Context, c *client.Client) (Snapshot, error) {
	var (
		s   Snapshot
		err error
	)
	if s.Chats, err = c.SuperChats(ctx); err != nil {
		return s, err
	}
	if s.Messages, err = c.SuperMessages(ctx, 0); err != nil {
		return s, err
	}
	if s.Tasks, err = c.Tasks(ctx, 100); err != nil {
		return s, err
	}
	if s.Agents, err = c.Agents(ctx); err != nil {
		return s, err
	}
	if s.Projects, err = c.Projects(ctx); err != nil {
		return s, err
	}
	if s.Machines, err = c.Machines(ctx); err != nil {
		return s, err
	}
	s.Workflows, err = c.Workflows(ctx)
	return s, err
}

func (s *State) synced(gen int, snap Snapshot, err error) {
	d := &s.data
	if gen != d.gen {
		return
	}
	if err != nil {
		s.fail(err)
		if !d.loaded {
			s.conn.State, s.conn.Err = Disconnected, err
			if s.drop != nil {
				s.drop()
				s.drop = nil
			}
		}
	} else {
		first, old, oldRuns := !d.loaded, d.tasks, d.workflows.Runs
		s.fill(snap)
		d.markDirty()
		s.report(first, old, oldRuns)
	}
	held := d.held
	d.syncing, d.held = false, nil
	for _, p := range held {
		s.apply(p)
	}
	s.notify()
}

func (s *State) fill(snap Snapshot) {
	d := &s.data
	d.chats, d.messages, d.agents, d.projects, d.machines = snap.Chats, snap.Messages, snap.Agents, snap.Projects, snap.Machines
	slices.SortStableFunc(d.chats, func(a, b protocol.Chat) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	d.tasks, d.workflows, d.loaded = snap.Tasks, snap.Workflows, true
	for _, j := range d.tasks {
		delete(d.extra, j.ID)
	}
	if a, ok := s.SuperAgent(); ok && a.SessionID != "" {
		d.super.Session = a.SessionID
	}
}

func (d *data) markDirty() {
	for _, e := range d.extra {
		e.dirty = true
	}
	for _, e := range d.items {
		e.dirty = true
	}
	for _, ses := range d.sessions {
		ses.dirty = true
	}
}

func (s *State) report(first bool, old []protocol.Task, oldRuns []protocol.Workflow) {
	active := make(map[string]bool, len(old))
	for _, j := range old {
		active[j.ID] = j.State.Active()
	}
	for _, j := range s.data.tasks {
		if j.State.Active() {
			continue
		}
		if first {
			s.ended(j, false)
			continue
		}
		if was, ok := active[j.ID]; !ok || was {
			s.ended(j, true)
		}
	}
	s.reportRuns(first, oldRuns)
	if s.OnSynced != nil {
		s.OnSynced(first)
	}
}

func (s *State) reportRuns(first bool, old []protocol.Workflow) {
	states := make(map[string]protocol.WorkflowState, len(old))
	for _, w := range old {
		states[w.ID] = w.State
	}
	for _, w := range s.data.workflows.Runs {
		if w.State == protocol.WorkflowRunning {
			continue
		}
		was, ok := states[w.ID]
		switch {
		case first:
			s.stopped(w, false)
		case !ok || stopTransition(was, w.State):
			s.stopped(w, true)
		}
	}
}

func (s *State) changed() {
	if s.OnChanged != nil {
		s.OnChanged()
	}
}

func (s *State) push(p protocol.Push) {
	if d := &s.data; d.syncing {
		d.held = append(d.held, p)
		return
	}
	s.apply(p)
}

func (s *State) apply(p protocol.Push) {
	switch p.Event {
	case "super.chat":
		var ch protocol.Chat
		if json.Unmarshal(p.Payload, &ch) == nil {
			s.UpsertChat(ch)
		}
	case "super.message":
		var m protocol.Message
		if json.Unmarshal(p.Payload, &m) == nil {
			s.AddMessage(m)
		}
	case "super.message.deleted":
		var d protocol.MessageDeleted
		if json.Unmarshal(p.Payload, &d) == nil {
			s.RemoveMessage(d.ID)
		}
	case "task":
		var j protocol.Task
		if json.Unmarshal(p.Payload, &j) == nil {
			s.UpsertTask(j)
		}
	case "workflow":
		var w protocol.Workflow
		if json.Unmarshal(p.Payload, &w) == nil {
			s.UpsertWorkflow(w)
		}
	case "session.event":
		var n protocol.SessionEventNote
		if json.Unmarshal(p.Payload, &n) == nil {
			s.sessionEvent(n)
		}
	case "session.inputs":
		var n protocol.SessionInputsNote
		if json.Unmarshal(p.Payload, &n) == nil {
			s.sessionInputs(n)
		}
	case "agents.changed", "projects.changed", "machines.changed":
		s.ReloadSetup()
	}
}
