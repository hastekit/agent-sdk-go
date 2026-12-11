// Package principal names who a run acts for. It is a leaf package, so the
// agent loop, the gateway and an application's stores can all read it.
package principal

import (
	"context"
	"maps"
)

// Principal is who a run acts for: the tenant it belongs to and the subject,
// a user or service, that started it. A run carries it as data, and hands it
// to every model call, tool call and run it starts.
type Principal struct {
	// Tenant is the account or organisation the run is billed and scoped to.
	Tenant string `json:"tenant,omitempty"`
	// Subject is the user or service within the tenant.
	Subject string `json:"subject,omitempty"`
	// Attributes are the application's own facts about the caller.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// IsZero reports whether p names nobody.
func (p Principal) IsZero() bool {
	return p.Tenant == "" && p.Subject == "" && len(p.Attributes) == 0
}

// Clone returns p with its own Attributes.
func (p Principal) Clone() Principal {
	p.Attributes = maps.Clone(p.Attributes)
	return p
}

type contextKey struct{}

// NewContext returns ctx carrying p. The SDK calls it at the provider call,
// from the run's own Principal; code below that call reads it with FromContext.
func NewContext(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// FromContext returns the principal a model call is made for, and whether
// there is one.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(contextKey{}).(Principal)
	return p, ok && !p.IsZero()
}
