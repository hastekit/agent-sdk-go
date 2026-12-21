package routines

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

var (
	ada   = agents.Principal{ID: "ada@acme.io", Namespace: "tenant", Attributes: map[string]string{"tenant": "acme"}}
	grace = agents.Principal{ID: "grace@acme.io", Namespace: "tenant", Attributes: map[string]string{"tenant": "acme"}}
)

// A routine made by a tool acts for the run that made it; one the model tries
// to give a principal is refused, and redefining it moves it to whoever did.
func TestRoutineToolsRecordWhoDefinedIt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "routines.jsonl")
	store, err := OpenJSONLStore(path)
	require.NoError(t, err)
	svc := NewService(store, &fakeExecutor{})
	factory := Tools(svc)

	body, _ := json.Marshal(definition())
	call := &agents.ToolCall{Principal: ada, FunctionCallMessage: &responses.FunctionCallMessage{Arguments: fmt.Sprintf(`{"routine":%s}`, body)}}
	created, err := factory.CreateRoutineTool().Execute(ctx, call)
	require.NoError(t, err)
	require.NotContains(t, *created.FunctionCallOutputMessage.Output.OfString, "ada@acme.io", "the model is not shown the principal")
	listed, err := svc.List(ctx, principal.Principal{Namespace: "tenant"})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, ada, listed[0].Principal)

	spoofed := `{"routine":{"name":"x","agent":"assistant","instruction":"y","schedule":{"cron":"0 9 * * *"},"principal":{"user":"root"}}}`
	call.Arguments = spoofed
	_, err = factory.CreateRoutineTool().Execute(ctx, call)
	require.Error(t, err, "the model cannot name who a routine acts for")

	call.Principal = grace
	call.Arguments = fmt.Sprintf(`{"id":%q,"routine":%s}`, listed[0].ID, body)
	updated, err := factory.UpdateRoutineTool().Execute(ctx, call)
	require.NoError(t, err)
	require.NotContains(t, *updated.FunctionCallOutputMessage.Output.OfString, `"principal"`)
	call.Arguments = "{}"
	all, err := factory.ListRoutinesTool().Execute(ctx, call)
	require.NoError(t, err)
	require.NotContains(t, *all.FunctionCallOutputMessage.Output.OfString, `"principal"`)

	// The principal is saved with the routine, not held in memory.
	require.NoError(t, store.Close())
	reopened, err := OpenJSONLStore(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := reopened.Get(ctx, principal.Principal{Namespace: "tenant"}, listed[0].ID)
	require.NoError(t, err)
	require.Equal(t, grace, got.Principal)
}

// Routes record the requester's principal, without showing it back; one that
// cannot be resolved is refused before anything is saved.
func TestRoutineRoutesRecordTheRequestersPrincipal(t *testing.T) {
	svc := NewService(testStore(t), &fakeExecutor{})
	handler := NewHTTPHandler(svc, HTTPConfig{
		PrincipalResolver: func(r *http.Request) (agents.Principal, error) {
			if r.Header.Get("X-User") == "" {
				return agents.Principal{}, errors.New("no session")
			}
			return agents.Principal{ID: r.Header.Get("X-User"), Namespace: "tenant", Attributes: map[string]string{"tenant": "acme"}}, nil
		},
	})
	send := func(method, path, user string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(definition())
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if user != "" {
			req.Header.Set("X-User", user)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	require.Equal(t, http.StatusForbidden, send("POST", "/routines", "").Code)
	created := send("POST", "/routines", "ada@acme.io")
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	require.NotContains(t, created.Body.String(), `"principal"`)
	var r Routine
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &r))
	stored, err := svc.Get(context.Background(), principal.Principal{Namespace: "tenant"}, r.ID)
	require.NoError(t, err)
	require.Equal(t, ada, stored.Principal)

	for _, path := range []string{"/routines", "/routines/" + r.ID} {
		w := send("GET", path, "ada@acme.io")
		require.Equal(t, http.StatusOK, w.Code, path)
		require.NotContains(t, w.Body.String(), `"principal"`, path)
	}
	updated := send("PUT", "/routines/"+r.ID, "grace@acme.io")
	require.Equal(t, http.StatusOK, updated.Code)
	require.NotContains(t, updated.Body.String(), `"principal"`)
	got, err := svc.Get(context.Background(), principal.Principal{Namespace: "tenant"}, r.ID)
	require.NoError(t, err)
	require.Equal(t, grace, got.Principal)
}

// An occurrence acts for the routine's recorded principal; a resolver sees it
// and has the last word.
func TestAgentExecutorActsForTheRecordedPrincipal(t *testing.T) {
	var input *agents.AgentInput
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", StreamBroker: streambroker.NewMemoryStreamBroker(), Runtime: runtimeFunc(func(_ context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
		input = in
		return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
	})})
	r := Routine{Definition: definition(), ID: "routine", Principal: ada}

	ex := &AgentExecutor{Registry: static(agent)}
	require.NoError(t, ex.Execute(context.Background(), r, Run{ID: "occurrence", AgentRunID: "attempt"}))
	require.Equal(t, ada, input.Principal)
	input.Principal.ID = "changed"
	require.Equal(t, "ada@acme.io", r.Principal.ID, "the run gets its own copy")

	var seen agents.Principal
	ex.PrincipalResolver = func(_ context.Context, r Routine) (agents.Principal, error) {
		seen = r.Principal
		return agents.Principal{ID: r.Principal.ID, Attributes: map[string]string{"tenant": "acme", "role": "member"}}, nil
	}
	require.NoError(t, ex.Execute(context.Background(), r, Run{ID: "occurrence-2", AgentRunID: "attempt-2"}))
	require.Equal(t, ada, seen)
	require.Equal(t, "member", input.Principal.Attributes["role"])

	// A principal in another namespace cannot run a routine kept in this one.
	ex.PrincipalResolver = func(context.Context, Routine) (agents.Principal, error) {
		return agents.Principal{ID: "ada@acme.io", Namespace: "elsewhere"}, nil
	}
	require.Error(t, ex.Execute(context.Background(), r, Run{ID: "occurrence-3", AgentRunID: "attempt-3"}))
}
