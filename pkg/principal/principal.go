// Package principal names who a run acts for. It is a leaf package, so the
// agent loop, the gateway and an application's stores can all read it.
package principal

import "maps"

// Principal is who a run acts for. A run carries it as data, and hands it to
// every model call, tool call and run it starts. It is passed as a value,
// never through a context, and is saved and traced with the run, so it holds
// no secrets.
type Principal struct {
	// ID names who it is: a user or a service. A turn they send is recorded
	// as sent by it.
	ID string `json:"id,omitempty"`
	// Namespace partitions what their runs store and read: threads,
	// attachments, connectors and their grants, skills, routines, agent
	// configs. It is the only place a run's namespace is kept, and every
	// store and handler that partitions by it takes the whole Principal.
	//
	// The SDK assumes one namespace holds one user's data: whoever is
	// resolved into a namespace may read and change all of it. An
	// application that lets several people share a namespace authorizes them
	// within it itself.
	Namespace string `json:"namespace,omitempty"`
	// Attributes are the application's own facts about the caller, such as
	// the account it belongs to. The SDK reads none of them.
	Attributes map[string]string `json:"attributes,omitempty"`
}

// IsZero reports whether p names nobody.
func (p Principal) IsZero() bool { return p.ID == "" && p.Namespace == "" && len(p.Attributes) == 0 }

// Clone returns p with its own Attributes.
func (p Principal) Clone() Principal {
	p.Attributes = maps.Clone(p.Attributes)
	return p
}
