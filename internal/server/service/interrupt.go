package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func InterruptSuper(ctx context.Context, a model.Actor) error {
	return InterruptSuperChat(ctx, a, "")
}

func InterruptSuperChat(ctx context.Context, a model.Actor, chatID model.ID) error {
	if err := requireHuman(a); err != nil {
		return err
	}
	var (
		ag  model.Agent
		ses model.Session
	)
	err := model.Snapshot(ctx, func(tx *sql.Tx) error {
		var err error
		if ag, err = superAgent(ctx, tx); err != nil {
			return err
		}
		if chatID != "" {
			chat, err := model.GetChat(ctx, tx, chatID)
			if err != nil {
				return err
			}
			if err := owned(a, chat.OwnerID); err != nil {
				return err
			}
			if chat.SessionID == "" {
				return errs.ErrNotFound
			}
			ses, err = model.GetSession(ctx, tx, chat.SessionID)
			return err
		}
		if chat, err := model.DefaultChat(ctx, tx, a.OwnerID); err == nil && chat.SessionID != "" {
			ses, err = model.GetSession(ctx, tx, chat.SessionID)
			return err
		}
		ses, err = model.GetSessionFor(ctx, tx, ag.ID, "")
		return err
	})
	if errors.Is(err, errs.ErrNotFound) && ag.ID != "" {
		return nil
	}
	if err != nil {
		return err
	}
	return interrupt(ctx, ag, ses)
}

func InterruptTask(ctx context.Context, a model.Actor, taskID model.ID) (model.Task, error) {
	if err := requireManager(a); err != nil {
		return model.Task{}, err
	}
	var (
		j   model.Task
		ag  model.Agent
		ses model.Session
	)
	err := model.Snapshot(ctx, func(tx *sql.Tx) error {
		var err error
		if j, err = ownedTask(ctx, tx, a, taskID); err != nil || j.State != model.TaskRunning {
			return err
		}
		if ag, err = model.GetAgent(ctx, tx, j.AgentID); err != nil {
			return err
		}
		ses, err = model.GetSession(ctx, tx, j.SessionID)
		return err
	})
	if err != nil || j.State != model.TaskRunning {
		return j, err
	}
	return j, interrupt(ctx, ag, ses)
}

func interrupt(ctx context.Context, ag model.Agent, ses model.Session) error {
	if !ses.Live || !Online(ag.MachineID) {
		return nil
	}
	env := protocol.Envelope{Type: protocol.TypeSessionDeliver, Payload: mustJSON(protocol.SessionDeliver{
		SessionID: string(ses.ID), Input: ir.Input{Mode: ir.ModeInterrupt},
	})}
	ack, err := Send(ctx, ag.MachineID, env)
	if err != nil {
		return err
	}
	if !ack.OK {
		return fmt.Errorf("%w: interrupt: %s", errs.ErrUnavailable, ack.Error)
	}
	return nil
}
