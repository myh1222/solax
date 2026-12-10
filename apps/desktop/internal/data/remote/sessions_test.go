package remote

import (
	"fmt"
	"slices"
	"testing"

	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func ev(seq uint64, typ ir.EventType) ir.Event { return ir.Event{Seq: seq, Type: typ} }

func done(seq uint64, item string) ir.Event {
	return ir.Event{Seq: seq, Type: ir.ItemCompleted, Item: &ir.Item{ID: item, Kind: ir.ItemAgentMessage}}
}

func delta(item, kind, text string) ir.Event {
	return ir.Event{Type: ir.ItemDelta, Delta: &ir.Delta{ItemID: item, Kind: kind, Text: text}}
}

func note(id string, e ir.Event) protocol.SessionEventNote {
	return protocol.SessionEventNote{SessionID: id, Event: e}
}

func seqs(evs []ir.Event) []uint64 {
	out := make([]uint64, len(evs))
	for i, e := range evs {
		out[i] = e.Seq
	}
	return out
}

func TestSessionPushes(t *testing.T) {
	sv := newServer(t, func(sv *server) {
		sv.snap.Agents = []protocol.Agent{{ID: "a0", Role: "super", SessionID: "ses_s"}}
		sv.events["ses_1"] = []ir.Event{ev(1, ir.TurnStarted), ev(2, ir.ItemStarted)}
		sv.events["ses_s"] = []ir.Event{ev(1, ir.TurnStarted), ev(2, ir.ItemStarted)}
	})
	s, l, _ := connected(t, sv)

	s.sessionEvent(note("ses_x", ev(1, ir.TurnStarted)))
	s.sessionEvent(note("ses_x", delta("a1", "text", "Hi")))
	if s.data.sessions["ses_x"] != nil {
		t.Fatal("a push for an unopened session made an entry")
	}

	release := sv.hold("/v1/sessions/ses_1/events")
	s.Session("ses_1")
	s.Session("ses_1")
	s.sessionEvent(note("ses_1", ev(2, ir.ItemStarted)))
	s.sessionEvent(note("ses_1", ev(3, ir.ItemStarted)))
	s.sessionEvent(note("ses_1", delta("a1", "text", "Hel")))
	s.sessionEvent(note("ses_1", delta("a1", "text", "lo")))
	release()
	l.until("session load", func() bool { return s.data.sessions["ses_1"].loaded })
	ses := s.Session("ses_1")
	if got := seqs(ses.Events); !slices.Equal(got, []uint64{1, 2, 3}) || ses.Live["a1"].Text != "Hello" {
		t.Fatalf("events %v live %+v", got, ses.Live)
	}
	if n := sv.count("/v1/sessions/ses_1/events"); n != 1 {
		t.Fatalf("loads = %d, want 1", n)
	}

	s.sessionEvent(note("ses_s", ev(3, ir.ItemStarted)))
	if x := s.data.sessions["ses_s"]; x == nil || len(x.events) != 1 || x.loaded {
		t.Fatal("a push for the Super Agent session did not wait in a new entry")
	}
	s.Session("ses_s")
	l.until("Super Agent session", func() bool { return s.data.sessions["ses_s"].loaded })
	if got := seqs(s.Session("ses_s").Events); !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Fatalf("Super Agent events = %v", got)
	}
}

func TestSessionLiveEndsWithTurn(t *testing.T) {
	ses := &session{live: map[string]Live{}}
	ses.add(ev(1, ir.TurnStarted))
	ses.add(delta("r1", "reasoning", "hm"))
	ses.add(ev(2, ir.TurnCompleted))
	if len(ses.live) != 0 {
		t.Fatalf("live after turn end = %+v, want empty", ses.live)
	}

	ses.add(ev(3, ir.TurnStarted))
	ses.add(delta("a1", "text", "Hi"))
	ses.add(ev(2, ir.TurnCompleted))
	if ses.live["a1"].Text != "Hi" {
		t.Fatalf("a stale turn end cleared live %+v", ses.live)
	}

	ses.add(ev(4, ir.SessionExitedEvent))
	if len(ses.live) != 0 {
		t.Fatalf("live after session exit = %+v, want empty", ses.live)
	}
}

func TestSuperAndTaskCommands(t *testing.T) {
	s := New(func(fn func()) { fn() })
	probeCmds := []ir.Command{
		{Name: "new", Scope: ir.CommandScopeSuper},
		{Name: "compact"},
		{Name: "vim", Unsupported: ir.UnsupportedTerminal},
	}
	s.data.machines = []protocol.Machine{{
		ID: "mac_1", Name: "mac",
		Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true, Commands: probeCmds}},
	}}
	s.data.agents = []protocol.Agent{
		{ID: "a_sup", Name: "solax", Role: "super", Runtime: ir.KindClaude, MachineID: "mac_1"},
		{ID: "a_wrk", Name: "coder", Runtime: ir.KindClaude, MachineID: "mac_1"},
	}

	if got := s.SuperCommands(""); len(got) != 3 || got[0].Name != "new" {
		t.Fatalf("SuperCommands from probe = %+v, want 3 commands", got)
	}
	task := protocol.Task{ID: "tsk_1", AgentID: "a_wrk", Agent: "coder", SessionID: "ses_w"}
	if got := s.TaskCommands(task); len(got) != 2 || got[0].Name != "compact" || got[1].Name != "vim" {
		t.Fatalf("TaskCommands from probe = %+v, want compact and vim without super command", got)
	}

	ses := s.addSession("ses_w")
	ses.loaded = true
	ses.add(ir.Event{Seq: 1, Type: ir.SessionUpdated, Session: &ir.SessionInfo{
		Commands: []ir.Command{
			{Name: "new", Scope: ir.CommandScopeSuper},
			{Name: "compact"},
			{Name: "skill:demo", Source: ir.CommandSkill},
		},
	}})
	if got := s.TaskCommands(task); len(got) != 2 || got[1].Name != "skill:demo" {
		t.Fatalf("TaskCommands from live session = %+v, want compact and skill:demo", got)
	}
}

func TestSessionReload(t *testing.T) {
	sv := newServer(t, func(sv *server) {
		sv.events["ses_1"] = []ir.Event{ev(1, ir.TurnStarted), ev(2, ir.ItemStarted)}
	})
	s, l, _ := connected(t, sv)
	add := func(evs ...ir.Event) {
		sv.with(func() { sv.events["ses_1"] = append(sv.events["ses_1"], evs...) })
	}
	reload := func(what string) Session {
		t.Helper()
		s.Reload()
		l.until("resync", func() bool { return !s.data.syncing })
		s.Session("ses_1")
		l.until(what, func() bool { return !s.data.sessions["ses_1"].loading })
		return s.Session("ses_1")
	}

	s.Session("ses_1")
	l.until("load", func() bool { return s.data.sessions["ses_1"].loaded })
	s.sessionEvent(note("ses_1", delta("a1", "text", "Hi")))
	s.sessionEvent(note("ses_1", delta("r1", "reasoning", "hmm")))

	add(done(3, "a1"))
	ses := reload("item completed")
	if got := seqs(ses.Events); !slices.Equal(got, []uint64{1, 2, 3}) || len(ses.Live) != 1 || ses.Live["r1"].Text != "hmm" {
		t.Fatalf("events %v live %+v", got, ses.Live)
	}

	add(ev(4, ir.TurnCompleted), ev(5, ir.TurnStarted))
	ses = reload("new turn")
	if len(ses.Live) != 1 {
		t.Fatalf("a new turn dropped live text: %+v", ses.Live)
	}

	add(ev(6, ir.TurnCompleted))
	ses = reload("turn end")
	if got := seqs(ses.Events); !slices.Equal(got, []uint64{1, 2, 3, 4, 5, 6}) || len(ses.Live) != 0 {
		t.Fatalf("events %v live %+v", got, ses.Live)
	}

	sv.with(func() { sv.afters = nil })
	add(ev(7, ir.TurnStarted), ev(8, ir.ItemStarted))
	s.Reload()
	s.push(push(t, "session.event", note("ses_1", ev(8, ir.ItemStarted))))
	l.until("resync", func() bool { return !s.data.syncing })
	if got := seqs(s.data.sessions["ses_1"].events); !slices.Equal(got, []uint64{1, 2, 3, 4, 5, 6, 8}) {
		t.Fatalf("events before the reload = %v", got)
	}
	s.Session("ses_1")
	l.until("gap", func() bool { return !s.data.sessions["ses_1"].loading })
	if got := seqs(s.Session("ses_1").Events); !slices.Equal(got, []uint64{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("events after the reload = %v", got)
	}
	sv.with(func() {
		if !slices.Equal(sv.afters, []string{"6"}) {
			t.Errorf("after = %q, want [6]", sv.afters)
		}
	})
}

func TestSessionCap(t *testing.T) {
	sv := newServer(t, func(sv *server) {
		sv.snap.Agents = []protocol.Agent{{ID: "a0", Role: "super", SessionID: "sup"}}
		sv.snap.Tasks = []protocol.Task{{ID: "t1", State: "running", SessionID: "act"}}
	})
	s, l, _ := connected(t, sv)
	release := sv.hold("/v1/sessions/slow/events")
	defer release()

	ids := []string{"sup", "act", "slow"}
	for i := range maxSessions - len(ids) {
		ids = append(ids, fmt.Sprintf("s%d", i))
	}
	for _, id := range ids {
		s.Session(id)
	}
	loading := func() int {
		n := 0
		for _, ses := range s.data.sessions {
			if ses.loading {
				n++
			}
		}
		return n
	}
	l.until("loads", func() bool { return loading() == 1 })

	has := func(id string) bool { return s.data.sessions[id] != nil }
	s.Session("n1")
	if !has("sup") || !has("act") || !has("slow") || has("s0") || !has("n1") || len(s.data.sessions) != maxSessions {
		t.Fatalf("after the first eviction: %d sessions, s0 %v", len(s.data.sessions), has("s0"))
	}
	s.Session("s1")
	s.Session("n2")
	if !has("s1") || has("s2") || !has("n2") {
		t.Fatalf("eviction did not follow recency: s1 %v s2 %v", has("s1"), has("s2"))
	}
}

func TestSessionInputsSyncAndMessageDelete(t *testing.T) {
	sv := newServer(t, func(sv *server) {
		sv.snap.Agents = []protocol.Agent{
			{ID: "a_sup", Name: "solax", Role: "super", Runtime: ir.KindCodex, MachineID: "mac_1", SessionID: "ses_s"},
			{ID: "a_wrk", Name: "coder", Runtime: ir.KindClaude, MachineID: "mac_1"},
		}
		sv.snap.Machines = []protocol.Machine{{
			ID: "mac_1", Name: "mac",
			Runtimes: []protocol.RuntimeProbe{
				{Kind: ir.KindCodex, OK: true, Caps: ir.Caps{Native: map[ir.InputMode]bool{ir.ModePrompt: true, ir.ModeSteer: true}}},
				{Kind: ir.KindClaude, OK: true, Caps: ir.Caps{Native: map[ir.InputMode]bool{ir.ModePrompt: true, ir.ModeFollowUp: true}}},
			},
		}}
		sv.snap.Messages = []protocol.Message{
			{ID: "m1", Seq: 1, Author: protocol.Author{Kind: "human"}, Text: "hi"},
			{ID: "m2", Seq: 2, Author: protocol.Author{Kind: "human"}, Text: "queued"},
		}
		sv.inputs["ses_1"] = []protocol.PendingInput{
			{ID: "in_1", SessionID: "ses_1", Mode: ir.ModeFollowUp, State: protocol.InputQueued, Author: "super", Text: "focus BiuBot"},
		}
	})
	s, l, _ := connected(t, sv)

	if !s.SuperCanSteer(s.Super().Session) {
		t.Fatal("SuperCanSteer = false, want true for codex")
	}
	if s.TaskCanSteer(protocol.Task{ID: "t1", AgentID: "a_wrk", SessionID: "ses_1"}) {
		t.Fatal("TaskCanSteer = true, want false for claude probe without steer")
	}

	s.Session("ses_1")
	l.until("session inputs loaded", func() bool { return s.data.sessions["ses_1"].loaded })
	if got := s.Session("ses_1").Inputs; len(got) != 1 || got[0].ID != "in_1" || got[0].Author != "super" {
		t.Fatalf("loaded inputs = %+v, want in_1 from super", got)
	}

	s.apply(push(t, "session.inputs", protocol.SessionInputsNote{
		SessionID: "ses_1",
		Inputs:    []protocol.PendingInput{{ID: "in_1", SessionID: "ses_1", Mode: ir.ModeSteer, State: protocol.InputSteering, Author: "super", Text: "focus BiuBot"}},
	}))
	if got := s.Session("ses_1").Inputs; len(got) != 1 || got[0].State != protocol.InputSteering {
		t.Fatalf("pushed inputs = %+v, want steering", got)
	}

	s.apply(push(t, "super.message.deleted", protocol.MessageDeleted{ID: "m2"}))
	if msgs := s.Messages(); len(msgs) != 1 || msgs[0].ID != "m1" {
		t.Fatalf("messages after delete = %+v, want only m1", msgs)
	}
}

func TestSuperBusySyncOnLoad(t *testing.T) {
	sv := newServer(t, func(sv *server) {
		sv.snap.Agents = []protocol.Agent{{ID: "a_sup", Name: "solax", Role: "super", SessionID: "ses_s"}}
		sv.events["ses_s"] = []ir.Event{ev(1, ir.TurnStarted), ev(2, ir.ItemStarted)}
	})
	s, l, _ := connected(t, sv)
	if s.Super().Busy {
		t.Fatal("Super.Busy = true before session load")
	}

	s.Session("ses_s")
	l.until("super session loaded", func() bool { return s.data.sessions["ses_s"].loaded })
	if !s.Super().Busy {
		t.Fatal("Super.Busy = false after loading an active turn, want true")
	}

	s.SetSuperWaiting(true)
	sv.with(func() { sv.events["ses_s"] = append(sv.events["ses_s"], ev(3, ir.TurnCompleted)) })
	s.Reload()
	l.until("resync", func() bool { return !s.data.syncing })
	s.Session("ses_s")
	l.until("super session reloaded", func() bool { return !s.data.sessions["ses_s"].loading })
	if s.Super().Busy || s.Super().Waiting {
		t.Fatalf("Super = %+v after TurnCompleted reload, want idle", s.Super())
	}

	// Sending a new prompt sets Waiting while the last loaded event is still the previous TurnCompleted.
	s.SetSuperWaiting(true)
	s.Reload()
	l.until("resync waiting", func() bool { return !s.data.syncing })
	s.Session("ses_s")
	l.until("super session reloaded while waiting", func() bool { return !s.data.sessions["ses_s"].loading })
	if !s.Super().Waiting {
		t.Fatal("Super.Waiting cleared by stale TurnCompleted while waiting for a new turn")
	}
}
