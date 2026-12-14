package agents

import "time"

// SetRemoteAgentUnreachableFor shortens how long a wait keeps asking a remote
// agent that does not answer, and returns what puts it back.
func SetRemoteAgentUnreachableFor(d time.Duration) (restore func()) {
	old := remoteAgentUnreachableFor
	remoteAgentUnreachableFor = d
	return func() { remoteAgentUnreachableFor = old }
}
