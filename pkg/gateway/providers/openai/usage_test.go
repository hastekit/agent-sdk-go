package openai

import (
	"net/http"
	"net/http/httptest"
	"testing"

	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// Usage reports the prompt tokens written to the cache as
// input_tokens_details.cache_write_tokens, broken down by TTL in
// cache_write_tokens_details; the client keeps both, whole and streamed.
func TestResponsesKeepCacheWriteTokens(t *testing.T) {
	const usage = `{"input_tokens":10000,"input_tokens_details":{"cached_tokens":6000,"cache_write_tokens":3500,"cache_write_tokens_details":{"ttl_30m_tokens":500,"ttl_12h_tokens":3000}},"output_tokens":200,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":10200}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"claude","output":[],"usage":` + usage + `}`))
	}))
	t.Cleanup(server.Close)
	client := NewClient(&ClientOptions{BaseURL: server.URL, ApiKey: "k"})

	resp, err := client.NewResponses(t.Context(), &responses2.Request{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	checkCacheWrites(t, resp.Usage)

	streamed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"model\":\"claude\",\"output\":[],\"usage\":" + usage + "}}\n\n"))
	}))
	t.Cleanup(streamed.Close)
	chunks, err := NewClient(&ClientOptions{BaseURL: streamed.URL, ApiKey: "k"}).NewStreamingResponses(t.Context(), &responses2.Request{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	var completed *responses2.Usage
	for chunk := range chunks {
		if chunk != nil && chunk.OfResponseCompleted != nil {
			u := chunk.OfResponseCompleted.Response.Usage
			completed = &u
		}
	}
	checkCacheWrites(t, completed)
}

func checkCacheWrites(t *testing.T, u *responses2.Usage) {
	t.Helper()
	if u == nil {
		t.Fatal("no usage")
	}
	if u.InputTokens != 10000 || u.InputTokensDetails.CachedTokens != 6000 || u.InputTokensDetails.CacheWriteTokens != 3500 {
		t.Errorf("usage = %+v, want 10000 input with 6000 cached and 3500 written", *u)
	}
	if want := (responses2.CacheWriteTokensDetails{TTL30mTokens: 500, TTL12hTokens: 3000}); u.InputTokensDetails.CacheWriteTokensDetails != want {
		t.Errorf("cache writes by TTL = %+v, want %+v", u.InputTokensDetails.CacheWriteTokensDetails, want)
	}
}
