package agui

import (
	"context"
	"net/http"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

type principalContextKey struct{}

// requestPrincipal is who the request acts for, as WithPrincipalResolver named them.
func requestPrincipal(r *http.Request) agents.Principal {
	who, _ := r.Context().Value(principalContextKey{}).(agents.Principal)
	return who
}

// requestNamespace is the request principal's namespace, which
// withNamespace settled.
func requestNamespace(r *http.Request) string {
	return requestPrincipal(r).Namespace
}

// routePrincipal is the request's principal, for the management routes AG-UI
// mounts.
func routePrincipal(r *http.Request) (agents.Principal, error) {
	return requestPrincipal(r), nil
}

// requestScope is what a listing made outside any run is scoped to.
func requestScope(r *http.Request) agents.Scope {
	return agents.Scope{Principal: requestPrincipal(r)}
}

// Each route installs this wrapper after matching, before looking up agents,
// touching persistence, reading attachments or emitting streaming headers.
func (o options) withNamespace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var who agents.Principal
		if o.principalResolver != nil {
			var err error
			if who, err = o.principalResolver(r); err != nil {
				writeJSONError(w, http.StatusForbidden, "unable to resolve principal")
				return
			}
		}
		// A principal with no namespace acts in "default".
		if strings.TrimSpace(who.Namespace) == "" {
			who.Namespace = "default"
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, who)))
	})
}
