package agents

import "testing"

func TestRunContextHeaderName(t *testing.T) {
	cases := []struct {
		header string
		want   string
		ok     bool
	}{
		{"X-Tenant", "X_Tenant", true},
		{"x-request-id", "X_Request_Id", true},
		{"Authorization", "", false},
		{"Proxy-Authorization", "", false},
		{"Cookie", "", false},
		{"Content-Type", "", false},
		{"X-Api-Key", "", false},
		{"X-Auth-Token", "", false},
		{"X-Amz-Security-Token", "", false},
		{"X-Client-Secret", "", false},
		{"X-Session-Id", "", false},
		{"X-Forwarded-Authorization", "", false},
		{"X-Functions-Key", "", false},
		{"X-Master-Key", "", false},
		{"X-Jwt", "", false},
		{"X-Bearer", "", false},
		{"X-Passwd", "", false},
		{"X-Goog-Iap-Jwt-Assertion", "", false},
		{"X-Amzn-Oidc-Data", "", false},
		{"X-Amzn-Oidc-Identity", "", false},
		{"X-Ms-Client-Principal", "", false},
		{"X-Forwarded-Client-Cert", "", false},
		{"X-Correlation-Id", "X_Correlation_Id", true},
		{"X-Forwarded-For", "X_Forwarded_For", true},
	}
	for _, c := range cases {
		got, ok := RunContextHeaderName(c.header)
		if ok != c.ok || got != c.want {
			t.Errorf("RunContextHeaderName(%q) = %q, %v; want %q, %v", c.header, got, ok, c.want, c.ok)
		}
	}
}
