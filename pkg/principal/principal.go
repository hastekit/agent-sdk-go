// Package principal names who a run acts for. It is a leaf package, so the
// agent loop, the gateway and an application's stores can all read it.
package principal

import "maps"

// Principal is who a run acts for, as the application's own named facts:
// {"tenant": "acme", "user": "ada@acme.io"}. The SDK reads no key itself. A
// run carries it as data and hands it to every model call, tool call and run
// it starts. It is saved and traced with the run, so it holds no secrets.
type Principal map[string]string

// IsZero reports whether p names nobody.
func (p Principal) IsZero() bool { return len(p) == 0 }

// Clone returns a copy of p that shares nothing with it.
func (p Principal) Clone() Principal { return maps.Clone(p) }
