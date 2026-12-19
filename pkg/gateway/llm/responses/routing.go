package responses

// Routing is how a router chose the model for a call. It travels on the
// Response so a durable runtime journals it with the reply.
type Routing struct {
	// Target is the "Provider/model" the call was sent to; empty means the
	// agent's own model.
	Target string `json:"target,omitempty"`
	// Tier is the name the decider gave its choice, if any.
	Tier string `json:"tier,omitempty"`
	// Confidence is the decider's confidence, 0 to 1, when it gave one.
	Confidence float64 `json:"confidence,omitempty"`
	// Reason says why, in a few words.
	Reason string `json:"reason,omitempty"`
	// Pinned is set on calls that kept an earlier call's choice.
	Pinned bool `json:"pinned,omitempty"`
}
