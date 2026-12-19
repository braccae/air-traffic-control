package websocket

import "context"

// AccessControl gates individual websocket actions for the connected client.
// The auth middleware attaches the authenticated principal to the request
// context; the /ws handler forwards it here. A nil AccessControl preserves the
// historical behaviour (used by tests and by deployments without auth).
type AccessControl interface {
	// Can reports whether an action is permitted.
	Can(action string) bool
}

// ActionTerminal is the PTY action name, kept in sync with the auth policy.
const ActionTerminal = "terminal"

type accessControlKey struct{}

// WithAccessControl attaches ac to ctx.
func WithAccessControl(ctx context.Context, ac AccessControl) context.Context {
	return context.WithValue(ctx, accessControlKey{}, ac)
}

// AccessControlFrom returns the access control attached to ctx, if any.
func AccessControlFrom(ctx context.Context) AccessControl {
	ac, _ := ctx.Value(accessControlKey{}).(AccessControl)
	return ac
}
