package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// A server whose config names no authorization or token URL has them
// discovered as the MCP authorization spec describes, with the MCP Go SDK's
// metadata functions:
//
//  1. A request to the MCP server without credentials. Its 401 may say where
//     the server's protected resource metadata is, and which scopes it wants.
//  2. The protected resource metadata (RFC 9728) names the authorization
//     server, and the resource its grants are bound to (RFC 8707).
//  3. The authorization server's metadata (RFC 8414) gives its endpoints, and
//     where it registers clients (RFC 7591).
//
// A server that follows the 2025-03-26 spec publishes no resource metadata:
// its origin is then the authorization server. One that publishes no metadata
// of its own has its endpoints at /authorize, /token and /register.

// discoveredAuthorization is what discovery found for one MCP server.
type discoveredAuthorization struct {
	meta *oauthex.AuthServerMeta
	// resource is the MCP server as its grants name it.
	resource string
	// scopes are those the server asks for, before the config's own replace
	// them.
	scopes []string
}

// discoverAuthorization finds the authorization server for the MCP server at
// endpoint. Every request goes through client.
func discoverAuthorization(ctx context.Context, client *http.Client, endpoint string) (discoveredAuthorization, error) {
	challenges, err := authChallenges(ctx, client, endpoint)
	if err != nil {
		return discoveredAuthorization{}, err
	}
	resource, err := protectedResource(ctx, client, endpoint, challenges)
	if err != nil {
		return discoveredAuthorization{}, err
	}
	issuer := resource.AuthorizationServers[0]
	meta, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil {
		return discoveredAuthorization{}, fmt.Errorf("reading authorization server metadata: %w", err)
	}
	if meta == nil {
		meta = &oauthex.AuthServerMeta{
			Issuer:                issuer,
			AuthorizationEndpoint: issuer + "/authorize",
			TokenEndpoint:         issuer + "/token",
			RegistrationEndpoint:  issuer + "/register",
		}
	}
	scopes := challengedScopes(challenges)
	if len(scopes) == 0 {
		scopes = resource.ScopesSupported
	}
	return discoveredAuthorization{meta: meta, resource: resource.Resource, scopes: scopes}, nil
}

// authChallenges asks the MCP server, without credentials, how to authorize.
// Only the response's headers are read: the server may answer with a stream.
func authChallenges(ctx context.Context, client *http.Client, endpoint string) ([]oauthex.Challenge, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	_ = response.Body.Close()
	return oauthex.ParseWWWAuthenticate(response.Header.Values("WWW-Authenticate"))
}

// protectedResource reads the MCP server's protected resource metadata, from
// where its challenge says or else the well-known URLs, at its endpoint's path
// and then at its root.
func protectedResource(ctx context.Context, client *http.Client, endpoint string, challenges []oauthex.Challenge) (*oauthex.ProtectedResourceMetadata, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	origin := u.Scheme + "://" + u.Host
	type location struct{ metadata, resource string }
	var locations []location
	if metadata := challengeParam(challenges, "resource_metadata"); metadata != "" {
		locations = append(locations, location{metadata, endpoint})
	}
	locations = append(locations,
		location{origin + "/.well-known/oauth-protected-resource/" + strings.TrimLeft(u.Path, "/"), endpoint},
		location{origin + "/.well-known/oauth-protected-resource", origin},
	)
	for _, at := range locations {
		metadata, err := oauthex.GetProtectedResourceMetadata(ctx, at.metadata, at.resource, client)
		if err != nil || metadata == nil {
			continue
		}
		if len(metadata.AuthorizationServers) == 0 {
			return nil, errors.New("the MCP server's resource metadata names no authorization server")
		}
		return metadata, nil
	}
	return &oauthex.ProtectedResourceMetadata{Resource: endpoint, AuthorizationServers: []string{origin}}, nil
}

// challengedScopes are the scopes a Bearer challenge asks for.
func challengedScopes(challenges []oauthex.Challenge) []string {
	return strings.Fields(challengeParam(challenges, "scope"))
}

// challengeParam is a parameter of the first Bearer challenge that has it.
func challengeParam(challenges []oauthex.Challenge, name string) string {
	for _, challenge := range challenges {
		if strings.EqualFold(challenge.Scheme, "bearer") && challenge.Params[name] != "" {
			return challenge.Params[name]
		}
	}
	return ""
}

// registerClient registers a public client, one with no secret, for
// redirectURL at the authorization server.
func registerClient(ctx context.Context, client *http.Client, meta *oauthex.AuthServerMeta, redirectURL string) (*OAuthClient, error) {
	if meta.RegistrationEndpoint == "" {
		return nil, errors.New("the authorization server registers no clients, and the config names none")
	}
	applicationType := "web"
	if u, err := url.Parse(redirectURL); err == nil && loopbackHost(u.Hostname()) {
		applicationType = "native"
	}
	registered, err := oauthex.RegisterClient(ctx, meta.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirectURL},
		ClientName:              "HasteKit",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
		ApplicationType:         applicationType,
	}, client)
	if err != nil {
		return nil, fmt.Errorf("registering a client: %w", err)
	}
	return &OAuthClient{
		ClientID:     registered.ClientID,
		ClientSecret: registered.ClientSecret,
		AuthStyle:    authStyleOf(registered.TokenEndpointAuthMethod),
	}, nil
}

// preferredAuthStyle is how a client with a secret authenticates to a token
// endpoint that supports methods: in the request body when it can, as OAuth
// 2.1 prefers, else in the header.
func preferredAuthStyle(methods []string) oauth2.AuthStyle {
	for _, method := range []string{"client_secret_post", "client_secret_basic"} {
		if slices.Contains(methods, method) {
			return authStyleOf(method)
		}
	}
	return oauth2.AuthStyleAutoDetect
}

// authStyleOf is the oauth2 style of a token endpoint auth method. A public
// client ("none") sends its ID in the body; RFC 7591 makes
// client_secret_basic the default.
func authStyleOf(method string) oauth2.AuthStyle {
	switch method {
	case "client_secret_post", "none":
		return oauth2.AuthStyleInParams
	default:
		return oauth2.AuthStyleInHeader
	}
}
