package model

import (
	"context"
	"time"

	"github.com/austiecodes/solax/pkg/protocol"
)

type Task struct {
	ID          ID
	Number      int
	OwnerID     ID
	AgentID     ID
	ProjectID   ID
	SessionID   ID
	RequestedBy AuthorKind
	TurnBy      AuthorKind
	WorkflowID  ID
	ChatID      ID
	Title       string
	Prompt      string
	State       TaskState
	Result      string
	Error       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (j Task) Code() string { return protocol.TaskCode(j.Number, string(j.ID)) }

const taskCols = `id, number, owner_id, agent_id, project_id, session_id, requested_by, turn_by, workflow_id, chat_id, title, prompt, state, result, error, created_at, updated_at`

func GetTask(ctx context.Context, db Querier, id ID) (Task, error) {
	return scanTask(db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
}

func GetTaskByNumber(ctx context.Context, db Querier, ownerID ID, number int) (Task, error) {
	return scanTask(db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE owner_id = ? AND number > 0 AND number = ?`, ownerID, number))
}

func NextTaskNumber(ctx context.Context, db Querier, ownerID ID) (int, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM tasks WHERE owner_id = ? AND number > 0`, ownerID).Scan(&n); err != nil {
		return 0, mapErr(err)
	}
	return n, nil
}

func SaveTask(ctx context.Context, db Executor, j Task) error {
	_, err := exec(ctx, db, `INSERT INTO tasks(`+taskCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET turn_by = excluded.turn_by, state = excluded.state, result = excluded.result, error = excluded.error,
			title = excluded.title, updated_at = excluded.updated_at`,
		j.ID, j.Number, j.OwnerID, j.AgentID, j.ProjectID, j.SessionID, j.RequestedBy, j.TurnBy, j.WorkflowID, j.ChatID, j.Title, j.Prompt, j.State, j.Result, j.Error,
		ms(j.CreatedAt), ms(j.UpdatedAt))
	return err
}

func ListTasks(ctx context.Context, db Querier, ownerID ID, limit int) ([]Task, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE owner_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
		ownerID, limitOr(limit))
	return collect(rows, err, scanTask)
}

func scanTask(s scanner) (Task, error) {
	var j Task
	var by, turn, state string
	var created, updated int64
	if err := s.Scan(&j.ID, &j.Number, &j.OwnerID, &j.AgentID, &j.ProjectID, &j.SessionID, &by, &turn, &j.WorkflowID, &j.ChatID, &j.Title, &j.Prompt, &state, &j.Result, &j.Error, &created, &updated); err != nil {
		return j, mapErr(err)
	}
	j.RequestedBy, j.TurnBy, j.State, j.CreatedAt, j.UpdatedAt = AuthorKind(by), AuthorKind(turn), TaskState(state), tm(created), tm(updated)
	return j, nil
}

func ListWorkflowTasks(ctx context.Context, db Querier, workflowID ID) ([]Task, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE workflow_id = ? ORDER BY created_at, id`, workflowID)
	return collect(rows, err, scanTask)
}
