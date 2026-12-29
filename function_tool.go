package sdk

import (
	"context"
	"encoding"
	stdjson "encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	json "github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/invopop/jsonschema"
)

type Tool = agents.Tool

// ToolAnnotations describes what a tool does — read-only, destructive,
// idempotent, open-world — in the same shape MCP servers use, so a function
// tool and an MCP tool feed the same permission policy.
type ToolAnnotations = agents.ToolAnnotations

type FunctionTool[T any, S any] struct {
	name          string
	description   string
	needsApproval bool
	deferred      bool
	annotations   *agents.ToolAnnotations
	meta          map[string]any
	fn            ToolFunc[T, S]

	outputSchema func() map[string]any
}

func (t *FunctionTool[T, S]) SetName(name string) {
	t.name = name
}

func (t *FunctionTool[T, S]) SetDescription(description string) {
	t.description = description
}

func (t *FunctionTool[T, S]) SetNeedsApproval(needsApproval bool) {
	t.needsApproval = needsApproval
}

func (t *FunctionTool[T, S]) SetDeferred(deferred bool) {
	t.deferred = deferred
}

// SetAnnotations replaces the tool's annotations wholesale. The hint options
// (WithReadOnly, WithDestructive, ...) go through here too, each filling in one
// field of the current set.
func (t *FunctionTool[T, S]) SetAnnotations(annotations *agents.ToolAnnotations) {
	t.annotations = annotations
}

// GetAnnotations implements ToolConfig, which is how the per-hint options
// (WithReadOnly, WithDestructive, ...) amend the set rather than clobber it.
func (t *FunctionTool[T, S]) GetAnnotations() *agents.ToolAnnotations {
	return t.annotations
}

func (t *FunctionTool[T, S]) SetMeta(meta map[string]any) {
	t.meta = meta
}

// GetMeta implements ToolConfig, letting WithMeta add to what is already there.
func (t *FunctionTool[T, S]) GetMeta() map[string]any {
	return t.meta
}

type ToolConfig interface {
	SetName(string)
	SetDescription(string)
	SetNeedsApproval(bool)
	SetDeferred(bool)
	SetAnnotations(*agents.ToolAnnotations)
	// GetAnnotations lets the per-hint options amend the current annotations
	// instead of overwriting them, so WithReadOnly and WithIdempotent can be
	// passed to the same tool.
	GetAnnotations() *agents.ToolAnnotations

	SetMeta(map[string]any)
	// GetMeta lets WithMeta add to what is already there, for the same reason
	// GetAnnotations exists.
	GetMeta() map[string]any
}

type ToolFunc[T any, S any] func(ctx context.Context, in T) (S, error)

func NewTool[T any, S any](fn ToolFunc[T, S], opts ...ToolOption) *FunctionTool[T, S] {
	fnVal := reflect.ValueOf(fn)

	ft := &FunctionTool[T, S]{
		name:         defaultToolName(runtime.FuncForPC(fnVal.Pointer()).Name()),
		fn:           fn,
		outputSchema: sync.OnceValue(toolOutputSchema[S]),
	}

	for _, opt := range opts {
		opt(ft)
	}

	return ft
}

// maxToolNameLength is the shortest limit among providers (OpenAI's 64).
const maxToolNameLength = 64

// defaultToolName derives a provider-valid tool name (letters, digits, '_' and
// '-') from a Go function's runtime name:
//
//	main.getWeather                       -> getWeather
//	github.com/acme/tools.Send            -> Send
//	github.com/acme/tools.(*Svc).Send-fm  -> Svc_Send
//	main.main.func1                       -> main_func1
//
// When characters outside ASCII had to be replaced, or the name was cut to
// fit, a short hash of the full runtime name is appended, so two such
// functions do not end up sharing a name.
//
// The package path and name are dropped, so pass WithName when two tools from
// different packages share a function name, and for closures, whose derived
// names mean nothing to a model.
func defaultToolName(funcName string) string {
	name := funcName[strings.LastIndex(funcName, "/")+1:]
	if _, rest, ok := strings.Cut(name, "."); ok {
		name = rest
	}
	name = strings.TrimSuffix(name, "-fm")
	if i := strings.Index(name, "["); i >= 0 {
		if j := strings.LastIndex(name, "]"); j > i {
			name = name[:i] + name[j+1:]
		}
	}
	name = strings.NewReplacer("(*", "", "(", "", ")", "").Replace(name)

	lossy := false
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			lossy = lossy || r > unicode.MaxASCII
			b.WriteByte('_')
		}
	}
	name = strings.Trim(b.String(), "_")
	if name == "" || len(name) > maxToolNameLength {
		lossy = true
	}
	if !lossy {
		return name
	}

	h := fnv.New32a()
	h.Write([]byte(funcName))
	suffix := fmt.Sprintf("%08x", h.Sum32())
	if name == "" {
		return "tool_" + suffix
	}
	if limit := maxToolNameLength - len(suffix) - 1; len(name) > limit {
		name = strings.TrimRight(name[:limit], "_-")
	}
	return name + "_" + suffix
}

type ToolOption func(ToolConfig)

func WithName(name string) ToolOption {
	return func(cfg ToolConfig) {
		cfg.SetName(name)
	}
}

func WithDescription(desc string) ToolOption {
	return func(ft ToolConfig) {
		ft.SetDescription(desc)
	}
}

func WithNeedsApproval(needsApproval bool) ToolOption {
	return func(ft ToolConfig) {
		ft.SetNeedsApproval(needsApproval)
	}
}

func WithDeferred(deferred bool) ToolOption {
	return func(ft ToolConfig) {
		ft.SetDeferred(deferred)
	}
}

// WithAnnotations sets the tool's behavioural hints in one go. Prefer the
// single-hint options below unless you already have a full set in hand.
func WithAnnotations(annotations *agents.ToolAnnotations) ToolOption {
	return func(ft ToolConfig) {
		ft.SetAnnotations(annotations)
	}
}

// WithReadOnly declares that the tool does not modify anything. This is what a
// permission policy keys off to let a call run unattended, so only claim it
// when the tool truly has no side effects.
func WithReadOnly(readOnly bool) ToolOption {
	return annotate(func(a *agents.ToolAnnotations) { a.ReadOnlyHint = &readOnly })
}

// WithDestructive declares whether the tool may destroy or overwrite state, as
// opposed to only adding to it. A tool that says nothing counts as destructive.
func WithDestructive(destructive bool) ToolOption {
	return annotate(func(a *agents.ToolAnnotations) { a.DestructiveHint = &destructive })
}

// WithIdempotent declares that repeating the call with the same arguments has
// no additional effect.
func WithIdempotent(idempotent bool) ToolOption {
	return annotate(func(a *agents.ToolAnnotations) { a.IdempotentHint = &idempotent })
}

// WithOpenWorld declares whether the tool reaches outside a closed, known set
// of entities — a web search does, a lookup in local memory does not.
func WithOpenWorld(openWorld bool) ToolOption {
	return annotate(func(a *agents.ToolAnnotations) { a.OpenWorldHint = &openWorld })
}

// WithTitle sets a human-readable name for the tool, for UI use. The model
// still sees the tool by its name.
func WithTitle(title string) ToolOption {
	return annotate(func(a *agents.ToolAnnotations) { a.Title = title })
}

// WithMeta attaches metadata to the tool. It is not sent to the model and has
// no meaning to the SDK: it rides along on the BaseTool, which is what a tool
// call middleware is shown, so a policy can key off where a tool came from or what it
// belongs to without having to recognise it by name.
//
// Repeated use merges rather than replaces, so several options can each
// contribute a key, and a later one wins on a key both set. It works on a copy:
// a map handed to several tools must not pick up one tool's keys on another.
func WithMeta(meta map[string]any) ToolOption {
	return func(ft ToolConfig) {
		merged := map[string]any{}
		maps.Copy(merged, ft.GetMeta())
		maps.Copy(merged, meta)
		ft.SetMeta(merged)
	}
}

// annotate applies one hint to the tool's annotations, creating the set on
// first use so the hint options compose rather than clobber each other. It
// works on a copy: a set handed to several tools via WithAnnotations must not
// pick up one tool's hints on another.
func annotate(set func(*agents.ToolAnnotations)) ToolOption {
	return func(ft ToolConfig) {
		annotations := &agents.ToolAnnotations{}
		if current := ft.GetAnnotations(); current != nil {
			*annotations = *current
		}
		set(annotations)
		ft.SetAnnotations(annotations)
	}
}

func (t *FunctionTool[T, S]) Execute(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
	var in T
	err := json.Unmarshal([]byte(params.Arguments), &in)
	if err != nil {
		return nil, err
	}

	out, err := t.fn(ctx, in)
	if err != nil {
		return nil, err
	}

	s, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}

	return &agents.ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{
				OfString: utils.Ptr(string(s)),
			},
		},
	}, nil
}

// GetToolDescriptor implements agents.Tool. A function tool keeps its state in
// its own fields rather than an embedded BaseTool, so the projection is built
// here — schema included, from the input type's own shape. Name is left empty:
// the tool has one name, and it is the one in ToolUnion.
func (t *FunctionTool[T, S]) GetToolDescriptor() *agents.BaseTool {
	var in T

	return &agents.BaseTool{
		ToolUnion: responses.ToolUnion{
			OfFunction: &responses.FunctionTool{
				Name:        t.name,
				Description: utils.Ptr(t.description),
				Parameters:  NewOutputSchema(in),
				Strict:      utils.Ptr(false),
			},
		},
		RequiresApproval: t.needsApproval,
		Deferred:         t.deferred,
		Annotations:      t.annotations,
		OutputSchema:     t.getOutputSchema(),
		Meta:             t.meta,
	}
}

func (t *FunctionTool[T, S]) getOutputSchema() map[string]any {
	if t.outputSchema == nil {
		return nil // not made by NewTool
	}
	return t.outputSchema()
}

// toolOutputSchema is the schema of S, or nil when S has no shape to describe.
// Unlike a tool's input, any type at all can be an output, including ones that
// refer to themselves, so definitions are kept as references.
func toolOutputSchema[S any]() (schema map[string]any) {
	defer func() {
		if recover() != nil { // a type JSON schemas cannot describe
			schema = nil
		}
	}()
	t := reflect.TypeFor[S]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	reflector := &jsonschema.Reflector{ExpandedStruct: t.Kind() == reflect.Struct, Mapper: marshalerSchema}
	reflected := reflector.ReflectFromType(t)
	reflected.Version, reflected.ID = "", ""
	data, err := reflected.MarshalJSON()
	if err != nil || json.Unmarshal(data, &schema) != nil || len(schema) == 0 {
		return nil
	}
	return schema
}

// marshalerSchema is the schema of a type that writes its own JSON, which its
// fields say nothing of: a string when it writes text, and anything otherwise.
// It is nil for every other type.
func marshalerSchema(t reflect.Type) *jsonschema.Schema {
	implements := func(marshaler reflect.Type) bool {
		return t.Implements(marshaler) || reflect.PointerTo(t).Implements(marshaler)
	}
	switch {
	case t.Kind() == reflect.Pointer || t.Kind() == reflect.Interface:
		return nil
	case t == reflect.TypeFor[time.Time]():
		return &jsonschema.Schema{Type: "string", Format: "date-time"}
	case implements(reflect.TypeFor[stdjson.Marshaler]()):
		return &jsonschema.Schema{}
	case implements(reflect.TypeFor[encoding.TextMarshaler]()):
		return &jsonschema.Schema{Type: "string"}
	}
	return nil
}
