package model

import "time"

type Actor struct {
	Kind      AuthorKind
	ID        ID
	OwnerID   ID
	SessionID ID
}

func (a Actor) Author() Author { return Author{Kind: a.Kind, ID: a.ID} }

type TokenRequest struct {
	OwnerID   ID
	AgentID   ID
	SessionID ID
	Task      ID
	Super     bool
	TTL       time.Duration
}
