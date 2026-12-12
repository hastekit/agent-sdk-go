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

// requestNamespace is the request principal's namespace, "default" when it
// names none.
func requestNamespace(r *http.Request) string {
	if ns := requestPrincipal(r).Namespace; strings.TrimSpace(ns) != "" {
		return ns
	}
	return "default"
}

// routePrincipal is the request's principal with its namespace settled, for
// the management routes AG-UI mounts, which refuse an empty one.
func routePrincipal(r *http.Request) (agents.Principal, error) {
	who := requestPrincipal(r)
	who.Namespace = requestNamespace(r)
	return who, nil
}

// requestScope is the request's principal and namespace: what a listing made
// outside any run is scoped to.
func requestScope(r *http.Request) agents.Scope {
	return agents.Scope{Principal: requestPrincipal(r), Namespace: requestNamespace(r)}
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
		if strings.TrimSpace(who.Namespace) == "" {
			who.Namespace = ""
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, who)))
	})
}
