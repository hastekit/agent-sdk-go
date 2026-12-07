package agents

// ToolAnnotations carries the behavioural hints a tool advertises about
// itself. The standard fields mirror MCP's tool annotations so hints coming off an MCP
// server and hints declared on a locally defined function tool are the same
// thing, and a single permission policy can read both.
//
// Every hint is a pointer so "nothing was said" stays distinguishable from
// "false was said": a policy usually wants to treat silence conservatively
// rather than as a promise. The Is* helpers already apply the MCP defaults
// (read-only false, destructive true, idempotent false, open-world true), so
// prefer them over reading the fields directly.
//
// Hints are self-reported. They describe intent, not enforcement — never let a
// hint from an untrusted server widen what a tool is allowed to do.
type ToolAnnotations struct {
	// ParallelHint is an SDK scheduling override, separate from the MCP hints.
	// True allows calls to overlap even when they are not read-only (for
	// example, independent sub-agent work). False requires exclusive execution.
	// Unset uses the read-only/destructive hints. It does not change permissions
	// or provide thread, state, or resource isolation.
	ParallelHint *bool `json:"parallelHint,omitempty"`

	// Title is a human-readable name for the tool, for UI use.
	Title string `json:"title,omitempty"`

	// ReadOnlyHint: the tool does not modify its environment. Default false.
	ReadOnlyHint *bool `json:"readOnlyHint,omitempty"`

	// DestructiveHint: the tool may perform destructive updates, as opposed to
	// only additive ones. Meaningful only when the tool is not read-only.
	// Default true.
	DestructiveHint *bool `json:"destructiveHint,omitempty"`

	// IdempotentHint: repeating the call with the same arguments has no
	// additional effect. Meaningful only when the tool is not read-only.
	// Default false.
	IdempotentHint *bool `json:"idempotentHint,omitempty"`

	// OpenWorldHint: the tool interacts with an open world of external
	// entities (a web search does; a memory lookup does not). Default true.
	OpenWorldHint *bool `json:"openWorldHint,omitempty"`
}

// AllowsParallelExecution applies the SDK override, falling back to concurrent
// reads. Explicitly destructive or unannotated tools are exclusive by default.
func (a *ToolAnnotations) AllowsParallelExecution() bool {
	if a != nil && a.ParallelHint != nil {
		return *a.ParallelHint
	}
	return a.IsReadOnly() && (a.DestructiveHint == nil || !*a.DestructiveHint)
}

// IsReadOnly reports whether the tool promised not to modify anything.
// Silence is not a promise: an unset hint reads as false.
func (a *ToolAnnotations) IsReadOnly() bool {
	if a == nil || a.ReadOnlyHint == nil {
		return false
	}
	return *a.ReadOnlyHint
}

// IsDestructive reports whether the tool may destroy or overwrite state.
// A read-only tool is never destructive; otherwise an unset hint reads as
// destructive, which is the MCP default and the safe assumption for a
// permission check.
func (a *ToolAnnotations) IsDestructive() bool {
	if a.IsReadOnly() {
		return false
	}
	if a == nil || a.DestructiveHint == nil {
		return true
	}
	return *a.DestructiveHint
}

// IsDeclaredDestructive reports whether the tool actually said it may destroy
// or overwrite state, as opposed to IsDestructive's "assume the worst when
// nothing was said".
//
// This is usually the one a middleware gating tool calls wants: an unannotated tool
// has made no claim, and gating on the absence of a claim would put every tool
// written before annotations behind a prompt.
func (a *ToolAnnotations) IsDeclaredDestructive() bool {
	if a == nil || a.DestructiveHint == nil {
		return false
	}
	return *a.DestructiveHint && !a.IsReadOnly()
}

// IsIdempotent reports whether repeating the call is harmless. Read-only tools
// are idempotent by definition; otherwise an unset hint reads as false.
func (a *ToolAnnotations) IsIdempotent() bool {
	if a.IsReadOnly() {
		return true
	}
	if a == nil || a.IdempotentHint == nil {
		return false
	}
	return *a.IdempotentHint
}

// IsOpenWorld reports whether the tool reaches outside a closed, known set of
// entities. An unset hint reads as open, the MCP default.
func (a *ToolAnnotations) IsOpenWorld() bool {
	if a == nil || a.OpenWorldHint == nil {
		return true
	}
	return *a.OpenWorldHint
}
