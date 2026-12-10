package model

import (
	"context"
	"time"
)

type Chat struct {
	ID        ID
	OwnerID   ID
	SessionID ID
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const chatCols = `id, owner_id, session_id, title, created_at, updated_at`

func SaveChat(ctx context.Context, db Executor, c Chat) error {
	_, err := exec(ctx, db, `INSERT INTO chats(`+chatCols+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET session_id = excluded.session_id, title = excluded.title, updated_at = excluded.updated_at`,
		c.ID, c.OwnerID, c.SessionID, c.Title, ms(c.CreatedAt), ms(c.UpdatedAt))
	return err
}

func GetChat(ctx context.Context, db Querier, id ID) (Chat, error) {
	return scanChat(db.QueryRowContext(ctx, `SELECT `+chatCols+` FROM chats WHERE id = ?`, id))
}

func GetChatBySession(ctx context.Context, db Querier, sessionID ID) (Chat, error) {
	return scanChat(db.QueryRowContext(ctx, `SELECT `+chatCols+` FROM chats WHERE session_id = ? LIMIT 1`, sessionID))
}

func DefaultChat(ctx context.Context, db Querier, ownerID ID) (Chat, error) {
	return scanChat(db.QueryRowContext(ctx, `SELECT `+chatCols+` FROM chats WHERE owner_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`, ownerID))
}

func ListChats(ctx context.Context, db Querier, ownerID ID, limit int) ([]Chat, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+chatCols+` FROM chats WHERE owner_id = ? ORDER BY updated_at DESC, id DESC LIMIT ?`,
		ownerID, limitOr(limit))
	return collect(rows, err, scanChat)
}

func scanChat(s scanner) (Chat, error) {
	var c Chat
	var created, updated int64
	if err := s.Scan(&c.ID, &c.OwnerID, &c.SessionID, &c.Title, &created, &updated); err != nil {
		return c, mapErr(err)
	}
	c.CreatedAt, c.UpdatedAt = tm(created), tm(updated)
	return c, nil
}
