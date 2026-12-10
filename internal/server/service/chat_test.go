package service_test

import (
	"context"
	"testing"

	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/internal/server/service"
	"github.com/austiecodes/solax/pkg/ir"
)

func TestMultiChatIsolation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.machine(t, "mac", 'a',
		agentDef{Name: "router", Runtime: ir.KindClaude, Role: "super"},
		agentDef{Name: "coder", Runtime: ir.KindClaude},
	)

	c1, err := service.CreateChat(ctx, e.human, "")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := service.CreateChat(ctx, e.human, "Second topic")
	if err != nil {
		t.Fatal(err)
	}
	if c1.ID == c2.ID || c1.SessionID == c2.SessionID {
		t.Fatalf("chats not isolated: c1=%+v c2=%+v", c1, c2)
	}

	if _, err := service.SendToSuperChat(ctx, e.human, c1.ID, "hello first chat", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SendToSuperChat(ctx, e.human, c2.ID, "hello second chat", ""); err != nil {
		t.Fatal(err)
	}

	m1, err := service.SuperMessages(ctx, e.human, c1.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := service.SuperMessages(ctx, e.human, c2.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1) != 1 || m1[0].Text != "hello first chat" {
		t.Fatalf("chat 1 messages = %+v, want [hello first chat]", m1)
	}
	if len(m2) != 1 || m2[0].Text != "hello second chat" {
		t.Fatalf("chat 2 messages = %+v, want [hello second chat]", m2)
	}

	chats, err := service.SuperChats(ctx, e.human)
	if err != nil {
		t.Fatal(err)
	}
	var gotTitle string
	for _, c := range chats {
		if c.ID == string(c1.ID) {
			gotTitle = c.Title
		}
	}
	if gotTitle != "hello first chat" {
		t.Fatalf("c1 auto title = %q, want %q", gotTitle, "hello first chat")
	}

	superInC2 := model.Actor{Kind: model.AuthorSuper, ID: "agt_router", OwnerID: e.owner.ID, SessionID: c2.SessionID}
	if _, err := service.SuperReply(ctx, superInC2, "reply in chat 2"); err != nil {
		t.Fatal(err)
	}
	m2, err = service.SuperMessages(ctx, e.human, c2.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2) != 2 || m2[1].Text != "reply in chat 2" {
		t.Fatalf("chat 2 messages after reply = %+v", m2)
	}
}
