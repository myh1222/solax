package model

import (
	"context"
	"time"

	"github.com/austiecodes/solax/internal/errs"
)

type AuthorKind string

const (
	AuthorHuman    AuthorKind = "human"
	AuthorAgent    AuthorKind = "agent"
	AuthorSuper    AuthorKind = "super"
	AuthorSystem   AuthorKind = "system"
	AuthorWorkflow AuthorKind = "workflow"
)

type Author struct {
	Kind AuthorKind
	ID   ID
}

type MessageKind string

const (
	MessageChat         MessageKind = "chat"
	MessageSystem       MessageKind = "system"
	MessageSessionReset MessageKind = "session_reset"
)

type Message struct {
	ID        ID
	OwnerID   ID
	ChatID    ID
	Seq       int64
	Author    Author
	Kind      MessageKind
	Text      string
	CreatedAt time.Time
}

const messageCols = `id, owner_id, chat_id, seq, author_kind, author_id, kind, text, created_at`

func GetMessage(ctx context.Context, db Querier, id ID) (Message, error) {
	return scanMessage(db.QueryRowContext(ctx, `SELECT `+messageCols+` FROM messages WHERE id = ?`, id))
}

func AppendMessage(ctx context.Context, db QueryExecutor, m Message) (Message, error) {
	if m.OwnerID == "" {
		return m, errs.ErrInvalid
	}
	err := db.QueryRowContext(ctx, `UPDATE owners SET super_seq = super_seq + 1 WHERE id = ? RETURNING super_seq`,
		m.OwnerID).Scan(&m.Seq)
	if err != nil {
		return m, mapErr(err)
	}
	_, err = exec(ctx, db, `INSERT INTO messages(`+messageCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.OwnerID, m.ChatID, m.Seq, m.Author.Kind, m.Author.ID, m.Kind, m.Text, ms(m.CreatedAt))
	return m, err
}

func ListMessages(ctx context.Context, db Querier, ownerID ID, chatID ID, since int64, limit int) ([]Message, error) {
	if chatID != "" {
		rows, err := db.QueryContext(ctx, `SELECT `+messageCols+` FROM messages WHERE owner_id = ? AND chat_id = ? AND seq > ?
			ORDER BY seq LIMIT ?`, ownerID, chatID, since, limitOr(limit))
		return collect(rows, err, scanMessage)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+messageCols+` FROM messages WHERE owner_id = ? AND seq > ?
		ORDER BY seq LIMIT ?`, ownerID, since, limitOr(limit))
	return collect(rows, err, scanMessage)
}

func DeleteMessage(ctx context.Context, db Executor, ownerID, id ID) error {
	_, err := exec(ctx, db, `DELETE FROM messages WHERE owner_id = ? AND id = ?`, ownerID, id)
	return err
}

func scanMessage(s scanner) (Message, error) {
	var m Message
	var authorKind, kind string
	var created int64
	if err := s.Scan(&m.ID, &m.OwnerID, &m.ChatID, &m.Seq, &authorKind, &m.Author.ID, &kind, &m.Text, &created); err != nil {
		return m, mapErr(err)
	}
	m.Author.Kind, m.Kind, m.CreatedAt = AuthorKind(authorKind), MessageKind(kind), tm(created)
	return m, nil
}
