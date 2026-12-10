package service_test

import (
	"context"
	"testing"

	"github.com/austiecodes/solax/internal/agent"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/internal/server/service"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func TestSessionResetClearsPersistedResumeID(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	machine := env.machine(t, "host", 'a', agentDef{Name: "router", Runtime: ir.KindAgy, Role: "super"})
	ag, err := model.GetAgentByName(ctx, model.ReadDB, "router")
	if err != nil {
		t.Fatal(err)
	}
	const id model.ID = "ses_reset"
	ref := ir.SessionRef{Kind: ir.KindAgy, NativeID: "old-history"}
	if err := model.SaveSession(ctx, model.WriteDB, model.Session{
		ID: id, AgentID: ag.ID, Ref: &ref, Live: true, State: ir.SessionIdle,
	}); err != nil {
		t.Fatal(err)
	}
	ev := agent.SessionReset(ir.SessionRef{Kind: ir.KindAgy}, "", nil)
	ev.SessionID, ev.Seq = string(id), 1
	if err := service.SessionEvent(ctx, machine.ID, protocol.SessionEvent{Event: ev}); err != nil {
		t.Fatal(err)
	}
	got, err := model.GetSession(ctx, model.ReadDB, id)
	if err != nil || got.Ref == nil || got.Ref.NativeID != "" {
		t.Fatalf("reset ref = %+v, %v", got.Ref, err)
	}
}
