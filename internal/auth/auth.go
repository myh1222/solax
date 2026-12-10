package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/model"
)

type Kind string

const (
	KindClient  Kind = "client"
	KindMachine Kind = "machine"
	KindAgent   Kind = "agent"
)

const (
	PrefixClient  = "sxc_"
	PrefixMachine = "sxm_"
	PrefixAgent   = "sxa_"
)

func NewToken(prefix string) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func KindOf(token string) (Kind, bool) {
	switch {
	case strings.HasPrefix(token, PrefixClient):
		return KindClient, true
	case strings.HasPrefix(token, PrefixMachine):
		return KindMachine, true
	case strings.HasPrefix(token, PrefixAgent):
		return KindAgent, true
	}
	return "", false
}

type Claims struct {
	Kind      Kind
	Subject   model.ID
	OwnerID   model.ID
	Super     bool
	Task      model.ID
	SessionID model.ID
	Expires   time.Time
}

func (c Claims) Actor() model.Actor {
	a := model.Actor{ID: c.Subject, OwnerID: c.OwnerID, SessionID: c.SessionID}
	switch {
	case c.Kind == KindClient:
		a.Kind = model.AuthorHuman
	case c.Super:
		a.Kind = model.AuthorSuper
	default:
		a.Kind = model.AuthorAgent
	}
	return a
}

var secret []byte

func SetSecret(s []byte) { secret = s }

func Verify(ctx context.Context, token string) (Claims, error) {
	kind, ok := KindOf(token)
	if !ok {
		return Claims{}, errs.ErrUnauthorized
	}
	switch kind {
	case KindClient:
		return verifyClient(ctx, token)
	case KindMachine:
		return verifyMachine(ctx, token)
	default:
		return verifyAgent(token)
	}
}

func CreateClient(ctx context.Context, ownerID model.ID, name string) (string, model.ClientToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", model.ClientToken{}, fmt.Errorf("%w: a token needs a name", errs.ErrInvalid)
	}
	if ownerID == "" {
		var err error
		if ownerID, err = model.GetDefaultOwner(ctx, model.ReadDB); err != nil {
			return "", model.ClientToken{}, fmt.Errorf("no owner (run solax server init): %w", err)
		}
	}
	token, err := NewToken(PrefixClient)
	if err != nil {
		return "", model.ClientToken{}, err
	}
	ct := model.ClientToken{
		ID:        model.NewID(model.PrefixClient),
		OwnerID:   ownerID,
		Name:      name,
		Hash:      Hash(token),
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
	if err := model.SaveClient(ctx, model.WriteDB, ct); err != nil {
		return "", model.ClientToken{}, err
	}
	return token, ct, nil
}

func RevokeClient(ctx context.Context, id model.ID) error {
	ct, err := model.GetClient(ctx, model.ReadDB, id)
	if err != nil {
		return err
	}
	if ct.Revoked {
		return nil
	}
	ct.Revoked = true
	return model.SaveClient(ctx, model.WriteDB, ct)
}

func ListClients(ctx context.Context, ownerID model.ID) ([]model.ClientToken, error) {
	if ownerID == "" {
		var err error
		if ownerID, err = model.GetDefaultOwner(ctx, model.ReadDB); err != nil {
			return nil, err
		}
	}
	return model.ListClients(ctx, model.ReadDB, ownerID)
}

const sessionTTL = 6 * time.Hour

func IssueToken(ctx context.Context, r model.TokenRequest) (string, error) {
	var expires time.Time
	ttl := r.TTL
	if ttl <= 0 && !r.Super {
		ttl = sessionTTL
	}
	if ttl > 0 {
		expires = time.Now().Add(ttl)
	}
	return signAgent(Claims{
		Kind:      KindAgent,
		Subject:   r.AgentID,
		OwnerID:   r.OwnerID,
		Super:     r.Super,
		Task:      r.Task,
		SessionID: r.SessionID,
		Expires:   expires,
	})
}

type agentClaims struct {
	AgentID   model.ID  `json:"a"`
	OwnerID   model.ID  `json:"o"`
	Super     bool      `json:"s,omitempty"`
	Task      model.ID  `json:"j,omitempty"`
	SessionID model.ID  `json:"e,omitempty"`
	Expires   time.Time `json:"x"`
}

func signAgent(c Claims) (string, error) {
	if len(secret) == 0 {
		return "", errs.ErrUnavailable
	}
	body, err := json.Marshal(agentClaims{
		AgentID: c.Subject, OwnerID: c.OwnerID, Super: c.Super,
		Task: c.Task, SessionID: c.SessionID, Expires: c.Expires,
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return PrefixAgent + payload + "." + mac(payload), nil
}

func mac(payload string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

const lastUsedEvery = time.Minute

func verifyClient(ctx context.Context, token string) (Claims, error) {
	ct, err := model.GetClientByHash(ctx, model.ReadDB, Hash(token))
	if errors.Is(err, errs.ErrNotFound) || (err == nil && ct.Revoked) {
		return Claims{}, errs.ErrUnauthorized
	}
	if err != nil {
		return Claims{}, err
	}
	if now := time.Now().UTC(); now.Sub(ct.LastUsed) > lastUsedEvery {
		ct.LastUsed = now.Truncate(time.Millisecond)
		_ = model.SaveClient(ctx, model.WriteDB, ct)
	}
	return Claims{Kind: KindClient, Subject: ct.ID, OwnerID: ct.OwnerID}, nil
}

func verifyMachine(ctx context.Context, token string) (Claims, error) {
	m, err := model.GetMachineByTokenHash(ctx, model.ReadDB, Hash(token))
	if errors.Is(err, errs.ErrNotFound) {
		return Claims{}, errs.ErrUnauthorized
	}
	if err != nil {
		return Claims{}, err
	}
	switch m.State {
	case model.MachineApproved:
		return Claims{Kind: KindMachine, Subject: m.ID, OwnerID: m.OwnerID}, nil
	case model.MachinePending:
		return Claims{}, fmt.Errorf("%w: pending approval", errs.ErrForbidden)
	default:
		return Claims{}, fmt.Errorf("%w: machine revoked", errs.ErrForbidden)
	}
}

func verifyAgent(token string) (Claims, error) {
	if len(secret) == 0 {
		return Claims{}, errs.ErrUnauthorized
	}
	payload, sig, ok := strings.Cut(strings.TrimPrefix(token, PrefixAgent), ".")
	if !ok || payload == "" || sig == "" {
		return Claims{}, errs.ErrUnauthorized
	}
	if !hmac.Equal([]byte(sig), []byte(mac(payload))) {
		return Claims{}, errs.ErrUnauthorized
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return Claims{}, errs.ErrUnauthorized
	}
	var c agentClaims
	if err := json.Unmarshal(body, &c); err != nil {
		return Claims{}, errs.ErrUnauthorized
	}
	if !c.Expires.IsZero() && time.Now().After(c.Expires) {
		return Claims{}, errs.ErrUnauthorized
	}
	return Claims{
		Kind: KindAgent, Subject: c.AgentID, OwnerID: c.OwnerID, Super: c.Super,
		Task: c.Task, SessionID: c.SessionID, Expires: c.Expires,
	}, nil
}
