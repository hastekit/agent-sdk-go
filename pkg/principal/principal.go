// Package principal names who a run acts for. It is a leaf package, so the
// agent loop, the gateway and an application's stores can all read it.
package principal

import "maps"

// Principal is who a run acts for: the tenant it belongs to and the subject,
// a user or service, that started it. A run carries it as data, and hands it
// to every model call, tool call and run it starts. It is passed as a value,
// never through a context.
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
