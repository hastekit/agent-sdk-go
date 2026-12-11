package llm

import "errors"

// DeclinedError is a request that a gateway middleware chose not to send, such
// as one an account's budget does not cover. Reply is what to tell the user in
// the model's place. It is never retried or sent to a fallback.
type DeclinedError struct {
	Reply string
}

func (e *DeclinedError) Error() string { return "llm request declined: " + e.Reply }

// AsDeclined reports whether err is, or wraps, a DeclinedError.
func AsDeclined(err error) (*DeclinedError, bool) {
	var declined *DeclinedError
	if errors.As(err, &declined) {
		return declined, true
	}
	return nil, false
}
