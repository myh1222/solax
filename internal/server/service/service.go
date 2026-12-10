package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/pkg/protocol"
)

var (
	Now  = time.Now
	Send = func(ctx context.Context, machineID model.ID, env protocol.Envelope) (protocol.Ack, error) {
		return protocol.Ack{}, errs.ErrUnavailable
	}
	Online     = func(machineID model.ID) bool { return false }
	Disconnect = func(machineID model.ID) {}
	Publish    = func(ctx context.Context, ownerID model.ID, event string, payload any) {}
	IssueToken = func(ctx context.Context, r model.TokenRequest) (string, error) { return "", nil }
	Wake       = func() {}
)

func requireManager(a model.Actor) error {
	if a.Kind != model.AuthorHuman && a.Kind != model.AuthorSuper && a.Kind != model.AuthorWorkflow {
		return errs.ErrForbidden
	}
	return nil
}

func requireCaller(a model.Actor) error {
	if a.Kind != model.AuthorHuman && a.Kind != model.AuthorSuper {
		return errs.ErrForbidden
	}
	return nil
}

func requireHuman(a model.Actor) error {
	if a.Kind != model.AuthorHuman {
		return errs.ErrForbidden
	}
	return nil
}

func owned(a model.Actor, owner model.ID) error {
	if a.OwnerID == "" || a.OwnerID != owner {
		return errs.ErrNotFound
	}
	return nil
}

var zeroTime time.Time

func clock() time.Time { return Now().UTC().Truncate(time.Millisecond) }

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return b
}

const (
	PushAgents         = "agents.changed"
	PushProjects       = "projects.changed"
	PushMachines       = "machines.changed"
	PushTask           = "task"
	PushSession        = "session.event"
	PushSessionInputs  = "session.inputs"
	PushMessage        = "super.message"
	PushMessageDeleted = "super.message.deleted"
	PushChat           = "super.chat"
	PushWorkflow       = "workflow"
)

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
