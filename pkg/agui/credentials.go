package agui

import (
	"net/http"
	"net/url"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
)

// mountMCPCredentials shares the chat namespace with the connector listing and OAuth routes.
func (o options) mountMCPCredentials(mux *http.ServeMux) {
	if !o.mcpRoutes() {
		notEnabled(mux, "/mcp", "connectors are not enabled")
		return
	}

	// Install trusted identity last so handler options cannot override chat ownership.
	options := append([]mcpclient.HandlerOption(nil), o.mcpOptions...)
	options = append(options, mcpclient.WithNamespaceResolver(func(r *http.Request) (string, error) {
		return requestNamespace(r), nil
	}), mcpclient.WithPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
		return requestPrincipal(r), nil
	}))
	handler := o.withNamespace(http.StripPrefix("/mcp", mcpclient.NewHandler(o.mcpClient, options...)))
	mux.Handle("GET /mcp", withTrailingSlash(handler))
	mux.Handle("GET /mcp/{$}", handler)
	mux.Handle("GET /mcp/{server}/connect", handler)
	mux.Handle("GET /mcp/{server}/callback", handler)
	mux.Handle("POST /mcp/{server}/callback", handler)
}

// notEnabled answers a feature's routes with 501 and why, in the error shape
// the client shows, so a client can tell an unconfigured feature from a typo.
func notEnabled(mux *http.ServeMux, route, message string) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotImplemented, message)
	})
	mux.Handle(route, refuse)
	mux.Handle(route+"/", refuse)
}

// withTrailingSlash serves a collection root requested without its trailing
// slash as if the slash were there. Stripping "/mcp" from a bare "/mcp" leaves
// an empty path, which the inner ServeMux would answer with a redirect that
// loses every prefix stripped before it.
func withTrailingSlash(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := new(http.Request)
		*r2 = *r
		r2.URL = new(url.URL)
		*r2.URL = *r.URL
		r2.URL.Path += "/"
		if r2.URL.RawPath != "" {
			r2.URL.RawPath += "/"
		}
		h.ServeHTTP(w, r2)
	})
}
