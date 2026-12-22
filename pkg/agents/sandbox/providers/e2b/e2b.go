// Package e2b uses the E2B lifecycle API and envd's native Connect/file protocols.
package e2b

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents/sandbox"
	"github.com/hastekit/agent-sdk-go/pkg/agents/sandbox/internal/httpapi"
)

type Profile struct {
	TemplateID string
	// TTL is how long a sandbox runs after it is created, or after its latest
	// Connect, before E2B pauses it. Zero selects five minutes.
	TTL time.Duration
}
type Config struct {
	APIKey     string
	BaseURL    string
	HTTPClient *http.Client
	Profiles   map[string]Profile
	User       string
	// EnvdURL overrides routing for self-hosted installations. No credentials are passed.
	EnvdURL func(sandboxID, domain string) string
}
type Provider struct {
	api    *httpapi.Client
	config Config
}
type info struct {
	ID       string            `json:"sandboxID"`
	Domain   string            `json:"domain"`
	Token    string            `json:"envdAccessToken"`
	Metadata map[string]string `json:"metadata"`
	StartAt  time.Time         `json:"startedAt"`
	EndAt    time.Time         `json:"endAt"`
}

const (
	defaultTTL = 5 * time.Minute

	// ttlKey records a sandbox's TTL in seconds. Connect needs it to give the
	// sandbox the lifetime it was created with, and a Reference has no profile.
	ttlKey = "ttl"

	// ownerKey marks the sandboxes DeletePaused may delete.
	ownerKey, owner = "managed_by", "hastekit"

	// requestKey and templateKey record what a sandbox was created with, so
	// that Create shares it only with requests for the same.
	requestKey, templateKey = "request", "template"

	// execGrace keeps a sandbox running past a command's timeout, so a pause
	// never cuts the stream that reports how the command ended.
	execGrace = 30 * time.Second
)

func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("e2b API key is required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.e2b.dev"
	}
	if cfg.User == "" {
		cfg.User = "user"
	}
	profiles := make(map[string]Profile, len(cfg.Profiles))
	for k, v := range cfg.Profiles {
		profiles[k] = v
	}
	cfg.Profiles = profiles
	api, err := httpapi.New(cfg.BaseURL, cfg.HTTPClient, http.Header{"X-Api-Key": {cfg.APIKey}})
	if err != nil {
		return nil, err
	}
	return &Provider{api, cfg}, nil
}

// Create starts a sandbox that pauses, rather than being deleted, when its TTL
// runs out: the session keeps its files and processes, and Connect resumes it.
//
// A session that already has a sandbox with the same settings gets that one, so
// a sub-agent works in its caller's. E2B has no unique names to enforce this:
// two overlapping calls can each create a sandbox.
func (p *Provider) Create(ctx context.Context, req sandbox.CreateRequest) (sandbox.Sandbox, error) {
	profile, ok := p.config.Profiles[req.Profile]
	if !ok || profile.TemplateID == "" {
		return nil, fmt.Errorf("unknown or empty e2b profile %q", req.Profile)
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = profile.TTL
	}
	if ttl == 0 {
		ttl = defaultTTL
	}
	if ttl < 0 {
		return nil, fmt.Errorf("negative TTL")
	}
	identity := map[string]string{"namespace": req.Session.Namespace, "session": req.Session.SessionID, requestKey: sandbox.RequestFingerprint(req), templateKey: profile.TemplateID, ownerKey: owner}
	if req.Session.Namespace != "" && req.Session.SessionID != "" {
		existing, err := p.find(ctx, identity)
		if err != nil {
			return nil, err
		}
		if existing != "" {
			s, err := p.Connect(ctx, sandbox.Reference{Provider: "e2b", ID: existing})
			// One deleted since it was listed is no longer the session's.
			if !errors.Is(err, sandbox.ErrNotFound) {
				return s, err
			}
		}
	}
	metadata := maps.Clone(identity)
	metadata["agent"] = req.AgentName
	metadata[ttlKey] = strconv.FormatInt(seconds(ttl), 10)
	body := map[string]any{"templateID": profile.TemplateID, "timeout": seconds(ttl), "autoPause": true, "envVars": req.Env, "metadata": metadata}
	start := time.Now()
	var i info
	if err := p.api.JSON(ctx, "POST", "/v2/sandboxes", body, &i); err != nil {
		return nil, err
	}
	s, err := p.wrap(i, start.Add(ttl))
	if err != nil && i.ID != "" {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = errors.Join(err, p.Delete(cleanup, sandbox.Reference{Provider: "e2b", ID: i.ID}))
	}
	return s, err
}

// find returns the ID of the oldest sandbox carrying metadata, or "" when there
// is none. Taking the oldest makes every caller settle on the same one.
func (p *Provider) find(ctx context.Context, metadata map[string]string) (string, error) {
	found, err := p.list(ctx, "running,paused", metadata)
	if err != nil {
		return "", fmt.Errorf("look up e2b sandbox: %w", err)
	}
	if len(found) == 0 {
		return "", nil
	}
	return slices.MinFunc(found, func(a, b info) int {
		return cmp.Or(a.StartAt.Compare(b.StartAt), cmp.Compare(a.ID, b.ID))
	}).ID, nil
}

// list returns every sandbox in one of the comma-separated states that carries
// all of metadata.
func (p *Provider) list(ctx context.Context, states string, metadata map[string]string) ([]info, error) {
	filter := url.Values{}
	for k, v := range metadata {
		filter.Set(k, v)
	}
	query := url.Values{"state": {states}, "metadata": {filter.Encode()}, "limit": {"100"}}
	var all []info
	for {
		r, err := p.api.Do(ctx, "GET", "/v2/sandboxes?"+query.Encode(), nil, "")
		if err != nil {
			return nil, err
		}
		var page []info
		err = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&page)
		r.Body.Close()
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		next := r.Header.Get("X-Next-Token")
		if next == "" {
			return all, nil
		}
		query.Set("nextToken", next)
	}
}

func validate(ref sandbox.Reference) error {
	if ref.Provider != "e2b" || ref.ID == "" {
		return fmt.Errorf("invalid e2b reference")
	}
	return nil
}

// Connect resumes a paused sandbox, or extends a running one, for another TTL.
// A sandbox from before TTLs were recorded gets the default.
func (p *Provider) Connect(ctx context.Context, ref sandbox.Reference) (sandbox.Sandbox, error) {
	if err := validate(ref); err != nil {
		return nil, err
	}
	var current info
	if err := p.api.JSON(ctx, "GET", "/sandboxes/"+url.PathEscape(ref.ID), nil, &current); err != nil {
		return nil, err
	}
	ttl := defaultTTL
	if s, err := strconv.ParseInt(current.Metadata[ttlKey], 10, 64); err == nil && s > 0 {
		ttl = time.Duration(s) * time.Second
	}
	start := time.Now()
	i, err := p.connect(ctx, ref.ID, ttl)
	if err != nil {
		return nil, err
	}
	return p.wrap(i, start.Add(ttl))
}

// connect resumes or extends a sandbox so that it runs for at least d from now.
// E2B only ever lengthens a timeout this way, never shortens it.
func (p *Provider) connect(ctx context.Context, id string, d time.Duration) (info, error) {
	var i info
	err := p.api.JSON(ctx, "POST", "/v2/sandboxes/"+url.PathEscape(id)+"/connect", map[string]int64{"timeout": seconds(d)}, &i)
	return i, err
}
func (p *Provider) Delete(ctx context.Context, ref sandbox.Reference) error {
	if err := validate(ref); err != nil {
		return err
	}
	err := p.api.JSON(ctx, "DELETE", "/sandboxes/"+url.PathEscape(ref.ID), nil, nil)
	if errors.Is(err, sandbox.ErrNotFound) {
		return nil
	}
	return err
}

// DeletePaused deletes the sandboxes this provider created that have been
// paused for longer than idle, and reports how many it deleted. E2B keeps a
// paused sandbox until something deletes it, so call this periodically. A
// session whose sandbox is gone fails its next sandbox call, as with any
// missing compute, until its sandbox state is cleared.
func (p *Provider) DeletePaused(ctx context.Context, idle time.Duration) (int, error) {
	if idle < 0 {
		return 0, fmt.Errorf("negative idle duration")
	}
	// A paused sandbox ends when its timeout runs out, which is never before
	// its last use, so this cannot delete one used within idle.
	cutoff := time.Now().Add(-idle)
	// Deleting waits until the listing is done, so it cannot move the cursor.
	paused, err := p.list(ctx, "paused", map[string]string{ownerKey: owner})
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, i := range paused {
		if i.EndAt.IsZero() || !i.EndAt.Before(cutoff) {
			continue
		}
		if err := p.Delete(ctx, sandbox.Reference{Provider: "e2b", ID: i.ID}); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

// wrap builds the runtime for a sandbox that runs until at least expires.
func (p *Provider) wrap(i info, expires time.Time) (sandbox.Sandbox, error) {
	if i.ID == "" {
		return nil, fmt.Errorf("e2b returned no sandbox ID")
	}
	if i.Domain == "" {
		i.Domain = "e2b.app"
	}
	endpoint := "https://49983-" + i.ID + "." + i.Domain
	if p.config.EnvdURL != nil {
		endpoint = p.config.EnvdURL(i.ID, i.Domain)
	}
	headers := http.Header{"X-Access-Token": {i.Token}, "Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(p.config.User+":"))}, "Connect-Protocol-Version": {"1"}}
	headers.Set("E2b-Sandbox-Id", i.ID)
	headers.Set("E2b-Sandbox-Port", "49983")
	api, err := httpapi.New(endpoint, p.config.HTTPClient, headers)
	if err != nil {
		return nil, err
	}
	extend := func(ctx context.Context, d time.Duration) error {
		_, err := p.connect(ctx, i.ID, d)
		return err
	}
	return &runtime{ref: sandbox.Reference{Provider: "e2b", ID: i.ID}, api: api, extend: extend, expires: expires}, nil
}

// seconds rounds up, so a sandbox never gets less time than it asked for.
func seconds(d time.Duration) int64 {
	return int64((d + time.Second - 1) / time.Second)
}

type runtime struct {
	ref sandbox.Reference
	api *httpapi.Client

	// extend goes through the control API, which envd's credentials cannot
	// reach. expires is when the sandbox pauses at the earliest.
	extend  func(context.Context, time.Duration) error
	mu      sync.Mutex
	expires time.Time
}

// keepFor makes sure the sandbox runs for at least d more before it pauses.
func (s *runtime) keepFor(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := time.Now()
	if !start.Add(d).After(s.expires) {
		return nil
	}
	if err := s.extend(ctx, d); err != nil {
		return fmt.Errorf("extend e2b sandbox timeout: %w", err)
	}
	s.expires = start.Add(d)
	return nil
}

func (s *runtime) Reference() sandbox.Reference { return s.ref }
func frame(data []byte) []byte {
	b := make([]byte, 5+len(data))
	binary.BigEndian.PutUint32(b[1:5], uint32(len(data)))
	copy(b[5:], data)
	return b
}
func (s *runtime) Exec(ctx context.Context, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	timeout, err := sandbox.ValidateExec(req)
	if err != nil {
		return nil, err
	}
	if err := s.keepFor(ctx, timeout+execGrace); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	process := map[string]any{"cmd": req.Argv[0], "args": req.Argv[1:], "envs": req.Env}
	if req.Workdir != "" {
		process["cwd"] = req.Workdir
	}
	body, _ := json.Marshal(map[string]any{"process": process, "stdin": false})
	start := time.Now()
	r, err := s.api.Do(ctx, "POST", "/process.Process/Start", bytes.NewReader(frame(body)), "application/connect+json")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	var pid int
	ended := false
	defer func() {
		if pid != 0 && !ended {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = s.api.JSON(cleanup, "POST", "/process.Process/SendSignal", map[string]any{"process": map[string]int{"pid": pid}, "signal": "SIGNAL_SIGKILL"}, nil)
		}
	}()
	result := &sandbox.ExecResult{}
	var stdout, stderr bytes.Buffer
	appendOutput := func(b *bytes.Buffer, data []byte) {
		left := (4 << 20) - b.Len()
		if len(data) > left {
			data = data[:left]
			result.OutputTruncated = true
		}
		b.Write(data)
	}
	for {
		var header [5]byte
		if _, err := io.ReadFull(r.Body, header[:]); err != nil {
			return nil, fmt.Errorf("e2b process stream interrupted: %w", err)
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size > 16<<20 {
			return nil, fmt.Errorf("e2b process frame too large")
		}
		data := make([]byte, int(size))
		if _, err := io.ReadFull(r.Body, data); err != nil {
			return nil, err
		}
		if header[0] == 2 {
			var trailer struct {
				Error *struct{ Code, Message string } `json:"error"`
			}
			if err := json.Unmarshal(data, &trailer); err != nil {
				return nil, err
			}
			if trailer.Error != nil {
				return nil, fmt.Errorf("e2b process %s: %s", trailer.Error.Code, trailer.Error.Message)
			}
			if !ended {
				return nil, fmt.Errorf("e2b process stream ended without an exit event")
			}
			result.Stdout = stdout.String()
			result.Stderr = stderr.String()
			result.DurationMilli = time.Since(start).Milliseconds()
			return result, nil
		}
		if header[0] != 0 {
			return nil, fmt.Errorf("unsupported e2b frame flags %d", header[0])
		}
		var message struct {
			Event struct {
				Start *struct {
					PID int `json:"pid"`
				} `json:"start"`
				Data *struct{ Stdout, Stderr []byte } `json:"data"`
				End  *struct {
					ExitCode int    `json:"exitCode"`
					Exited   bool   `json:"exited"`
					Error    string `json:"error"`
				} `json:"end"`
			} `json:"event"`
		}
		if err := json.Unmarshal(data, &message); err != nil {
			return nil, err
		}
		if e := message.Event.Start; e != nil {
			pid = e.PID
		}
		if e := message.Event.Data; e != nil {
			appendOutput(&stdout, e.Stdout)
			appendOutput(&stderr, e.Stderr)
		}
		if e := message.Event.End; e != nil {
			ended = true
			result.ExitCode = e.ExitCode
			if !e.Exited {
				return nil, fmt.Errorf("e2b process failed: %s", e.Error)
			}
		}
	}
}

var _ sandbox.Provider = (*Provider)(nil)
