package temporal_runtime

import (
	"context"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// SubAgentToolTimeout bounds one call of an agents.SubAgentTool, which may be
// the sub-agent's whole run.
const SubAgentToolTimeout = time.Hour

// subAgentHeartbeatTimeout is how long a sub-agent call's activity may go
// unheard before Temporal takes its worker for dead and fails the call, rather
// than holding it for the rest of SubAgentToolTimeout.
const subAgentHeartbeatTimeout = 30 * time.Second

// subAgentHeartbeatInterval is how often a running sub-agent call's activity
// says it is alive.
const subAgentHeartbeatInterval = 5 * time.Second

// SubAgentActivityOptions are the activity options for every call of an
// agents.SubAgentTool: as long as a run may take, heartbeating so a dead
// worker fails the call promptly, and never retried, since a retry would
// start the sub-agent's work over.
func SubAgentActivityOptions(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: SubAgentToolTimeout,
		HeartbeatTimeout:    subAgentHeartbeatTimeout,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 1},
	})
}

// ModelCallTimeout bounds one model call. A model is not always quick: a
// reasoning model may think for minutes, and the model of a remote agent's
// proxy (agents.RemoteAgentProxy) waits for the remote agent's whole answer.
const ModelCallTimeout = time.Hour

// modelCallHeartbeatTimeout is how long a model call's activity may go
// unheard before Temporal takes its worker for dead and tries the call again,
// rather than waiting out the rest of ModelCallTimeout.
const modelCallHeartbeatTimeout = 30 * time.Second

// ModelCallActivityOptions are ctx's activity options with the time a model
// call is given: as long as ModelCallTimeout, heartbeating so a dead worker is
// noticed promptly. Its retries are ctx's: a model call that failed is tried
// again.
func ModelCallActivityOptions(ctx workflow.Context) workflow.Context {
	options := workflow.GetActivityOptions(ctx)
	options.StartToCloseTimeout = ModelCallTimeout
	options.HeartbeatTimeout = modelCallHeartbeatTimeout
	return workflow.WithActivityOptions(ctx, options)
}

// heartbeatWhileRunning records the activity's heartbeat until the returned
// stop is called. Outside an activity it does nothing.
func heartbeatWhileRunning(ctx context.Context) (stop func()) {
	if !activity.IsActivity(ctx) {
		return func() {}
	}
	activity.RecordHeartbeat(ctx)
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(subAgentHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return func() { close(done) }
}
