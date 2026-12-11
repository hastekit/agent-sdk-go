package agui

import (
	"context"
	"net/http"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

type namespaceContextKey struct{}

type principalContextKey struct{}

// requestPrincipal is who the request acts for, as WithPrincipalResolver named them.
func requestPrincipal(r *http.Request) agents.Principal {
	who, _ := r.Context().Value(principalContextKey{}).(agents.Principal)
	return who
}

// requestScope is the request's principal and namespace: what a listing made
// outside any run is scoped to.
func requestScope(r *http.Request) agents.Scope {
	return agents.Scope{Principal: requestPrincipal(r), Namespace: requestNamespace(r)}
}

func requestNamespace(r *http.Request) string {
	if ns, ok := r.Context().Value(namespaceContextKey{}).(string); ok {
		return ns
	}
	return "default"
}

// Each route installs this wrapper after matching, before looking up agents,
// touching persistence, reading attachments or emitting streaming headers.
func (o options) withNamespace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ns := "default"
		if o.namespaceResolver != nil {
			resolved, err := o.namespaceResolver(r)
			if err != nil {
				writeJSONError(w, http.StatusForbidden, "unable to resolve namespace")
				return
			}
			if strings.TrimSpace(resolved) != "" {
				ns = resolved
			}
		}
		ctx := context.WithValue(r.Context(), namespaceContextKey{}, ns)
		if o.principalResolver != nil {
			who, err := o.principalResolver(r)
			if err != nil {
				writeJSONError(w, http.StatusForbidden, "unable to resolve principal")
				return
			}
			ctx = context.WithValue(ctx, principalContextKey{}, who)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
