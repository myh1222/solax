package service

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func SessionStateChanged(ctx context.Context, machineID model.ID, r protocol.SessionStateReport) error {
	var post afterCommit
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		ses, err := sessionOn(ctx, tx, machineID, model.ID(r.SessionID))
		if err != nil {
			return err
		}
		ses.State, ses.UpdatedAt = r.State, clock()
		ses.Live = r.State != ir.SessionExited && r.State != model.SessionStopped
		if !ses.Live {
			ses.State = model.SessionStopped
		}
		if r.Ref != nil {
			ses.Ref = r.Ref
		}
		if err := model.SaveSession(ctx, tx, ses); err != nil {
			return err
		}
		return queueChatUpdate(ctx, tx, ses, &post)
	})
	if err == nil {
		post.run()
		Wake()
	}
	return err
}

func SessionEvent(ctx context.Context, machineID model.ID, se protocol.SessionEvent) error {
	ev := se.Event
	var (
		owner model.ID
		note  protocol.SessionEventNote
		task  *model.Task
		fresh = true
		wake  bool
		post  afterCommit
	)
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		post, task, wake = nil, nil, false
		ses, err := sessionOn(ctx, tx, machineID, model.ID(ev.SessionID))
		if err != nil {
			return err
		}
		ag, err := model.GetAgent(ctx, tx, ses.AgentID)
		if err != nil {
			return err
		}
		m, err := model.GetMachine(ctx, tx, machineID)
		if err != nil {
			return err
		}
		owner = m.OwnerID
		note = protocol.SessionEventNote{SessionID: string(ses.ID), Agent: ag.Name, TaskID: string(ses.TaskID), Super: ag.Role == model.RoleSuper, Event: ev}
		if !ev.Type.Reliable() {
			return nil
		}
		if fresh, err = model.AddSessionEvent(ctx, tx, ses.ID, ev); err != nil || !fresh {
			return err
		}
		now := clock()
		ses.LastSeq = max(ses.LastSeq, int64(ev.Seq))
		var consumed bool
		switch ev.Type {
		case ir.SessionStarted:
			ses.State, ses.Live = ir.SessionIdle, true
			if ev.Session != nil {
				ref := ev.Session.Ref
				ses.Ref = &ref
			}
		case ir.SessionUpdated, ir.SessionReset:
			if ev.Session != nil && (ev.Type == ir.SessionReset || ev.Session.Ref.NativeID != "") {
				ref := ev.Session.Ref
				ses.Ref = &ref
			}
		case ir.TurnStarted:
			ses.State = ir.SessionBusy
		case ir.TurnCompleted:
			ses.State, wake = ir.SessionIdle, true
			if consumed, err = model.ConsumeSentInputs(ctx, tx, ses.ID); err != nil {
				return err
			}
		case ir.CommandCompleted:
			wake = true
			if consumed, err = model.ConsumeSentInputs(ctx, tx, ses.ID); err != nil {
				return err
			}
		case ir.ItemCompleted:
			if ev.Item != nil && ev.Item.Kind == ir.ItemUserMessage {
				if consumed, err = model.ConsumeInputsByBatch(ctx, tx, ses.ID, model.ID(ev.Item.ID)); err != nil {
					return err
				}
			}
		case ir.SessionExitedEvent:
			ses.State, ses.Live, wake = model.SessionStopped, false, true
			if consumed, err = model.ConsumeSentInputs(ctx, tx, ses.ID); err != nil {
				return err
			}
		}
		ses.UpdatedAt = now
		if err := model.SaveSession(ctx, tx, ses); err != nil {
			return err
		}
		if consumed {
			if err := queueSessionInputsFor(ctx, tx, m.OwnerID, ses, ag, &post); err != nil {
				return err
			}
		} else {
			switch ev.Type {
			case ir.SessionStarted, ir.TurnStarted, ir.TurnCompleted, ir.CommandCompleted, ir.SessionExitedEvent:
				if err := queueChatUpdate(ctx, tx, ses, &post); err != nil {
					return err
				}
			}
		}
		if ses.TaskID == "" {
			return superEvent(ctx, tx, ses, ev, &post)
		}
		j, err := model.GetTask(ctx, tx, ses.TaskID)
		if err != nil {
			return err
		}
		if changed := applyTaskEvent(&j, ev); !changed {
			return nil
		}
		j.UpdatedAt = now
		if err := model.SaveTask(ctx, tx, j); err != nil {
			return err
		}
		task = &j
		if j.State.Terminal() {
			return taskFinished(ctx, tx, j, ag, &post)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if fresh {
		Publish(ctx, owner, PushSession, note)
	}
	post.run()
	if task != nil {
		Publish(ctx, owner, PushTask, wireTask(ctx, *task))
		if task.State.Terminal() {
			wake = true
		}
	}
	if wake {
		Wake()
	}
	return nil
}

func sessionOn(ctx context.Context, db model.Querier, machineID, sessionID model.ID) (model.Session, error) {
	ses, err := model.GetSession(ctx, db, sessionID)
	if err != nil {
		return model.Session{}, fmt.Errorf("session %s: %w", sessionID, err)
	}
	ag, err := model.GetAgent(ctx, db, ses.AgentID)
	if err != nil {
		return model.Session{}, err
	}
	if ag.MachineID != machineID {
		return model.Session{}, fmt.Errorf("session %s: %w", sessionID, errs.ErrForbidden)
	}
	return ses, nil
}

func SessionEvents(ctx context.Context, a model.Actor, sessionID model.ID, after int64, limit int) ([]ir.Event, error) {
	if err := requireManager(a); err != nil {
		return nil, err
	}
	var out []ir.Event
	err := model.Snapshot(ctx, func(tx *sql.Tx) error {
		if _, _, _, err := ownedSession(ctx, tx, a, sessionID); err != nil {
			return err
		}
		var err error
		out, err = model.ListSessionEvents(ctx, tx, sessionID, after, limit)
		return err
	})
	return out, err
}

func SessionInputs(ctx context.Context, a model.Actor, sessionID model.ID) ([]protocol.PendingInput, error) {
	if err := requireManager(a); err != nil {
		return nil, err
	}
	var out []protocol.PendingInput
	err := model.Snapshot(ctx, func(tx *sql.Tx) error {
		if _, _, _, err := ownedSession(ctx, tx, a, sessionID); err != nil {
			return err
		}
		ins, err := model.ListStagedInputs(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		out = wirePendingInputs(ins)
		return nil
	})
	return out, err
}

func CancelSessionInput(ctx context.Context, a model.Actor, sessionID, inputID model.ID) error {
	if err := requireManager(a); err != nil {
		return err
	}
	var post afterCommit
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		post = nil
		ses, ag, m, err := ownedSession(ctx, tx, a, sessionID)
		if err != nil {
			return err
		}
		in, err := model.GetInput(ctx, tx, inputID)
		if err != nil {
			return err
		}
		if in.SessionID != sessionID {
			return errs.ErrNotFound
		}
		if in.Sent || in.Batch != "" {
			return fmt.Errorf("%w: input already sent to the agent", errs.ErrConflict)
		}
		ok, err := model.DeletePendingInput(ctx, tx, sessionID, inputID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: input already sent to the agent", errs.ErrConflict)
		}
		if in.MessageID != "" {
			if err := model.DeleteMessage(ctx, tx, m.OwnerID, in.MessageID); err != nil {
				return err
			}
			msgID := string(in.MessageID)
			owner := m.OwnerID
			post.add(func() {
				Publish(context.WithoutCancel(ctx), owner, PushMessageDeleted, protocol.MessageDeleted{ID: msgID})
			})
		}
		return queueSessionInputsFor(ctx, tx, m.OwnerID, ses, ag, &post)
	})
	if err == nil {
		post.run()
	}
	return err
}

func SteerSessionInput(ctx context.Context, a model.Actor, sessionID, inputID model.ID) error {
	if err := requireManager(a); err != nil {
		return err
	}
	var post afterCommit
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		post = nil
		ses, ag, m, err := ownedSession(ctx, tx, a, sessionID)
		if err != nil {
			return err
		}
		if !ses.Live || ses.State != ir.SessionBusy {
			return fmt.Errorf("%w: session is not running", errs.ErrConflict)
		}
		if !runtimeCaps(m, ag.Runtime).Native[ir.ModeSteer] {
			return fmt.Errorf("%w: runtime %s does not support steering", errs.ErrConflict, ag.Runtime)
		}
		in, err := model.GetInput(ctx, tx, inputID)
		if err != nil {
			return err
		}
		if in.SessionID != sessionID {
			return errs.ErrNotFound
		}
		if in.Sent || in.Batch != "" {
			return fmt.Errorf("%w: input already sent to the agent", errs.ErrConflict)
		}
		cmds, err := commandsFor(ctx, tx, ag, sessionID)
		if err != nil {
			return err
		}
		if isCommand(cmds, in.Mode, in.Text) {
			return fmt.Errorf("%w: slash commands cannot steer a running turn", errs.ErrConflict)
		}
		ok, err := model.PromotePendingInput(ctx, tx, sessionID, inputID, ir.ModeSteer)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: input already sent to the agent", errs.ErrConflict)
		}
		return queueSessionInputsFor(ctx, tx, m.OwnerID, ses, ag, &post)
	})
	if err == nil {
		post.run()
		Wake()
	}
	return err
}

func ownedSession(ctx context.Context, db model.Querier, a model.Actor, sessionID model.ID) (model.Session, model.Agent, model.Machine, error) {
	ses, err := model.GetSession(ctx, db, sessionID)
	if err != nil {
		return model.Session{}, model.Agent{}, model.Machine{}, err
	}
	ag, err := model.GetAgent(ctx, db, ses.AgentID)
	if err != nil {
		return model.Session{}, model.Agent{}, model.Machine{}, err
	}
	m, err := model.GetMachine(ctx, db, ag.MachineID)
	if err != nil {
		return model.Session{}, model.Agent{}, model.Machine{}, err
	}
	if err := owned(a, m.OwnerID); err != nil {
		return model.Session{}, model.Agent{}, model.Machine{}, err
	}
	return ses, ag, m, nil
}

func wirePendingInputs(ins []model.Input) []protocol.PendingInput {
	out := make([]protocol.PendingInput, len(ins))
	for i, in := range ins {
		out[i] = model.WirePendingInput(in)
	}
	return out
}

func queueSessionInputs(ctx context.Context, db model.Querier, ses model.Session, post *afterCommit) error {
	ag, err := model.GetAgent(ctx, db, ses.AgentID)
	if err != nil {
		return err
	}
	m, err := model.GetMachine(ctx, db, ag.MachineID)
	if err != nil {
		return err
	}
	return queueSessionInputsFor(ctx, db, m.OwnerID, ses, ag, post)
}

func queueSessionInputsFor(ctx context.Context, db model.Querier, owner model.ID, ses model.Session, ag model.Agent, post *afterCommit) error {
	ins, err := model.ListStagedInputs(ctx, db, ses.ID)
	if err != nil {
		return err
	}
	note := protocol.SessionInputsNote{
		SessionID: string(ses.ID),
		TaskID:    string(ses.TaskID),
		Super:     ag.Role == model.RoleSuper,
		Inputs:    wirePendingInputs(ins),
	}
	post.add(func() { Publish(context.WithoutCancel(ctx), owner, PushSessionInputs, note) })
	return queueChatUpdate(ctx, db, ses, post)
}
