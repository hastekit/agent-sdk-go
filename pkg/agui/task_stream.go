package agui

import (
	"net/http"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// serveTaskStream follows one background task's own stream: the progress it
// has published so far, then live until the task ends. It answers 204 when
// the task has nothing to follow.
func serveTaskStream(w http.ResponseWriter, r *http.Request, agent *agents.Agent, threadID, taskID string, o options) {
	if threadID == "" || taskID == "" {
		writeJSONError(w, http.StatusBadRequest, "thread id and task id are required")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	ctx := r.Context()
	broker := agent.StreamBroker()
	streamID := agents.StreamIDForTask(requestNamespace(r), threadID, taskID)

	// Subscribing to a stream nobody writes would wait forever, so a task
	// that is neither running nor retained answers at once.
	active, err := broker.IsActive(ctx, streamID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to check task: "+err.Error())
		return
	}
	if !active {
		retained := false
		if reader, ok := broker.(agents.StreamReplayReader); ok {
			replay, err := reader.Replay(ctx, streamID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "unable to read task replay")
				return
			}
			retained = len(replay) > 0
		}
		if !retained {
			w.Header().Set("X-Stream-Id", streamID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	chunks, err := broker.Subscribe(ctx, streamID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "unable to follow task: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	w.Header().Set("X-Stream-Id", streamID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	enc := NewEncoder(w)
	translator := NewTranslator(threadID, "")
	ticker := time.NewTicker(o.keepalive)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := enc.Comment("keepalive"); err != nil {
				return
			}
		case chunk, ok := <-chunks:
			if !ok {
				return
			}
			if chunk == nil {
				continue
			}
			// No event ids: progress carries its own sequence numbers, which
			// is what a client dedupes a reconnect's replay by.
			for _, event := range translator.Translate(chunk) {
				if err := enc.EncodeWithID(event, ""); err != nil {
					return
				}
			}
		}
	}
}
