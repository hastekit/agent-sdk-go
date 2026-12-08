package agents

import (
	"net/http"
	"strings"
)

// credentialHeaderMarkers name the parts of an X-* header that mark it as a
// credential or a signed identity assertion. Such headers are kept out of
// RunContext like Authorization. The list errs wide: "key" also drops headers
// such as X-Idempotency-Key, and "oidc", "jwt", "assertion" and "principal"
// catch the identity headers load balancers add (GCP IAP, AWS ALB, Azure App
// Service).
var credentialHeaderMarkers = []string{
	"auth", "token", "secret", "pass", "key", "cookie", "credential", "session",
	"signature", "jwt", "bearer", "assertion", "oidc", "principal", "cert", "saml",
}

// RunContextHeaderName reports whether an inbound request header may be copied
// into RunContext["Header"], and the key it is stored under (dashes become
// underscores, so templates can say {{Header.X_Tenant}}).
//
// Only X-* headers are forwarded. Authorization, cookies and any X-* header
// whose name looks like a credential are refused: RunContext is persisted in
// history rows and durable workflow inputs, and can be templated into
// downstream MCP headers, so the caller's own credentials must never reach it.
//
// This means an MCP header template such as {{Header.Authorization}} no
// longer receives the caller's token. To give a connector a per-user token,
// authenticate the request in the host's namespace resolver and supply the
// token from an mcpclient.CredentialProvider keyed by that namespace; it is
// resolved inside the activity, so it is never persisted or journaled.
func RunContextHeaderName(name string) (string, bool) {
	key := http.CanonicalHeaderKey(name)
	if !strings.HasPrefix(key, "X-") {
		return "", false
	}
	lower := strings.ToLower(key)
	for _, marker := range credentialHeaderMarkers {
		if strings.Contains(lower, marker) {
			return "", false
		}
	}
	return strings.ReplaceAll(key, "-", "_"), true
}
