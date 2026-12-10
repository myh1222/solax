package service

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func Dispatch(ctx context.Context, a model.Actor, agentRef, projectRef, prompt string) (model.Task, error) {
	if err := requireManager(a); err != nil {
		return model.Task{}, err
	}
	var (
		j        model.Task
		launched bool
	)
	err := model.Atomic(ctx, func(tx *sql.Tx) (err error) {
		j, launched, err = dispatch(ctx, tx, a, agentRef, projectRef, prompt, "")
		return err
	})
	if err != nil {
		return model.Task{}, err
	}
	dispatched(ctx, j, launched)
	return j, nil
}

func dispatch(ctx context.Context, tx *sql.Tx, a model.Actor, agentRef, projectRef, prompt string, workflow model.ID) (j model.Task, launched bool, err error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return model.Task{}, false, fmt.Errorf("%w: empty prompt", errs.ErrInvalid)
	}
	ag, err := resolveAgentRef(ctx, tx, a, agentRef)
	if err != nil {
		return model.Task{}, false, err
	}
	if ag.Role == model.RoleSuper {
		return model.Task{}, false, fmt.Errorf("%w: %q is the Super Agent; send it a message instead", errs.ErrInvalid, ag.Name)
	}
	if err := permitCommand(ctx, tx, ag, "", prompt); err != nil {
		return model.Task{}, false, err
	}
	title := clip(firstLine(prompt), 80)
	var p model.Project
	if strings.TrimSpace(projectRef) == "" {
		if p, err = launchProject(ctx, tx, a, ag, title); err != nil {
			return model.Task{}, false, err
		}
		launched = true
	} else if p, err = projectFor(ctx, tx, a, ag, projectRef); err != nil {
		return model.Task{}, false, err
	}
	num, err := model.NextTaskNumber(ctx, tx, a.OwnerID)
	if err != nil {
		return model.Task{}, false, err
	}
	var chatID model.ID
	if a.Kind == model.AuthorSuper && a.SessionID != "" {
		chatID = resolveChatID(ctx, tx, a.OwnerID, a.SessionID)
	}
	now := clock()
	j = model.Task{
		ID: model.NewIDAt(model.PrefixTask, now), Number: num, OwnerID: a.OwnerID, AgentID: ag.ID, ProjectID: p.ID, SessionID: model.NewIDAt(model.PrefixSession, now),
		RequestedBy: a.Kind, TurnBy: a.Kind, WorkflowID: workflow, ChatID: chatID, Title: title, Prompt: prompt, State: model.TaskQueued,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := model.SaveSession(ctx, tx, model.Session{ID: j.SessionID, AgentID: ag.ID, TaskID: j.ID, State: model.SessionStopped, UpdatedAt: now}); err != nil {
		return model.Task{}, false, err
	}
	if err := model.SaveTask(ctx, tx, j); err != nil {
		return model.Task{}, false, err
	}
	return j, launched, model.AddInput(ctx, tx, model.Input{ID: model.NewIDAt(model.PrefixInput, now), SessionID: j.SessionID, Mode: ir.ModePrompt, Author: a.Kind, Text: prompt, CreatedAt: now})
}

func projectFor(ctx context.Context, tx *sql.Tx, a model.Actor, ag model.Agent, projectRef string) (model.Project, error) {
	p, err := resolveProjectRef(ctx, tx, a, projectRef)
	if err != nil {
		return model.Project{}, err
	}
	src, err := sourceOf(p.Source)
	if err != nil {
		return model.Project{}, err
	}
	m, err := model.GetMachine(ctx, tx, ag.MachineID)
	if err != nil {
		return model.Project{}, err
	}
	if err := src.check(m); err != nil {
		return model.Project{}, fmt.Errorf("agent %s in project %s: %w", ag.Name, p.Name, err)
	}
	return p, nil
}

func dispatched(ctx context.Context, j model.Task, launched bool) {
	if launched {
		Publish(ctx, j.OwnerID, PushProjects, nil)
	}
	publishTask(ctx, j)
	Wake()
}

func FollowUp(ctx context.Context, a model.Actor, taskID model.ID, text string, mode ir.InputMode) (model.Task, error) {
	if err := requireManager(a); err != nil {
		return model.Task{}, err
	}
	var (
		j    model.Task
		post afterCommit
	)
	err := model.Atomic(ctx, func(tx *sql.Tx) (err error) {
		post = nil
		j, err = followUp(ctx, tx, a, taskID, text, mode, &post)
		return err
	})
	if err != nil {
		return model.Task{}, err
	}
	post.run()
	publishTask(ctx, j)
	Wake()
	return j, nil
}

func followUp(ctx context.Context, tx *sql.Tx, a model.Actor, taskID model.ID, text string, mode ir.InputMode, post *afterCommit) (model.Task, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return model.Task{}, fmt.Errorf("%w: empty text", errs.ErrInvalid)
	}
	switch mode {
	case "", ir.ModeFollowUp, ir.ModeSteer:
	default:
		return model.Task{}, fmt.Errorf("%w: mode %q: want follow_up or steer", errs.ErrInvalid, mode)
	}
	j, err := ownedTask(ctx, tx, a, taskID)
	if err != nil {
		return model.Task{}, err
	}
	if j.State == model.TaskCancelled {
		return model.Task{}, fmt.Errorf("%w: task %s is cancelled", errs.ErrConflict, j.ID)
	}
	ag, err := model.GetAgent(ctx, tx, j.AgentID)
	if err != nil {
		return model.Task{}, err
	}
	if err := permitCommand(ctx, tx, ag, j.SessionID, text); err != nil {
		return model.Task{}, err
	}
	mode = inputMode(j.State, mode)
	turnBy, note := turnAfterInput(j, a.Kind, mode)
	if note {
		if _, err := superInput(ctx, tx, j.OwnerID, j.ChatID, ir.ModeNote, inputNote(j, ag.Name, mode, text)); err != nil {
			return model.Task{}, err
		}
	}
	now := clock()
	if j.State.Terminal() {
		j.State, j.Error = model.TaskQueued, ""
	}
	j.TurnBy, j.UpdatedAt = turnBy, now
	if err := model.SaveTask(ctx, tx, j); err != nil {
		return model.Task{}, err
	}
	if err := model.AddInput(ctx, tx, model.Input{ID: model.NewIDAt(model.PrefixInput, now), SessionID: j.SessionID, Mode: mode, Author: a.Kind, Text: text, CreatedAt: now}); err != nil {
		return model.Task{}, err
	}
	ses, err := model.GetSession(ctx, tx, j.SessionID)
	if err != nil {
		return model.Task{}, err
	}
	return j, queueSessionInputsFor(ctx, tx, j.OwnerID, ses, ag, post)
}

func permitCommand(ctx context.Context, db model.Querier, ag model.Agent, sessionID model.ID, text string) error {
	if _, _, ok := ir.ParseSlash(text); !ok {
		return nil
	}
	cmds, err := commandsFor(ctx, db, ag, sessionID)
	if err != nil {
		return err
	}
	if ag.Role != model.RoleSuper {
		if c, ok := ir.SuperOnly(cmds, text); ok {
			return fmt.Errorf("%w: /%s is only for the Super Agent", errs.ErrForbidden, c.Name)
		}
	}
	if c, ok := ir.UnsupportedCommand(cmds, text); ok {
		return fmt.Errorf("%w: /%s is not supported: %s", errs.ErrInvalid, c.Name, c.Unsupported)
	}
	return nil
}

func commandsFor(ctx context.Context, db model.Querier, ag model.Agent, sessionID model.ID) ([]ir.Command, error) {
	if sessionID != "" {
		cmds, err := model.LastSessionCommands(ctx, db, sessionID)
		if err != nil || len(cmds) > 0 {
			return cmds, err
		}
	}
	m, err := model.GetMachine(ctx, db, ag.MachineID)
	if err != nil {
		return nil, err
	}
	for _, p := range m.Runtimes {
		if p.Kind == ag.Runtime {
			return p.Commands, nil
		}
	}
	return nil, nil
}

func CancelTask(ctx context.Context, a model.Actor, taskID model.ID) (model.Task, error) {
	if err := requireManager(a); err != nil {
		return model.Task{}, err
	}
	var (
		j    model.Task
		post afterCommit
	)
	err := model.Atomic(ctx, func(tx *sql.Tx) error {
		post = nil
		var err error
		if j, err = ownedTask(ctx, tx, a, taskID); err != nil {
			return err
		}
		j, err = cancelTask(ctx, tx, a, j, &post)
		return err
	})
	if err != nil {
		return model.Task{}, err
	}
	post.run()
	return j, nil
}

func cancelTask(ctx context.Context, tx *sql.Tx, a model.Actor, j model.Task, post *afterCommit) (model.Task, error) {
	if j.State.Terminal() && j.State != model.TaskDone {
		return j, nil
	}
	pending, err := model.ListPendingInputs(ctx, tx, j.SessionID)
	if err != nil {
		return j, err
	}
	ids := make([]model.ID, len(pending))
	for i, in := range pending {
		ids[i] = in.ID
	}
	if err := model.MarkInputsSent(ctx, tx, ids); err != nil {
		return j, err
	}
	if err := model.MarkInputsConsumed(ctx, tx, ids); err != nil {
		return j, err
	}
	if _, err := model.ConsumeSentInputs(ctx, tx, j.SessionID); err != nil {
		return j, err
	}
	j.State, j.UpdatedAt = model.TaskCancelled, clock()
	if err := model.SaveTask(ctx, tx, j); err != nil {
		return j, err
	}
	ses, err := model.GetSession(ctx, tx, j.SessionID)
	if err != nil {
		return j, err
	}
	ag, err := model.GetAgent(ctx, tx, j.AgentID)
	if err != nil {
		return j, err
	}
	if err := queueSessionInputsFor(ctx, tx, j.OwnerID, ses, ag, post); err != nil {
		return j, err
	}
	cancelled := j
	post.add(func() {
		ctx := context.WithoutCancel(ctx)
		if ses.Live && Online(ag.MachineID) {
			env := protocol.Envelope{Type: protocol.TypeSessionStop, Payload: mustJSON(protocol.SessionStop{SessionID: string(cancelled.SessionID), Reason: "task cancelled"})}
			_, _ = Send(ctx, ag.MachineID, env)
		}
		Publish(ctx, cancelled.OwnerID, PushTask, wireTask(ctx, cancelled))
		if cancelled.WorkflowID != "" {
			WakeWorkflow(cancelled.WorkflowID)
		}
	})
	if mode := cancelMode(j, a.Kind); mode != "" {
		return j, toSuper(ctx, tx, j.OwnerID, j.ChatID, fmt.Sprintf("[task %s] agent %s: cancelled by the user", taskTag(j), ag.Name), "", mode, post)
	}
	return j, nil
}

func Tasks(ctx context.Context, a model.Actor, limit int) ([]model.Task, error) {
	if err := requireManager(a); err != nil {
		return nil, err
	}
	return model.ListTasks(ctx, model.ReadDB, a.OwnerID, limit)
}

func Task(ctx context.Context, a model.Actor, id model.ID) (model.Task, error) {
	if err := requireManager(a); err != nil {
		return model.Task{}, err
	}
	return ownedTask(ctx, model.ReadDB, a, id)
}

func ownedTask(ctx context.Context, db model.Querier, a model.Actor, id model.ID) (model.Task, error) {
	if num, ok := protocol.ParseTaskNumber(string(id)); ok {
		j, err := model.GetTaskByNumber(ctx, db, a.OwnerID, num)
		if err != nil {
			return model.Task{}, fmt.Errorf("task %s: %w", id, err)
		}
		return j, nil
	}
	j, err := model.GetTask(ctx, db, id)
	if err != nil {
		return model.Task{}, fmt.Errorf("task %s: %w", id, err)
	}
	if err := owned(a, j.OwnerID); err != nil {
		return model.Task{}, fmt.Errorf("task %s: %w", id, err)
	}
	return j, nil
}

func taskTag(j model.Task) string {
	if j.Number > 0 {
		return fmt.Sprintf("%s %s", j.ID, j.Code())
	}
	return string(j.ID)
}

func publishTask(ctx context.Context, j model.Task) {
	Publish(ctx, j.OwnerID, PushTask, wireTask(ctx, j))
}

func wireTask(ctx context.Context, j model.Task) protocol.Task {
	ag, _ := model.GetAgent(ctx, model.ReadDB, j.AgentID)
	var project string
	if j.ProjectID != "" {
		p, _ := model.GetProject(ctx, model.ReadDB, j.ProjectID)
		project = p.Name
	}
	return model.WireTask(j, ag.Name, project)
}

func applyTaskEvent(j *model.Task, ev ir.Event) bool {
	if j.State == model.TaskCancelled {
		return false
	}
	switch ev.Type {
	case ir.TurnStarted:
		j.State, j.Result, j.Error = model.TaskRunning, "", ""
		return true
	case ir.ItemCompleted:
		if j.State == model.TaskRunning && ev.Item != nil && ev.Item.Kind == ir.ItemAgentMessage && strings.TrimSpace(ev.Item.Text) != "" {
			j.Result = ev.Item.Text
			return true
		}
	case ir.TurnCompleted:
		if ev.Turn == nil {
			return false
		}
		switch ev.Turn.Status {
		case ir.TurnOK:
			j.State = model.TaskDone
			if ev.Turn.Answer != nil {
				j.Result = *ev.Turn.Answer
			}
		case ir.TurnInterrupted:
			j.State, j.Result, j.Error = model.TaskFailed, "", "interrupted"
		default:
			j.State, j.Result, j.Error = model.TaskFailed, "", "turn failed"
			if ev.Turn.Error != nil && ev.Turn.Error.Message != "" {
				j.Error = ev.Turn.Error.Message
			}
		}
		return true
	case ir.CommandCompleted:
		if j.State == model.TaskQueued {
			j.State, j.Result, j.Error = model.TaskDone, "", ""
			return true
		}
	case ir.NoticeEmitted:
		if ev.Notice == nil || ev.Notice.Code != ir.NoticeInputDropped || j.State == model.TaskRunning || j.State == model.TaskFailed {
			return false
		}
		j.State, j.Result, j.Error = model.TaskFailed, "", ev.Notice.Message
		return true
	case ir.SessionExitedEvent:
		if !j.State.Terminal() {
			j.State, j.Result, j.Error = model.TaskFailed, "", "agent process exited"
			if ev.Session != nil && ev.Session.Reason != "" {
				j.Error += ": " + ev.Session.Reason
			}
			return true
		}
	}
	return false
}
