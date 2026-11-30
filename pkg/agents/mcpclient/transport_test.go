package mcpclient

import (
	"net/http"
	"net/http/httputil"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// sentHeaderLines are the header lines of what rt sends for req, as an
// HTTP/1.1 client writes them: names in the case they are stored in.
func sentHeaderLines(t *testing.T, rt *mcpRoundTripper, req *http.Request) []string {
	t.Helper()
	var sent *http.Request
	rt.auth = &authStatus{}
	rt.base = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = r
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
	})
	_, err := rt.RoundTrip(req)
	require.NoError(t, err)
	wire, err := httputil.DumpRequestOut(sent, false)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(wire)), "\r\n")
	return lines[1:] // past the request line
}

// Header names are case-insensitive, but some servers compare them exactly, so
// a configured header goes out as its configuration spells it, not in Go's
// canonical form.
func TestConfiguredHeadersGoOutAsNamed(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://mcp.example/messages/", nil)
	require.NoError(t, err)
	req.Header.Set("X-Trace", "from-the-transport")

	lines := sentHeaderLines(t, &mcpRoundTripper{headers: map[string]string{
		"x-account-id": "amg1",
		"X-User-Email": "ada@example.com",
		"x-trace":      "configured",
	}}, req)

	assert.Contains(t, lines, "x-account-id: amg1")
	assert.NotContains(t, lines, "X-Account-Id: amg1")
	assert.Contains(t, lines, "X-User-Email: ada@example.com")
	assert.Contains(t, lines, "x-trace: configured", "a configured header replaces the request's own under any case")
	assert.NotContains(t, lines, "X-Trace: from-the-transport")
	assert.Equal(t, "from-the-transport", req.Header.Get("X-Trace"), "the caller's request is left as it was")
}
