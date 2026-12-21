package responses

import (
	"errors"
	"fmt"
	"time"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

type Response struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	// Provider is the provider that answered, set by the gateway.
	Provider string `json:"provider,omitempty"`
	// Routing is how a router chose the model, when one did.
	Routing     *Routing               `json:"routing,omitempty"`
	Output      []OutputMessageUnion   `json:"output"`
	Usage       *Usage                 `json:"usage"`
	Error       *Error                 `json:"error"`
	ServiceTier string                 `json:"service_tier"`
	Metadata    map[string]interface{} `json:"metadata"`
}

// CreatedAtMetadataKey is the Response.Metadata entry holding when the reply
// was produced: when the model call that made it returned. Read it with
// Response.CreatedAt.
const CreatedAtMetadataKey = "created_at"

// SetCreatedAt records when the reply was produced.
func (r *Response) SetCreatedAt(at time.Time) {
	if r.Metadata == nil {
		r.Metadata = map[string]interface{}{}
	}
	r.Metadata[CreatedAtMetadataKey] = at
}

// CreatedAt reads what SetCreatedAt recorded; ok is false when it was not
// recorded.
func (r *Response) CreatedAt() (at time.Time, ok bool, err error) {
	if r == nil {
		return at, false, nil
	}
	return CreatedAtFromMetadata(r.Metadata)
}

// CreatedAtFromMetadata reads a time stored under CreatedAtMetadataKey. It
// accepts both the value as set and its JSON form (an RFC 3339 string), which
// is what arrives after metadata crossed a durable runtime's boundary.
func CreatedAtFromMetadata(metadata map[string]interface{}) (at time.Time, ok bool, err error) {
	switch value := metadata[CreatedAtMetadataKey].(type) {
	case nil:
		return at, false, nil
	case time.Time:
		return value, true, nil
	case string:
		at, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return at, false, fmt.Errorf("%s: %w", CreatedAtMetadataKey, err)
		}
		return at, true, nil
	default:
		return at, false, fmt.Errorf("%s: unexpected %T", CreatedAtMetadataKey, value)
	}
}

type Error struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Param   string `json:"param"`
	Code    string `json:"code"`
}

// OutputMessageUnion represents all possible message outputs from the model.
// Model can output: "text", "function_call", "reasoning" or "image_generation_call"
type OutputMessageUnion struct {
	OfOutputMessage       *OutputMessage              `json:",omitempty"`
	OfFunctionCall        *FunctionCallMessage        `json:",omitempty"`
	OfReasoning           *ReasoningMessage           `json:",omitempty"`
	OfImageGenerationCall *ImageGenerationCallMessage `json:",omitempty"`
	OfWebSearchCall       *WebSearchCallMessage       `json:",omitempty"`
	OfCodeInterpreterCall *CodeInterpreterCallMessage `json:",omitempty"`
}

func (u *OutputMessageUnion) UnmarshalJSON(data []byte) error {
	var outputMessage *OutputMessage
	if err := sonic.Unmarshal(data, &outputMessage); err == nil {
		u.OfOutputMessage = outputMessage
		return nil
	}

	var fnCallMessage *FunctionCallMessage
	if err := sonic.Unmarshal(data, &fnCallMessage); err == nil {
		u.OfFunctionCall = fnCallMessage
		return nil
	}

	var reasoningMessage *ReasoningMessage
	if err := sonic.Unmarshal(data, &reasoningMessage); err == nil {
		u.OfReasoning = reasoningMessage
		return nil
	}

	var imageGenerationCall *ImageGenerationCallMessage
	if err := sonic.Unmarshal(data, &imageGenerationCall); err == nil {
		u.OfImageGenerationCall = imageGenerationCall
		return nil
	}

	var webSearchCallMessage *WebSearchCallMessage
	if err := sonic.Unmarshal(data, &webSearchCallMessage); err == nil {
		u.OfWebSearchCall = webSearchCallMessage
		return nil
	}

	var codeInterpreterCallMessage *CodeInterpreterCallMessage
	if err := sonic.Unmarshal(data, &codeInterpreterCallMessage); err == nil {
		u.OfCodeInterpreterCall = codeInterpreterCallMessage
		return nil
	}

	return errors.New("invalid output message union type")
}

func (u *OutputMessageUnion) MarshalJSON() ([]byte, error) {
	if u.OfOutputMessage != nil {
		return utils.MarshalJSON(u.OfOutputMessage)
	}

	if u.OfFunctionCall != nil {
		return utils.MarshalJSON(u.OfFunctionCall)
	}

	if u.OfReasoning != nil {
		return utils.MarshalJSON(u.OfReasoning)
	}

	if u.OfImageGenerationCall != nil {
		return utils.MarshalJSON(u.OfImageGenerationCall)
	}

	if u.OfWebSearchCall != nil {
		return utils.MarshalJSON(u.OfWebSearchCall)
	}

	if u.OfCodeInterpreterCall != nil {
		return utils.MarshalJSON(u.OfCodeInterpreterCall)
	}

	return nil, nil
}

func (u *OutputMessageUnion) AsInput() (InputMessageUnion, error) {
	if u.OfOutputMessage != nil {
		return InputMessageUnion{OfOutputMessage: u.OfOutputMessage}, nil
	}

	if u.OfReasoning != nil {
		return InputMessageUnion{OfReasoning: u.OfReasoning}, nil
	}

	if u.OfFunctionCall != nil {
		return InputMessageUnion{OfFunctionCall: u.OfFunctionCall}, nil
	}

	if u.OfImageGenerationCall != nil {
		return InputMessageUnion{OfImageGenerationCall: u.OfImageGenerationCall}, nil
	}

	if u.OfWebSearchCall != nil {
		return InputMessageUnion{OfWebSearchCall: u.OfWebSearchCall}, nil
	}

	if u.OfCodeInterpreterCall != nil {
		return InputMessageUnion{OfCodeInterpreterCall: u.OfCodeInterpreterCall}, nil
	}

	return InputMessageUnion{}, errors.New("invalid output message union type")
}

type OutputMessage struct {
	ID      string                       `json:"id"`
	Type    constants.MessageTypeMessage `json:"type,omitempty"`          // Always "message".
	Role    constants.Role               `json:"role,omitempty,required"` // Any of "user", "system", "developer".
	Content *OutputContent               `json:"content,omitempty,required"`
}

type OutputContent []OutputContentUnion

type OutputContentUnion struct {
	OfOutputText *OutputTextContent `json:",omitempty,inline"`
}

func (u *OutputContentUnion) UnmarshalJSON(data []byte) error {
	var textContext OutputTextContent
	if err := sonic.Unmarshal(data, &textContext); err == nil {
		u.OfOutputText = &textContext
		return nil
	}

	return errors.New("invalid input content union")
}

func (u *OutputContentUnion) MarshalJSON() ([]byte, error) {
	if u.OfOutputText != nil {
		return utils.MarshalJSON(u.OfOutputText)
	}

	return nil, nil
}

// Usage follows OpenAI's token accounting, since the OpenAI and xAI providers
// decode straight onto this struct. Every provider must normalize to it:
//
//   - InputTokens is the *entire* prompt, cached portions included.
//   - InputTokensDetails.CachedTokens is a *subset* of InputTokens — the part
//     served from a prompt cache. It is never additional to it.
//   - InputTokensDetails.CacheWriteTokens is the part of InputTokens written to
//     the prompt cache: also a subset, apart from CachedTokens. Providers that
//     price cache writes apart (Anthropic, Bedrock) report it; others leave 0.
//     CacheWriteTokensDetails breaks it down by how long the entries live,
//     where the provider says; writes it does not place are in no TTL.
//   - TotalTokens == InputTokens + OutputTokens.
//
// The subset rule matters: callers gauge how full the context window is from
// InputTokens (see the history summarizer's trigger). A provider that reports
// only the uncached remainder there makes a nearly-full context look empty
// whenever prompt caching is on.
type Usage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens            int                     `json:"cached_tokens"`
		CacheWriteTokens        int                     `json:"cache_write_tokens,omitempty"`
		CacheWriteTokensDetails CacheWriteTokensDetails `json:"cache_write_tokens_details,omitzero"`
	} `json:"input_tokens_details"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	TotalTokens int `json:"total_tokens"`
}

// CacheWriteTokensDetails breaks cache writes down by the lifetime of the
// entries written, named as OpenAI-style usage names them (ttl_30m_tokens,
// ttl_12h_tokens).
type CacheWriteTokensDetails struct {
	TTL5mTokens  int `json:"ttl_5m_tokens,omitempty"`
	TTL30mTokens int `json:"ttl_30m_tokens,omitempty"`
	TTL1hTokens  int `json:"ttl_1h_tokens,omitempty"`
	TTL12hTokens int `json:"ttl_12h_tokens,omitempty"`
}

// Total is the writes the details place.
func (d CacheWriteTokensDetails) Total() int {
	return d.TTL5mTokens + d.TTL30mTokens + d.TTL1hTokens + d.TTL12hTokens
}

func NewOutputItemMessageID() string {
	return "msg_" + uuid.NewString()
}

func NewOutputItemFunctionCallID() string {
	return "fc_" + uuid.NewString()
}

func NewOutputItemReasoningID() string {
	return "rs_" + uuid.NewString()
}

func NewOutputItemWebSearchCallID() string {
	return "ws_" + uuid.NewString()
}
