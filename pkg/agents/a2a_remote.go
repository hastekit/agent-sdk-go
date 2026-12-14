package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

// RemoteAgentOptions describe an agent that runs somewhere else and is reached
// over the A2A protocol.
type RemoteAgentOptions struct {
	// Name names the remote agent in traces, logs, progress updates and run
	// state. Two remote agents given to one agent need different names.
	Name string

	// URL is where the agent's card is: the agent's base URL, which serves the
	// card at /.well-known/agent-card.json, or the card's own URL. The card
	// names the endpoint, the transport and the protocol version to call with:
	// A2A 1.0 or 0.3, over JSON-RPC or HTTP+JSON. It is read on the first call
	// and kept. Give URL or Endpoint.
	URL string

	// Endpoint is the agent's A2A 1.0 JSON-RPC endpoint, called without
	// reading a card.
	Endpoint string

	// HTTPClient makes the requests. Nil is a client that follows no
	// redirects, so the message and what Headers adds go to the host named
	// here and no other; a client given here follows none either, unless it
	// has a CheckRedirect of its own, which then decides. It should not have
	// a Timeout: that would cut a streamed answer short. Timeout bounds a
	// call instead.
	HTTPClient *http.Client

	// Headers returns headers to send with one call's requests, the request
	// for the agent's card included when the call is the first: the
	// credential the remote agent expects, and whatever of the caller's
	// identity it should learn. Nothing of a run reaches the remote agent
	// except the model's message and what Headers returns. An error fails the
	// call before anything is sent.
	//
	// call.Principal is who the run acts for, and call.Namespace its
	// host-resolved namespace. call.ForwardedProps is what the run's caller
	// supplied, so it identifies nobody.
	Headers func(ctx context.Context, call *ToolCall) (map[string]string, error)

	// Timeout bounds one call, the remote agent's work included. Zero is
	// DefaultRemoteAgentTimeout. A call that runs out of time cancels the
	// remote task it started, when it knows which that is: a streamed call
	// does once the remote agent has announced the task, while a call
	// answered in one response learns its task only from that response.
	Timeout time.Duration

	// TaskTimeout bounds the remote agent's work on a task that a
	// NewAsyncRemoteAgentTool call left it to finish in the background. Zero
	// is DefaultRemoteAgentTaskTimeout. A task that runs out of it is
	// cancelled, and the model is told so.
	TaskTimeout time.Duration

	// TrustCardEndpoint lets the card send calls to another origin than
	// URL's. By default only endpoints at URL's scheme, host and port are
	// used, since the remote side writes the card and every call carries what
	// Headers adds.
	TrustCardEndpoint bool

	// MaxAnswerBytes bounds the answer handed to the model; the rest is cut
	// with a note saying so. Zero is DefaultRemoteAgentMaxAnswerBytes.
	MaxAnswerBytes int

	// ClientOptions are added to the A2A client's: a gRPC transport, call
	// interceptors, accepted output modes.
	ClientOptions []a2aclient.FactoryOption
}

const (
	// DefaultRemoteAgentTimeout bounds a call to a remote agent that sets no
	// Timeout.
	DefaultRemoteAgentTimeout = 5 * time.Minute

	// DefaultRemoteAgentTaskTimeout bounds a task a remote agent works on in
	// the background when TaskTimeout is unset.
	DefaultRemoteAgentTaskTimeout = time.Hour

	// DefaultRemoteAgentMaxAnswerBytes bounds a remote agent's answer when
	// MaxAnswerBytes is unset.
	DefaultRemoteAgentMaxAnswerBytes = 64 << 10

	// remoteAgentCardTimeout bounds reading a remote agent's card.
	remoteAgentCardTimeout = 20 * time.Second

	// remoteAgentCancelTimeout bounds telling a remote agent to stop a task
	// nobody is waiting for any more.
	remoteAgentCancelTimeout = 5 * time.Second

	// remoteAgentMaxResponseBytes bounds one HTTP response from a remote
	// agent: its card, an answer, or the whole of a streamed answer.
	remoteAgentMaxResponseBytes = 16 << 20

	// remoteAgentIDLimit bounds a task or context ID a remote agent answers
	// with: the run keeps them in its state.
	remoteAgentIDLimit = 256

	// remoteAgentErrorLimit bounds what of a failure is logged and traced:
	// the remote agent may have written it.
	remoteAgentErrorLimit = 2 << 10
)

// RemoteAgent is an agent reached over A2A. Give it to an agent as a tool with
// NewRemoteAgentTool, or NewAsyncRemoteAgentTool. It is safe for concurrent use, and is meant to be made
// once and kept: it holds the agent's card and connections.
type RemoteAgent struct {
	opts   RemoteAgentOptions
	origin string // of the configured URL or Endpoint
	host   string // its host name, for traces
	http   *http.Client

	mu        sync.Mutex
	client    *a2aclient.Client
	card      *a2a.AgentCard
	streaming bool
}

// NewRemoteAgent checks the options and returns the remote agent. Nothing is
// sent until the first call, so a remote agent that is down does not keep its
// caller from starting.
func NewRemoteAgent(opts RemoteAgentOptions) (*RemoteAgent, error) {
	opts.Name = strings.TrimSpace(opts.Name)
	if opts.Name == "" {
		return nil, errors.New("remote agent: Name is required")
	}
	switch {
	case opts.URL != "" && opts.Endpoint != "":
		return nil, fmt.Errorf("remote agent %s: give URL or Endpoint, not both", opts.Name)
	case opts.URL == "" && opts.Endpoint == "":
		return nil, fmt.Errorf("remote agent %s: URL or Endpoint is required", opts.Name)
	}
	origin := urlOrigin(opts.URL + opts.Endpoint)
	if origin == "" {
		return nil, fmt.Errorf("remote agent %s: URL and Endpoint must be absolute http(s) URLs", opts.Name)
	}
	if opts.Timeout < 0 || opts.TaskTimeout < 0 || opts.MaxAnswerBytes < 0 {
		return nil, fmt.Errorf("remote agent %s: Timeout, TaskTimeout and MaxAnswerBytes must not be negative", opts.Name)
	}
	if opts.Timeout == 0 {
		opts.Timeout = DefaultRemoteAgentTimeout
	}
	if opts.TaskTimeout == 0 {
		opts.TaskTimeout = DefaultRemoteAgentTaskTimeout
	}
	if opts.MaxAnswerBytes == 0 {
		opts.MaxAnswerBytes = DefaultRemoteAgentMaxAnswerBytes
	}

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if opts.HTTPClient != nil {
		copied := *opts.HTTPClient
		if copied.CheckRedirect == nil {
			copied.CheckRedirect = client.CheckRedirect
		}
		client = &copied
	}
	client.Transport = boundedResponses{base: client.Transport}
	host := origin
	if u, err := url.Parse(origin); err == nil {
		host = u.Hostname()
	}
	return &RemoteAgent{opts: opts, origin: origin, host: host, http: client}, nil
}

// Name is the remote agent's name, as its options give it.
func (r *RemoteAgent) Name() string { return r.opts.Name }

// Card is the remote agent's card, read from its URL if no call has read it
// yet. It is nil for an agent reached by Endpoint, which has none. The remote
// side writes the card: treat its text as you would any text from outside.
func (r *RemoteAgent) Card(ctx context.Context) (*a2a.AgentCard, error) {
	if _, err := r.connect(ctx, nil); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.card, nil
}

// Close releases the remote agent's connections. Calls after it connect
// afresh.
func (r *RemoteAgent) Close() {
	r.mu.Lock()
	client := r.client
	r.client, r.card = nil, nil
	r.mu.Unlock()
	if client != nil {
		_ = client.Destroy()
	}
	r.http.CloseIdleConnections()
}

// remoteAgentConn is a remote agent's client and what its card said of it.
type remoteAgentConn struct {
	client *a2aclient.Client
	// streaming says the agent offers its answer as a stream of events.
	streaming bool
}

// connect returns the agent's client, making it first if there is none: from
// the agent's card, read with headers, or for the endpoint as configured.
//
// The card is read outside the lock, so nobody waits on another call's
// request: calls that find no client at the same time each read the card, and
// the first to finish supplies the client they all use.
func (r *RemoteAgent) connect(ctx context.Context, headers map[string]string) (remoteAgentConn, error) {
	r.mu.Lock()
	if r.client != nil {
		conn := remoteAgentConn{client: r.client, streaming: r.streaming}
		r.mu.Unlock()
		return conn, nil
	}
	r.mu.Unlock()

	client, card, err := r.dial(ctx, headers)
	if err != nil {
		return remoteAgentConn{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client != nil {
		_ = client.Destroy()
		return remoteAgentConn{client: r.client, streaming: r.streaming}, nil
	}
	r.client, r.card, r.streaming = client, card, card != nil && card.Capabilities.Streaming
	return remoteAgentConn{client: client, streaming: r.streaming}, nil
}

// dial makes a client for the agent, and returns the card it was made from,
// if any.
func (r *RemoteAgent) dial(ctx context.Context, headers map[string]string) (*a2aclient.Client, *a2a.AgentCard, error) {
	options := []a2aclient.FactoryOption{
		a2aclient.WithJSONRPCTransport(r.http),
		a2aclient.WithRESTTransport(r.http),
		// Agents that still speak A2A 0.3.
		a2av0.WithJSONRPCTransport(a2av0.JSONRPCTransportConfig{Client: r.http}),
		a2av0.WithRESTTransport(a2av0.RESTTransportConfig{Client: r.http}),
	}
	options = append(options, r.opts.ClientOptions...)

	if r.opts.Endpoint != "" {
		endpoint := a2a.NewAgentInterface(r.opts.Endpoint, a2a.TransportProtocolJSONRPC)
		client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{endpoint}, options...)
		return client, nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, remoteAgentCardTimeout)
	defer cancel()
	resolver := &agentcard.Resolver{Client: r.http, CardParser: parseRemoteAgentCard}
	var resolveOptions []agentcard.ResolveOption
	for name, value := range headers {
		resolveOptions = append(resolveOptions, agentcard.WithRequestHeader(name, value))
	}
	if !remoteAgentCardURL(r.opts.URL) {
		resolveOptions = append(resolveOptions, agentcard.WithPath(a2asrv.WellKnownAgentCardPath))
	}
	card, err := resolver.Resolve(ctx, r.opts.URL, resolveOptions...)
	if err != nil {
		return nil, nil, fmt.Errorf("agent card: %w", err)
	}
	// The remote side wrote the card: it is checked before the client reads
	// it. Only an endpoint at the configured origin is sent a call's headers,
	// unless the host trusts the card to say otherwise.
	if card == nil {
		card = &a2a.AgentCard{}
	}
	usable := *card
	usable.SupportedInterfaces = nil
	named := 0
	for _, endpoint := range card.SupportedInterfaces {
		if endpoint == nil {
			continue
		}
		named++
		if r.opts.TrustCardEndpoint || urlOrigin(endpoint.URL) == r.origin {
			usable.SupportedInterfaces = append(usable.SupportedInterfaces, endpoint)
		}
	}
	switch {
	case named == 0:
		// Anything that answers with a JSON object parses as a card.
		return nil, nil, errors.New("agent card: names no endpoint; is URL the agent's base URL or its card's?")
	case len(usable.SupportedInterfaces) == 0:
		return nil, nil, fmt.Errorf("agent card: no endpoint at %s, where the card is; set TrustCardEndpoint to call the endpoints it names", r.origin)
	}
	client, err := a2aclient.NewFromCard(ctx, &usable, options...)
	if err != nil {
		return nil, nil, fmt.Errorf("agent card: %w", err)
	}
	return client, card, nil
}

// parseRemoteAgentCard reads a card of A2A 1.0 or 0.3. A 0.3 card names its
// endpoint by a url, called over JSON-RPC unless the card prefers another
// transport; the parser for such cards leaves out an endpoint whose transport
// goes unsaid, and it is put back here.
func parseRemoteAgentCard(data []byte) (*a2a.AgentCard, error) {
	card, err := a2av0.NewAgentCardParser()(data)
	if err != nil || card == nil || len(card.SupportedInterfaces) > 0 {
		return card, err
	}
	var legacy struct {
		URL             string `json:"url"`
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(data, &legacy) != nil || legacy.URL == "" {
		return card, nil
	}
	version := a2a.ProtocolVersion(legacy.ProtocolVersion)
	if version == "" {
		version = a2av0.Version
	}
	card.SupportedInterfaces = []*a2a.AgentInterface{{
		URL:             legacy.URL,
		ProtocolBinding: a2a.TransportProtocolJSONRPC,
		ProtocolVersion: version,
	}}
	return card, nil
}

// forget drops client, so the next call reads the agent's card again: an agent
// that could not be reached may have moved.
func (r *RemoteAgent) forget(client *a2aclient.Client) {
	if r.opts.Endpoint != "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == client {
		r.client, r.card = nil, nil
	}
}

// remoteAgentCardURL reports whether a configured URL names the agent's card
// itself, rather than the base URL the card's well-known path hangs under.
func remoteAgentCardURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.HasSuffix(u.Path, ".json")
}

// urlOrigin is an absolute http(s) URL's scheme, host and port, or "" for
// anything else.
func urlOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case scheme != "http" && scheme != "https":
		return ""
	case port == "" && scheme == "http":
		port = "80"
	case port == "":
		port = "443"
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// boundedResponses cuts a response off at remoteAgentMaxResponseBytes, so a
// remote agent cannot make its caller hold an answer of any size.
type boundedResponses struct{ base http.RoundTripper }

func (t boundedResponses) RoundTrip(request *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	response, err := base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(response.Body, remoteAgentMaxResponseBytes), response.Body}
	return response, nil
}

// CloseIdleConnections passes http.Client.CloseIdleConnections on to a
// transport of the host's. The default transport is shared with the rest of
// the process, and is left alone.
func (t boundedResponses) CloseIdleConnections() {
	if base, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		base.CloseIdleConnections()
	}
}
