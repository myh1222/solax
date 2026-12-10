package model

import (
	"context"
	"strings"
	"time"

	"github.com/austiecodes/solax/pkg/ir"
)

type Input struct {
	ID        ID
	SessionID ID
	Mode      ir.InputMode
	Author    AuthorKind
	Text      string
	MessageID ID
	System    bool
	Sent      bool
	Consumed  bool
	Batch     ID
	CreatedAt time.Time
}

const inputCols = `id, session_id, mode, author, text, message_id, system, sent, consumed, batch, created_at`

func AddInput(ctx context.Context, db Executor, in Input) error {
	if in.Mode == "" {
		in.Mode = ir.ModeFollowUp
	}
	_, err := exec(ctx, db, `INSERT INTO inputs(id, session_id, mode, author, text, message_id, system, sent, consumed, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.SessionID, in.Mode, in.Author, in.Text, in.MessageID, b2i(in.System), b2i(in.Sent), b2i(in.Consumed), ms(in.CreatedAt))
	return err
}

func GetInput(ctx context.Context, db Querier, id ID) (Input, error) {
	return scanInput(db.QueryRowContext(ctx, `SELECT `+inputCols+` FROM inputs WHERE id = ?`, id))
}

func ListPendingInputs(ctx context.Context, db Querier, sessionID ID) ([]Input, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+inputCols+` FROM inputs
		WHERE session_id = ? AND sent = 0 ORDER BY created_at, rowid`, sessionID)
	return collect(rows, err, scanInput)
}

func ListStagedInputs(ctx context.Context, db Querier, sessionID ID) ([]Input, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+inputCols+` FROM inputs
		WHERE session_id = ? AND consumed = 0 AND system = 0 AND mode NOT IN ('note', 'prompt') ORDER BY created_at, rowid`, sessionID)
	return collect(rows, err, scanInput)
}

func HasActiveInput(ctx context.Context, db Querier, sessionID ID) (bool, error) {
	var has int
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM inputs WHERE session_id = ? AND consumed = 0 AND mode != 'note')`, sessionID).Scan(&has)
	return has != 0, mapErr(err)
}

func ChatInputActivity(ctx context.Context, db Querier, sessionID ID) (sent, queued bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sent = 1), 0), COALESCE(MAX(sent = 0), 0)
  FROM inputs WHERE session_id = ? AND consumed = 0 AND mode != 'note'`, sessionID).Scan(&sent, &queued)
	return sent, queued, mapErr(err)
}

func scanInput(s scanner) (Input, error) {
	var in Input
	var mode, author string
	var system, sent, consumed, created int64
	err := s.Scan(&in.ID, &in.SessionID, &mode, &author, &in.Text, &in.MessageID, &system, &sent, &consumed, &in.Batch, &created)
	in.Mode, in.Author = ir.InputMode(mode), AuthorKind(author)
	in.System, in.Sent, in.Consumed, in.CreatedAt = system != 0, sent != 0, consumed != 0, tm(created)
	return in, mapErr(err)
}

func MarkInputsSent(ctx context.Context, db Executor, ids []ID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := exec(ctx, db, `UPDATE inputs SET sent = 1 WHERE id IN (`+marks(len(ids))+`)`, idArgs(ids)...)
	return err
}

func MarkInputsConsumed(ctx context.Context, db Executor, ids []ID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := exec(ctx, db, `UPDATE inputs SET consumed = 1 WHERE id IN (`+marks(len(ids))+`)`, idArgs(ids)...)
	return err
}

func ConsumeInputsByBatch(ctx context.Context, db Executor, sessionID, ref ID) (bool, error) {
	if ref == "" {
		return false, nil
	}
	res, err := exec(ctx, db, `UPDATE inputs SET consumed = 1 WHERE session_id = ? AND consumed = 0 AND (batch = ? OR id = ?)`, sessionID, ref, ref)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, mapErr(err)
}

func ConsumeSentInputs(ctx context.Context, db Executor, sessionID ID) (bool, error) {
	res, err := exec(ctx, db, `UPDATE inputs SET consumed = 1 WHERE session_id = ? AND sent = 1 AND consumed = 0`, sessionID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, mapErr(err)
}

func DeletePendingInput(ctx context.Context, db Executor, sessionID, id ID) (bool, error) {
	res, err := exec(ctx, db, `DELETE FROM inputs WHERE id = ? AND session_id = ? AND sent = 0 AND batch = ''`, id, sessionID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, mapErr(err)
}

func PromotePendingInput(ctx context.Context, db Executor, sessionID, id ID, mode ir.InputMode) (bool, error) {
	res, err := exec(ctx, db, `UPDATE inputs SET mode = ? WHERE id = ? AND session_id = ? AND sent = 0 AND batch = ''`, mode, id, sessionID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, mapErr(err)
}

func ClaimInputs(ctx context.Context, db Executor, batch ID, ids []ID) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	args := append([]any{batch, batch}, idArgs(ids)...)
	res, err := exec(ctx, db, `UPDATE inputs SET batch = ? WHERE sent = 0 AND batch IN ('', ?) AND id IN (`+marks(len(ids))+`)`, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == int64(len(ids)), mapErr(err)
}

func marks(n int) string {
	return "?" + strings.Repeat(", ?", n-1)
}

func idArgs(ids []ID) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func ListPendingSessions(ctx context.Context, db Querier) ([]ID, error) {
	rows, err := db.QueryContext(ctx, `SELECT session_id FROM inputs WHERE sent = 0 AND mode != 'note' GROUP BY session_id ORDER BY MIN(created_at), MIN(rowid)`)
	return collect(rows, err, func(s scanner) (ID, error) {
		var id ID
		return id, mapErr(s.Scan(&id))
	})
}
