package service_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/internal/server/service"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func stub[T any](t *testing.T, v *T, fn T) {
	old := *v
	*v = fn
	t.Cleanup(func() { *v = old })
}

type env struct {
	clock        *fakeClock
	disconnected []model.ID
	owner        model.Owner
	human        model.Actor
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	if err := model.Open(ctx, filepath.Join(t.TempDir(), "solax.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { model.Close() })
	e := &env{clock: &fakeClock{t: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)}}
	stub(t, &service.Now, e.clock.now)
	stub(t, &service.Disconnect, func(id model.ID) { e.disconnected = append(e.disconnected, id) })
	var err error
	if e.owner, err = service.InitOwner(ctx); err != nil {
		t.Fatal(err)
	}
	e.human = model.Actor{Kind: model.AuthorHuman, ID: "cli_1", OwnerID: e.owner.ID}
	return e
}

func hash(c byte) string { return strings.Repeat(string(c), 64) }

type agentDef struct {
	Name    string
	Runtime ir.Kind
	Role    string
}

func (e *env) machine(t *testing.T, name string, h byte, agents ...agentDef) model.Machine {
	t.Helper()
	ctx := context.Background()
	m, err := service.RegisterMachine(ctx, e.human, name, hash(h))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.MachineConnected(ctx, m.ID, protocol.Hello{MachineID: string(m.ID)}); err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		_, err := service.CreateAgent(ctx, e.human, service.AgentSpec{
			Machine: string(m.ID), Name: a.Name, Runtime: a.Runtime, Super: a.Role == "super",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func is(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

func TestInitOwnerOnce(t *testing.T) {
	newEnv(t)
	_, err := service.InitOwner(context.Background())
	is(t, err, errs.ErrConflict)
}

func TestEnrollApproveRevoke(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	m, err := service.EnrollMachine(ctx, "pi5", hash('a'))
	if err != nil {
		t.Fatal(err)
	}
	if m.State != model.MachinePending || len(m.PairCode) != 9 || m.OwnerID != e.owner.ID {
		t.Fatalf("enrolled = %+v", m)
	}
	again, err := service.EnrollMachine(ctx, "pi5", hash('a'))
	if err != nil || again.ID != m.ID || again.PairCode != m.PairCode {
		t.Fatalf("retry = %+v, %v", again, err)
	}

	agent := model.Actor{Kind: model.AuthorSuper, ID: "agt_s", OwnerID: e.owner.ID}
	_, err = service.ApproveMachine(ctx, agent, m.PairCode)
	is(t, err, errs.ErrForbidden)
	loose := strings.ToLower(strings.ReplaceAll(m.PairCode, "-", ""))
	approved, err := service.ApproveMachine(ctx, e.human, loose)
	if err != nil || approved.State != model.MachineApproved || approved.PairCode != "" {
		t.Fatalf("approve = %+v, %v", approved, err)
	}
	_, err = service.ApproveMachine(ctx, e.human, m.PairCode)
	is(t, err, errs.ErrNotFound)

	stranger := model.Actor{Kind: model.AuthorHuman, ID: "cli_x", OwnerID: "own_other"}
	is(t, service.RevokeMachine(ctx, stranger, m.ID), errs.ErrNotFound)

	if err := service.RevokeMachine(ctx, e.human, m.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.disconnected) != 1 || e.disconnected[0] != m.ID {
		t.Fatalf("disconnected = %v", e.disconnected)
	}
	back, err := service.EnrollMachine(ctx, "pi5", hash('a'))
	if err != nil || back.State != model.MachineRevoked {
		t.Fatalf("re-enroll after revoke = %+v, %v", back, err)
	}
	is(t, service.MachineConnected(ctx, m.ID, protocol.Hello{}), errs.ErrForbidden)
}

func TestPairCodeExpires(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m, err := service.EnrollMachine(ctx, "pi5", hash('a'))
	if err != nil {
		t.Fatal(err)
	}
	e.clock.add(model.PairTTL + time.Second)
	_, err = service.ApproveMachine(ctx, e.human, m.PairCode)
	is(t, err, errs.ErrNotFound)
	fresh, err := service.EnrollMachine(ctx, "pi5", hash('a'))
	if err != nil || fresh.PairCode == m.PairCode || fresh.ID != m.ID {
		t.Fatalf("fresh code = %+v, %v", fresh, err)
	}
	if _, err := service.ApproveMachine(ctx, e.human, fresh.PairCode); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollBeforeInit(t *testing.T) {
	if err := model.Open(context.Background(), filepath.Join(t.TempDir(), "x.db")); err != nil {
		t.Fatal(err)
	}
	defer model.Close()
	_, err := service.EnrollMachine(context.Background(), "m", hash('a'))
	is(t, err, errs.ErrUnavailable)
}

func TestMachineConnectedStoresRuntimes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.machine(t, "mac", 'a',
		agentDef{Name: "backend", Runtime: ir.KindClaude},
		agentDef{Name: "super", Runtime: ir.KindPi, Role: "super"})
	err := service.MachineConnected(ctx, m.ID, protocol.Hello{Runtimes: []protocol.RuntimeProbe{
		{Kind: ir.KindClaude, OK: true, Version: "2.1"}, {Kind: ir.KindPi, OK: false, Problem: "not found"}}})
	if err != nil {
		t.Fatal(err)
	}
	agents, err := service.Agents(ctx, e.human)
	if err != nil || len(agents) != 2 {
		t.Fatalf("agents = %+v, %v", agents, err)
	}
	online := map[string]bool{}
	for _, a := range agents {
		online[a.Name] = a.Online
	}
	if !online["backend"] || online["super"] {
		t.Fatalf("online = %v, want backend only", online)
	}
	other, err := service.RegisterMachine(ctx, e.human, "linux", hash('b'))
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "linux", Name: "backend", Runtime: ir.KindCodex})
	is(t, err, errs.ErrConflict)
	machines, _ := service.Machines(ctx, e.human)
	if len(machines) != 2 || other.Online {
		t.Fatalf("machines = %+v", machines)
	}
	if mac := machines[1]; mac.Name != "mac" || !mac.Online {
		t.Fatalf("machines = %+v", machines)
	}
	if err := service.MachineDisconnected(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	machines, _ = service.Machines(ctx, e.human)
	if machines[0].Online {
		t.Fatal("still online after disconnect")
	}
}

func TestCreateAgentRuntimes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m, err := service.RegisterMachine(ctx, e.human, "mac", hash('a'))
	if err != nil {
		t.Fatal(err)
	}
	add := func(name string, k ir.Kind) error {
		_, err := service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "mac", Name: name, Runtime: k})
		return err
	}
	if err := add("cc", ir.KindClaude); err != nil {
		t.Fatalf("claude before any report: %v", err)
	}
	is(t, add("fork", "mycc"), errs.ErrInvalid)
	is(t, add("bad", "My CC"), errs.ErrInvalid)
	err = service.MachineConnected(ctx, m.ID, protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: "mycc", OK: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := add("fork", "mycc"); err != nil {
		t.Fatalf("mycc after the report: %v", err)
	}
}
func TestSuperCreatesWorkerAgents(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.machine(t, "mac", 'a', agentDef{Name: "router", Runtime: ir.KindPi, Role: "super"})
	remote := e.machine(t, "linux", 'b')
	ags, _ := service.Agents(ctx, e.human)
	super := model.Actor{Kind: model.AuthorSuper, ID: ags[0].ID, OwnerID: e.owner.ID}

	ag, err := service.CreateAgent(ctx, super, service.AgentSpec{Machine: "mac", Name: "tester", Runtime: ir.KindClaude,
		Description: "Writes Go tests", Instructions: "Use table tests."})
	if err != nil {
		t.Fatal(err)
	}
	if ag.Role != model.RoleWorker || ag.MachineID != m.ID || ag.Instructions != "Use table tests." || ag.MaxConcurrent != service.DefaultMaxConcurrent {
		t.Fatalf("agent = %+v, want a worker on mac with default concurrency", ag)
	}
	remoteAg, err := service.CreateAgent(ctx, super, service.AgentSpec{
		Machine: "linux", Name: "linux-coder", Runtime: ir.KindCodex, Model: "gpt-5.3-codex", Effort: "high",
		Description: "Builds Linux services", Instructions: "Run go test.", MaxConcurrent: 2,
	})
	if err != nil {
		t.Fatalf("super creates worker on another machine: %v", err)
	}
	if remoteAg.MachineID != remote.ID || remoteAg.Model != "gpt-5.3-codex" || remoteAg.Effort != "high" || remoteAg.MaxConcurrent != 2 {
		t.Fatalf("remote agent = %+v, want worker on linux with model, effort and max_concurrent", remoteAg)
	}
	_, err = service.CreateAgent(ctx, super, service.AgentSpec{Machine: "mac", Name: "router2", Runtime: ir.KindPi, Super: true})
	is(t, err, errs.ErrForbidden)
	desc := "x"
	_, err = service.UpdateAgent(ctx, super, "tester", service.AgentPatch{Description: &desc})
	is(t, err, errs.ErrForbidden)
	is(t, service.DeleteAgent(ctx, super, "tester"), errs.ErrForbidden)

	workflow := model.Actor{Kind: model.AuthorWorkflow, ID: "wfl_1", OwnerID: e.owner.ID}
	worker := model.Actor{Kind: model.AuthorAgent, ID: ag.ID, OwnerID: e.owner.ID}
	for _, a := range []model.Actor{workflow, worker} {
		_, err = service.CreateAgent(ctx, a, service.AgentSpec{Machine: "mac", Name: "other", Runtime: ir.KindClaude})
		is(t, err, errs.ErrForbidden)
	}
	if ags, _ := service.Agents(ctx, e.human); len(ags) != 3 {
		t.Fatalf("agents = %+v, want 3 agents", ags)
	}
}

func TestScopesAndRecall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.machine(t, "mac", 'a',
		agentDef{Name: "backend", Runtime: ir.KindClaude},
		agentDef{Name: "router", Runtime: ir.KindPi, Role: "super"})
	views, err := service.Agents(ctx, e.human)
	if err != nil || len(views) != 2 {
		t.Fatalf("agents = %+v, %v", views, err)
	}
	var backend service.AgentView
	for _, v := range views {
		if v.Name == "backend" {
			backend = v
		}
	}

	worker := model.Actor{Kind: model.AuthorAgent, ID: backend.ID, OwnerID: e.owner.ID}
	_, err = service.Machines(ctx, worker)
	is(t, err, errs.ErrForbidden)
	_, err = service.Dispatch(ctx, worker, "backend", "", "x")
	is(t, err, errs.ErrForbidden)
	_, err = service.Tasks(ctx, worker, 0)
	is(t, err, errs.ErrForbidden)

	msg, err := service.SendToSuper(ctx, e.human, "hello")
	if err != nil {
		t.Fatal(err)
	}
	obj, err := service.Recall(ctx, e.human, msg.ID)
	if err != nil || obj.Type != "message" || !strings.Contains(obj.Summary, "hello") {
		t.Fatalf("recall message = %+v, %v", obj, err)
	}
	_, err = service.Recall(ctx, worker, msg.ID)
	is(t, err, errs.ErrNotFound)
	stranger := model.Actor{Kind: model.AuthorHuman, OwnerID: "own_other"}
	_, err = service.Recall(ctx, stranger, msg.ID)
	is(t, err, errs.ErrNotFound)
	_, err = service.Recall(ctx, stranger, m.ID)
	is(t, err, errs.ErrNotFound)

	obj, err = service.Recall(ctx, e.human, backend.ID)
	if err != nil || obj.Type != "agent" || !strings.Contains(obj.Summary, "backend@mac") || obj.Links["machine"] != string(m.ID) {
		t.Fatalf("recall agent = %+v, %v", obj, err)
	}
	obj, err = service.Recall(ctx, e.human, m.ID)
	if err != nil || obj.Type != "machine" {
		t.Fatalf("recall machine = %+v, %v", obj, err)
	}
	_, err = service.Recall(ctx, e.human, "zzz_1")
	is(t, err, errs.ErrNotFound)
}

func TestSuperStatus(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stub(t, &service.Online, func(model.ID) bool { return true })
	mac := e.machine(t, "mac", 'a', agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"})
	dgx := e.machine(t, "dgx0", 'b', agentDef{Name: "coder", Runtime: ir.KindClaude})
	connect := func(m model.Machine) {
		t.Helper()
		h := protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true, Commands: []ir.Command{{Name: "compact"}}}}}
		if err := service.MachineConnected(ctx, m.ID, h); err != nil {
			t.Fatal(err)
		}
	}
	disconnect := func(m model.Machine) {
		t.Helper()
		if err := service.MachineDisconnected(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	connect(mac)
	connect(dgx)
	say := func(text string) ir.Input {
		t.Helper()
		if _, err := service.SendToSuper(ctx, e.human, text); err != nil {
			t.Fatal(err)
		}
		ds, err := service.PendingDeliveries(ctx)
		if err != nil || len(ds) != 1 {
			t.Fatalf("deliveries = %+v, %v", ds, err)
		}
		if err := service.Delivered(ctx, ds[0]); err != nil {
			t.Fatal(err)
		}
		return ds[0].Input
	}
	expect := func(text, status string) {
		t.Helper()
		in := say(text)
		var want []string
		if status != "" {
			want = []string{status}
		}
		if in.Text != text || !slices.Equal(in.Reminders, want) {
			t.Fatalf("Super Agent input = %q with reminders %q, want reminders %q", in.Text, in.Reminders, want)
		}
	}

	expect("hi", "")
	expect("again", "")

	disconnect(dgx)
	if _, err := service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "mac", Name: "reviewer", Runtime: ir.KindCodex}); err != nil {
		t.Fatal(err)
	}
	if ds, _ := service.PendingDeliveries(ctx); len(ds) != 0 {
		t.Fatalf("a status change woke the Super Agent: %+v", ds)
	}
	if in := say("/compact keep auth"); in.Text != "/compact keep auth" || len(in.Reminders) != 0 {
		t.Fatalf("slash input = %q with reminders %q, want raw text and no status", in.Text, in.Reminders)
	}
	expect("/tmp is full", "[status] changes since your last input:\n"+
		"- machine dgx0: offline\n"+
		"- agent coder@dgx0 (claude): offline\n"+
		"- agent reviewer@mac (codex): new, offline: no working codex CLI")
	expect("status?", "")

	connect(dgx)
	disconnect(dgx)
	connect(dgx)
	expect("and now?", "[status] changes since your last input:\n"+
		"- machine dgx0: online\n"+
		"- agent coder@dgx0 (claude): online")
	disconnect(dgx)
	connect(dgx)
	expect("still?", "")

	if err := service.RevokeMachine(ctx, e.human, dgx.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteAgent(ctx, e.human, "reviewer"); err != nil {
		t.Fatal(err)
	}
	expect("bye", "[status] changes since your last input:\n"+
		"- machine dgx0: removed\n"+
		"- agent coder@dgx0 (claude): removed\n"+
		"- agent reviewer@mac (codex): removed")
}

func TestSessionResetStartsFreshConversation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stub(t, &service.Online, func(model.ID) bool { return true })
	mac := e.machine(t, "mac", 'a', agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"})
	dgx := e.machine(t, "dgx0", 'b', agentDef{Name: "coder", Runtime: ir.KindClaude})
	hello := protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true, Commands: []ir.Command{
		{Name: "clear", Aliases: []string{"reset", "new"}, Scope: ir.CommandScopeSuper, Resets: true},
	}}}}
	for _, m := range []model.Machine{mac, dgx} {
		if err := service.MachineConnected(ctx, m.ID, hello); err != nil {
			t.Fatal(err)
		}
	}
	deliver := func(text string) service.Delivery {
		t.Helper()
		if _, err := service.SendToSuper(ctx, e.human, text); err != nil {
			t.Fatal(err)
		}
		ds, err := service.PendingDeliveries(ctx)
		if err != nil || len(ds) != 1 {
			t.Fatalf("deliveries = %+v, %v", ds, err)
		}
		if err := service.Delivered(ctx, ds[0]); err != nil {
			t.Fatal(err)
		}
		return ds[0]
	}

	sid := deliver("hi").SessionID
	if err := service.MachineDisconnected(ctx, dgx.ID); err != nil {
		t.Fatal(err)
	}
	if d := deliver("/new"); d.Input.Text != "/new" || len(d.Input.Reminders) != 0 {
		t.Fatalf("reset command = %+v, want raw text and no status", d.Input)
	}
	if d := deliver("after reset"); len(d.Input.Reminders) != 0 {
		t.Fatalf("first input after the reset command has reminders %q, want none", d.Input.Reminders)
	}
	if err := service.MachineConnected(ctx, dgx.ID, hello); err != nil {
		t.Fatal(err)
	}
	reset := ir.Event{Seq: 1, SessionID: string(sid), Type: ir.SessionReset,
		Session: &ir.SessionInfo{Ref: ir.SessionRef{Kind: ir.KindClaude, NativeID: "fresh"}}}
	if err := service.SessionEvent(ctx, mac.ID, protocol.SessionEvent{Channel: protocol.ChannelReliable, Event: reset}); err != nil {
		t.Fatal(err)
	}
	msgs, err := service.SuperMessages(ctx, e.human, "", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; last.Kind != model.MessageSessionReset || last.Author.Kind != model.AuthorSystem {
		t.Fatalf("last message = %+v, want a session_reset note from the system", last)
	}
	want := []string{"[status] changes since your last input:\n- machine dgx0: online\n- agent coder@dgx0 (claude): online"}
	if d := deliver("next"); !slices.Equal(d.Input.Reminders, want) {
		t.Fatalf("input after a late reset event has reminders %q, want %q", d.Input.Reminders, want)
	}
	if err := service.SessionLost(ctx, sid); err != nil {
		t.Fatal(err)
	}
	d := deliver("after restart")
	if d.Ensure == nil || d.Ensure.Resume == nil || d.Ensure.Resume.NativeID != "fresh" {
		t.Fatalf("ensure after reset = %+v, want resume of the fresh conversation", d.Ensure)
	}
}

func TestSessionCommandsDecideCommandText(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stub(t, &service.Online, func(model.ID) bool { return true })
	mac := e.machine(t, "mac", 'a', agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"})
	hello := protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true, Commands: []ir.Command{{Name: "compact"}}}}}
	if err := service.MachineConnected(ctx, mac.ID, hello); err != nil {
		t.Fatal(err)
	}
	next := func() service.Delivery {
		t.Helper()
		ds, err := service.PendingDeliveries(ctx)
		if err != nil || len(ds) != 1 {
			t.Fatalf("deliveries = %+v, %v", ds, err)
		}
		if err := service.Delivered(ctx, ds[0]); err != nil {
			t.Fatal(err)
		}
		return ds[0]
	}
	say := func(texts ...string) {
		t.Helper()
		for _, text := range texts {
			e.clock.add(time.Millisecond)
			if _, err := service.SendToSuper(ctx, e.human, text); err != nil {
				t.Fatal(err)
			}
		}
	}
	say("hi")
	sid := next().SessionID
	updated := ir.Event{Seq: 1, SessionID: string(sid), Type: ir.SessionUpdated,
		Session: &ir.SessionInfo{Commands: []ir.Command{{Name: "compact"}, {Name: "review", Source: ir.CommandSkill}}}}
	if err := service.SessionEvent(ctx, mac.ID, protocol.SessionEvent{Channel: protocol.ChannelReliable, Event: updated}); err != nil {
		t.Fatal(err)
	}
	say("first", "/review the diff", "/tmp is full")
	if d := next(); d.Input.Text != "first" {
		t.Fatalf("first batch = %q, want only the text before the skill", d.Input.Text)
	}
	if d := next(); d.Input.Text != "/review the diff" {
		t.Fatalf("second batch = %q, want the skill alone", d.Input.Text)
	}
	if d := next(); d.Input.Text != "/tmp is full" {
		t.Fatalf("third batch = %q, want the plain slash text", d.Input.Text)
	}
}

func TestSuperOnlyCommandsRejectedAtSubmit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stub(t, &service.Online, func(model.ID) bool { return true })
	mac := e.machine(t, "mac", 'a', agentDef{Name: "coder", Runtime: ir.KindClaude}, agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"})
	cmds := []ir.Command{
		{Name: "clear", Aliases: []string{"reset", "new"}, Scope: ir.CommandScopeSuper},
		{Name: "compact"},
		{Name: "vim", Unsupported: ir.UnsupportedTerminal},
	}
	hello := protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true, Commands: cmds}}}
	if err := service.MachineConnected(ctx, mac.ID, hello); err != nil {
		t.Fatal(err)
	}

	_, err := service.Dispatch(ctx, e.human, "coder", "", "/clear the history")
	is(t, err, errs.ErrForbidden)
	_, err = service.Dispatch(ctx, e.human, "coder", "", "/vim")
	is(t, err, errs.ErrInvalid)
	_, err = service.SendToSuper(ctx, e.human, "/VIM")
	is(t, err, errs.ErrInvalid)
	j, err := service.Dispatch(ctx, e.human, "coder", "", "fix the login bug")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.FollowUp(ctx, e.human, j.ID, "/RESET", ir.ModeFollowUp)
	is(t, err, errs.ErrForbidden)
	_, err = service.FollowUp(ctx, e.human, j.ID, "/vim", ir.ModeFollowUp)
	is(t, err, errs.ErrInvalid)
	for _, text := range []string{"/compact keep the tests", "/etc/hosts has a clear typo", "please /clear the cache"} {
		if _, err := service.FollowUp(ctx, e.human, j.ID, text, ir.ModeFollowUp); err != nil {
			t.Fatalf("follow-up %q: %v", text, err)
		}
	}
}

func TestLostAckRetriesSameBatch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stub(t, &service.Online, func(model.ID) bool { return true })
	mac := e.machine(t, "mac", 'a', agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"})
	hello := protocol.Hello{Runtimes: []protocol.RuntimeProbe{{Kind: ir.KindClaude, OK: true}}}
	if err := service.MachineConnected(ctx, mac.ID, hello); err != nil {
		t.Fatal(err)
	}
	send := func(text string) {
		t.Helper()
		e.clock.add(time.Second)
		if _, err := service.SendToSuper(ctx, e.human, text); err != nil {
			t.Fatal(err)
		}
	}
	plan := func() service.Delivery {
		t.Helper()
		ds, err := service.PendingDeliveries(ctx)
		if err != nil || len(ds) != 1 {
			t.Fatalf("deliveries = %+v, %v", ds, err)
		}
		return ds[0]
	}
	claim := func(d service.Delivery, want bool) {
		t.Helper()
		if ok, err := service.Claim(ctx, d); err != nil || ok != want {
			t.Fatalf("Claim(%s) = %v, %v; want %v", d.Input.Ref, ok, err, want)
		}
	}

	send("first")
	first := plan()
	claim(first, true)
	send("second")
	retry := plan()
	if retry.Input.Ref != first.Input.Ref || !slices.Equal(retry.InputIDs, first.InputIDs) || retry.Input.Text != first.Input.Text {
		t.Fatalf("retry = %+v, want the first batch %+v again", retry, first)
	}
	claim(retry, true)
	if err := service.Delivered(ctx, retry); err != nil {
		t.Fatal(err)
	}
	claim(retry, false)
	next := plan()
	if next.Input.Ref == first.Input.Ref || !strings.Contains(next.Input.Text, "second") || strings.Contains(next.Input.Text, "first") {
		t.Fatalf("next = %+v, want only the second input", next)
	}
	claim(next, true)
	if err := service.Delivered(ctx, next); err != nil {
		t.Fatal(err)
	}

	send("third")
	send("fourth")
	both := plan()
	if len(both.InputIDs) != 2 {
		t.Fatalf("plan = %+v, want third and fourth together", both)
	}
	if err := model.Atomic(ctx, func(tx *sql.Tx) error { return model.MarkInputsSent(ctx, tx, both.InputIDs[:1]) }); err != nil {
		t.Fatal(err)
	}
	claim(both, false)
	last := plan()
	if !slices.Equal(last.InputIDs, both.InputIDs[1:]) {
		t.Fatalf("after a stale claim: plan = %+v, want only fourth", last)
	}
	claim(last, true)
}

func TestAgentMaxConcurrent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.machine(t, "mac", 'a')
	stub(t, &service.Online, func(model.ID) bool { return true })

	ag, err := service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "mac", Name: "coder", Runtime: ir.KindClaude})
	if err != nil || ag.MaxConcurrent != 4 {
		t.Fatalf("default MaxConcurrent = %d, %v; want 4", ag.MaxConcurrent, err)
	}
	_, err = service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "mac", Name: "bad", Runtime: ir.KindClaude, MaxConcurrent: -1})
	is(t, err, errs.ErrInvalid)
	zero := 0
	_, err = service.UpdateAgent(ctx, e.human, "coder", service.AgentPatch{MaxConcurrent: &zero})
	is(t, err, errs.ErrInvalid)

	three := 3
	ag, err = service.UpdateAgent(ctx, e.human, "coder", service.AgentPatch{MaxConcurrent: &three})
	if err != nil || ag.MaxConcurrent != 3 {
		t.Fatalf("updated MaxConcurrent = %d, %v; want 3", ag.MaxConcurrent, err)
	}
	if _, err := service.Dispatch(ctx, e.human, "coder", "", "build it"); err != nil {
		t.Fatal(err)
	}
	ds, err := service.PendingDeliveries(ctx)
	if err != nil || len(ds) != 1 || ds[0].Ensure == nil || ds[0].Ensure.MaxConcurrent != 3 {
		t.Fatalf("deliveries = %+v, %v; want Ensure.MaxConcurrent=3", ds, err)
	}
}

func TestAgentEffort(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.machine(t, "mac", 'a')
	stub(t, &service.Online, func(model.ID) bool { return true })

	ag, err := service.CreateAgent(ctx, e.human, service.AgentSpec{
		Machine: "mac", Name: "coder", Runtime: ir.KindClaude, Model: "claude-sonnet-4-6", Effort: "high",
	})
	if err != nil || ag.Effort != "high" || ag.Model != "claude-sonnet-4-6" {
		t.Fatalf("agent = %+v, %v; want effort=high", ag, err)
	}
	if _, err := service.Dispatch(ctx, e.human, "coder", "", "work"); err != nil {
		t.Fatal(err)
	}
	ds, err := service.PendingDeliveries(ctx)
	if err != nil || len(ds) != 1 || ds[0].Ensure == nil || ds[0].Ensure.Effort != "high" {
		t.Fatalf("deliveries = %+v, %v; want Ensure.Effort=high", ds, err)
	}
	maxEffort := "max"
	ag, err = service.UpdateAgent(ctx, e.human, "coder", service.AgentPatch{Effort: &maxEffort})
	if err != nil || ag.Effort != "max" {
		t.Fatalf("updated effort = %q, %v; want max", ag.Effort, err)
	}
	empty := ""
	ag, err = service.UpdateAgent(ctx, e.human, "coder", service.AgentPatch{Effort: &empty})
	if err != nil || ag.Effort != "" {
		t.Fatalf("cleared effort = %q, %v; want empty", ag.Effort, err)
	}
}

func TestSuperStagesFollowUpBeforeTurnStarts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.machine(t, "mac", 'a')
	stub(t, &service.Online, func(model.ID) bool { return true })
	if _, err := service.CreateAgent(ctx, e.human, service.AgentSpec{Machine: "mac", Name: "solax", Runtime: ir.KindPi, Super: true}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.SendToSuper(ctx, e.human, "first"); err != nil {
		t.Fatal(err)
	}
	second, err := service.SendToSuper(ctx, e.human, "second")
	if err != nil {
		t.Fatal(err)
	}

	ds, err := service.PendingDeliveries(ctx)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deliveries = %+v, %v; want 1", ds, err)
	}
	if len(ds[0].InputIDs) != 1 || ds[0].Input.Text != "first" {
		t.Fatalf("first delivery = %+v, want only 'first'", ds[0])
	}

	ins, err := service.SessionInputs(ctx, e.human, ds[0].SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ins) != 1 || ins[0].Text != "second" || ins[0].MessageID != string(second.ID) || ins[0].State != protocol.InputQueued {
		t.Fatalf("staged inputs = %+v, want queued 'second' linked to %s", ins, second.ID)
	}
}
