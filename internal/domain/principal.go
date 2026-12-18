package domain

import "context"

// Principal contains only the auditable identity of an authenticated API
// credential. Agent indicates a key registered for an agent. Neither kind of
// credential establishes which individual was at the keyboard.
type Principal struct {
	KeyID  string `json:"key_id"`
	TeamID string `json:"team_id"`
	Admin  bool   `json:"admin"`
	Agent  bool   `json:"agent"`
}

type principalKey struct{}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// Caller is absent for trusted in-process operations and auth-disabled servers.
func Caller(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

func (p Principal) Actor() string { return "api-key/" + p.KeyID }

func (p Principal) ActorType() string {
	if p.Agent {
		return "agent"
	}
	return "api_key"
}

// RequireOwner is for statements only the consumer itself can make.
// An administrator can explicitly override a release, never grant another
// team's consent.
func RequireOwner(ctx context.Context, ownerID string) error {
	if p, ok := Caller(ctx); ok && (ownerID == "" || p.TeamID != ownerID) {
		return &AppError{Err: ErrForbidden, Code: "CONSUMER_OWNER_REQUIRED", Message: "Only a key for the current consumer team can make this decision."}
	}
	return nil
}

// RequireManager allows the current team or an administrator. An unowned
// resource can only be managed by an administrator.
func RequireManager(ctx context.Context, ownerID string) error {
	if p, ok := Caller(ctx); ok && !p.Admin && (ownerID == "" || p.TeamID != ownerID) {
		return &AppError{Err: ErrForbidden, Code: "OWNER_REQUIRED", Message: "A key for the current owner or an administrator is required."}
	}
	return nil
}
