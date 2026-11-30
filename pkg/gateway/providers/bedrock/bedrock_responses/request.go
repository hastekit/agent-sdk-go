package bedrock_responses

import (
	"encoding/base64"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/anthropic/anthropic_responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

// ConverseRequest is the top-level request body for Bedrock Converse API.
type ConverseRequest struct {
	Messages                     []ConverseMessage `json:"messages"`
	System                       []SystemContent   `json:"system,omitempty"`
	InferenceConfig              *InferenceConfig  `json:"inferenceConfig,omitempty"`
	ToolConfig                   *ToolConfig       `json:"toolConfig,omitempty"`
	AdditionalModelRequestFields map[string]any    `json:"additionalModelRequestFields,omitempty"`
}

type SystemContent struct {
	Text string `json:"text"`
}

type InferenceConfig struct {
	MaxTokens     *int     `json:"maxTokens,omitempty"`
	Temperature   *float64 `json:"temperature,omitempty"`
	TopP          *float64 `json:"topP,omitempty"`
	StopSequences []string `json:"stopSequences,omitempty"`
}

type ToolConfig struct {
	Tools []Tool `json:"tools"`
}

type Tool struct {
	ToolSpec   *ToolSpec        `json:"toolSpec,omitempty"`
	CachePoint *CachePointBlock `json:"cachePoint,omitempty"`
}

// CachePointBlock marks a Bedrock Converse cache breakpoint. The Bedrock
// translator converts this into the underlying model's native caching
// directive (e.g. Anthropic's cache_control).
//
// Type currently has only one valid value, "default". TTL is optional;
// "5m" (default) and "1h" are accepted, but "1h" is supported only on a
// subset of models (Claude Opus/Sonnet/Haiku 4.5).
type CachePointBlock struct {
	Type string `json:"type"`          // "default"
	TTL  string `json:"ttl,omitempty"` // "5m" or "1h"
}

type ToolSpec struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	InputSchema InputSchema `json:"inputSchema"`
}

type InputSchema struct {
	JSON map[string]any `json:"json,omitempty"`
}

// ConverseMessage represents a message in the Converse API.
type ConverseMessage struct {
	Role    string         `json:"role"` // "user" or "assistant"
	Content []ContentBlock `json:"content"`
}

// ContentBlock is a union type for content blocks in a Converse message.
type ContentBlock struct {
	Text             *string           `json:"text,omitempty"`
	Image            *ImageBlock       `json:"image,omitempty"`
	Document         *DocumentBlock    `json:"document,omitempty"`
	ToolUse          *ToolUseBlock     `json:"toolUse,omitempty"`
	ToolResult       *ToolResultBlock  `json:"toolResult,omitempty"`
	ReasoningContent *ReasoningContent `json:"reasoningContent,omitempty"`
	CachePoint       *CachePointBlock  `json:"cachePoint,omitempty"`
}

// ReasoningContent represents a reasoning/thinking content block in the Converse API.
type ReasoningContent struct {
	ReasoningText   *ReasoningText `json:"reasoningText,omitempty"`
	RedactedContent *string        `json:"redactedContent,omitempty"`
}

type ReasoningText struct {
	Text      string `json:"text"`
	Signature string `json:"signature,omitempty"`
}

type ImageBlock struct {
	Format string           `json:"format"` // "png", "jpeg", "gif", "webp"
	Source ImageSourceBlock `json:"source"`
}

type ImageSourceBlock struct {
	Bytes string `json:"bytes"` // base64-encoded image bytes
}

type DocumentBlock struct {
	Format string              `json:"format"` // "pdf", "csv", "doc", "docx", "html", "txt", "md", "xls", "xlsx"
	Name   string              `json:"name"`
	Source DocumentSourceBlock `json:"source"`
}

type DocumentSourceBlock struct {
	Bytes string `json:"bytes"` // base64-encoded document bytes
}

type ToolUseBlock struct {
	ToolUseId string `json:"toolUseId"`
	Name      string `json:"name"`
	Input     any    `json:"input"`
}

type ToolResultBlock struct {
	ToolUseId string         `json:"toolUseId"`
	Content   []ContentBlock `json:"content"`
	Status    string         `json:"status,omitempty"` // "success" or "error"
}

// NativeRequestToConverseRequest converts a native SDK request to a Bedrock Converse API request.
func NativeRequestToConverseRequest(in *responses.Request) *ConverseRequest {
	if in.MaxOutputTokens == nil {
		in.MaxOutputTokens = utils.Ptr(1512)
	}

	if in.MaxToolCalls != nil {
		slog.Warn("max tool calls is not supported for bedrock converse")
	}

	if in.ParallelToolCalls != nil {
		slog.Warn("parallel tool calls is not supported for bedrock converse")
	}

	out := &ConverseRequest{
		Messages: nativeInputToConverseMessages(in.Input),
		InferenceConfig: &InferenceConfig{
			MaxTokens:   in.MaxOutputTokens,
			Temperature: in.Temperature,
			TopP:        in.TopP,
		},
	}

	// Add reasoning/thinking config via additionalModelRequestFields, which
	// Converse passes through to Claude's request body.
	if thinking, outputConfig := ClaudeThinkingConfig(in); thinking != nil {
		out.AdditionalModelRequestFields = map[string]any{
			"thinking": thinking,
		}
		if outputConfig != nil {
			out.AdditionalModelRequestFields["output_config"] = outputConfig
		}
		// Bedrock reads betas from the body, not a header. A caller's own
		// "anthropic_beta" in ExtraFields replaces this list (below), so it
		// must name this beta too.
		if thinking.Display == anthropic_responses.ThinkingDisplayUpdates {
			out.AdditionalModelRequestFields["anthropic_beta"] = []string{anthropic_responses.BetaThinkingDisplayUpdates}
		}
	}

	if in.Instructions != nil && *in.Instructions != "" {
		out.System = []SystemContent{
			{Text: *in.Instructions},
		}
	}

	tools := nativeToolsToConverseTools(in.Tools)
	if len(tools) > 0 {
		out.ToolConfig = &ToolConfig{Tools: tools}
	}

	var cacheEnabled bool
	var cacheTTL string
	if in.ExtraFields != nil {
		if v, ok := in.ExtraFields["cache_strategy"].(string); ok && v != "" {
			cacheEnabled = true
		}
		if v, ok := in.ExtraFields["cache_ttl"].(string); ok {
			cacheTTL = v
		}

		if out.AdditionalModelRequestFields == nil {
			out.AdditionalModelRequestFields = map[string]any{}
		}
		for k, v := range in.ExtraFields {
			// Meta-fields consumed by the SDK itself, not forwarded to Bedrock:
			//   additional_headers — transport-level, applied by AddAdditionalHeaders
			//   cache_strategy     — enables cachePoint injection below
			//   cache_ttl          — sets ttl on injected cachePoints
			if k == "additional_headers" || k == "cache_strategy" || k == "cache_ttl" {
				continue
			}
			out.AdditionalModelRequestFields[k] = v
		}
	}

	if cacheEnabled {
		injectCachePoints(out, cacheTTL)
	}

	return out
}

// injectCachePoints adds Bedrock-native cachePoint blocks at the standard
// breakpoints: the last user message's content, and the end of the tool list.
// Mirrors the Strands SDK default behavior for Anthropic models on Bedrock —
// the Converse translator converts these into the model's native caching
// directives.
//
// The breakpoint is re-derived on every request and never persisted, so it
// walks forward on its own as the conversation grows: a document that has to
// sit outside the cached prefix on the turn it arrives is behind the
// breakpoint on the next one, and caches from then on.
//
// ttl is optional; pass "" to use Bedrock's default (5m), "5m", or "1h".
func injectCachePoints(req *ConverseRequest, ttl string) {
	point := func() *CachePointBlock {
		return &CachePointBlock{Type: "default", TTL: ttl}
	}

	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != "user" {
			continue
		}
		content := req.Messages[i].Content
		at := cachePointIndex(content)
		// Nowhere legal in this message. The tool list below is still worth
		// caching, and the next turn moves the document out of the way.
		if at < 0 {
			break
		}
		// Capacity is capped so the second append cannot write back into the
		// array this content already shares.
		shifted := append(content[:at:at], ContentBlock{CachePoint: point()})
		req.Messages[i].Content = append(shifted, content[at:]...)
		break
	}

	if req.ToolConfig != nil && len(req.ToolConfig.Tools) > 0 {
		req.ToolConfig.Tools = append(req.ToolConfig.Tools, Tool{
			CachePoint: point(),
		})
	}
}

// cachePointIndex is where a cachePoint may go in one user message's content,
// or -1 when it may not go anywhere in it.
//
// Bedrock rejects a cache point placed directly after a non-PDF document
// block — "Cache point cannot be inserted after the preceding content block
// for this model" — because its format conversion drops the cachePoint's type
// field at that adjacency. PDFs convert cleanly and are not affected.
//
// So the end of the content is still the first choice, and only a *trailing*
// run of non-PDF documents pushes the breakpoint back in front of itself.
// That keeps everything a turn adds after its attachment inside the cached
// prefix, where appending before the first document would have left it out.
// A message that is nothing but those documents has no legal position at all.
//
// This reads the rule as being about adjacency, which is what the error says
// and what the conversion bug implies. Were it instead to apply anywhere after
// such a document, this would have to fall back to the first one's index.
func cachePointIndex(content []ContentBlock) int {
	at := len(content)
	for at > 0 && isNonPDFDocument(content[at-1]) {
		at--
	}
	if at == 0 {
		return -1
	}
	return at
}

func isNonPDFDocument(block ContentBlock) bool {
	return block.Document != nil && !strings.EqualFold(block.Document.Format, "pdf")
}

func nativeToolsToConverseTools(nativeTools []responses.ToolUnion) []Tool {
	var out []Tool

	for _, nativeTool := range nativeTools {
		if nativeTool.OfFunction != nil {
			desc := ""
			if nativeTool.OfFunction.Description != nil {
				desc = *nativeTool.OfFunction.Description
			}

			out = append(out, Tool{
				ToolSpec: &ToolSpec{
					Name:        nativeTool.OfFunction.Name,
					Description: desc,
					InputSchema: InputSchema{
						JSON: nativeTool.OfFunction.Parameters,
					},
				},
			})
		}

		if nativeTool.OfWebSearch != nil {
			slog.Warn("web search tool is not supported for bedrock converse, skipping")
		}

		if nativeTool.OfCodeExecution != nil {
			slog.Warn("code execution tool is not supported for bedrock converse, skipping")
		}
	}

	return out
}

func nativeInputToConverseMessages(in responses.InputUnion) []ConverseMessage {
	var out []ConverseMessage

	if in.OfString != nil {
		out = append(out, ConverseMessage{
			Role:    "user",
			Content: []ContentBlock{{Text: utils.Ptr(*in.OfString)}},
		})
		return out
	}

	if in.OfInputMessageList == nil {
		return out
	}

	for _, nativeMsg := range in.OfInputMessageList {
		if nativeMsg.OfEasyInput != nil {
			msg := convertEasyMessage(nativeMsg.OfEasyInput)
			if msg != nil {
				out = append(out, *msg)
			}
		}

		if nativeMsg.OfInputMessage != nil {
			msg := convertInputMessage(nativeMsg.OfInputMessage)
			if msg != nil {
				out = append(out, *msg)
			}
		}

		if nativeMsg.OfOutputMessage != nil {
			msg := convertOutputMessage(nativeMsg.OfOutputMessage)
			if msg != nil {
				out = append(out, *msg)
			}
		}

		if nativeMsg.OfFunctionCall != nil {
			out = append(out, convertFunctionCallToAssistant(nativeMsg.OfFunctionCall))
		}

		if nativeMsg.OfFunctionCallOutput != nil {
			out = append(out, convertFunctionCallOutputToUser(nativeMsg.OfFunctionCallOutput))
		}

		if nativeMsg.OfReasoning != nil {
			msg := convertReasoningToAssistant(nativeMsg.OfReasoning)
			if msg != nil {
				out = append(out, *msg)
			}
		}
	}

	// Merge consecutive messages with the same role
	out = mergeConsecutiveMessages(out)

	return out
}

func convertEasyMessage(msg *responses.EasyMessage) *ConverseMessage {
	var blocks []ContentBlock

	if msg.Content.OfString != nil {
		blocks = append(blocks, ContentBlock{Text: msg.Content.OfString})
	}

	if msg.Content.OfInputMessageList != nil {
		blocks = append(blocks, convertInputContent(msg.Content.OfInputMessageList)...)
	}

	if len(blocks) == 0 {
		return nil
	}

	// A Claude progress update, reloaded from stored history, goes back as
	// the reasoning block it came from.
	if reasoning := progressUpdateReasoning(msg.Phase, msg.ThinkingSignature, blocks); reasoning != nil {
		blocks = []ContentBlock{*reasoning}
	}

	return &ConverseMessage{
		Role:    nativeRoleToConverseRole(msg.Role),
		Content: blocks,
	}
}

func convertInputMessage(msg *responses.InputMessage) *ConverseMessage {
	blocks := convertInputContent(msg.Content)
	if len(blocks) == 0 {
		return nil
	}

	return &ConverseMessage{
		Role:    nativeRoleToConverseRole(msg.Role),
		Content: blocks,
	}
}

func convertOutputMessage(msg *responses.OutputMessage) *ConverseMessage {
	var blocks []ContentBlock

	if msg.Content != nil {
		for _, c := range *msg.Content {
			if c.OfOutputText != nil {
				blocks = append(blocks, ContentBlock{Text: utils.Ptr(c.OfOutputText.Text)})
			}
		}
	}

	if len(blocks) == 0 {
		return nil
	}

	if reasoning := progressUpdateReasoning(msg.Phase, msg.ThinkingSignature, blocks); reasoning != nil {
		blocks = []ContentBlock{*reasoning}
	}

	return &ConverseMessage{
		Role:    "assistant",
		Content: blocks,
	}
}

func convertFunctionCallToAssistant(fc *responses.FunctionCallMessage) ConverseMessage {
	args := map[string]any{}
	if err := sonic.Unmarshal([]byte(fc.Arguments), &args); err != nil {
		slog.Warn("unable to unmarshal tool_use args", slog.Any("error", err))
	}

	return ConverseMessage{
		Role: "assistant",
		Content: []ContentBlock{
			{
				ToolUse: &ToolUseBlock{
					ToolUseId: fc.CallID,
					Name:      fc.Name,
					Input:     args,
				},
			},
		},
	}
}

func convertFunctionCallOutputToUser(fco *responses.FunctionCallOutputMessage) ConverseMessage {
	var resultContent []ContentBlock

	if fco.Output.OfString != nil {
		resultContent = append(resultContent, ContentBlock{Text: fco.Output.OfString})
	}

	// A tool result carries the same attachments a message does — an MCP tool
	// returning a screenshot, a chart, a generated picture — and Converse's
	// toolResult takes the same blocks, so they need no special case beyond
	// being looked for at all.
	for _, c := range fco.Output.OfList {
		switch {
		case c.OfInputText != nil:
			resultContent = append(resultContent, ContentBlock{Text: utils.Ptr(c.OfInputText.Text)})
		case c.OfOutputText != nil:
			resultContent = append(resultContent, ContentBlock{Text: utils.Ptr(c.OfOutputText.Text)})
		case c.OfInputImage != nil:
			resultContent = append(resultContent, nativeImageToBlock(c.OfInputImage))
		case c.OfInputFile != nil:
			resultContent = append(resultContent, nativeFileToBlock(c.OfInputFile))
		}
	}

	if len(resultContent) == 0 {
		resultContent = append(resultContent, ContentBlock{Text: utils.Ptr("")})
	}

	return ConverseMessage{
		Role: "user",
		Content: []ContentBlock{
			{
				ToolResult: &ToolResultBlock{
					ToolUseId: fco.CallID,
					Content:   resultContent,
				},
			},
		},
	}
}

// progressUpdateReasoning returns the reasoning block a Claude progress update
// came from (see anthropic_responses.ProgressUpdateMessage), rebuilt from the
// message's text and signature, or nil when the message isn't one. A
// commentary message with no Claude signature, such as OpenAI's own, stays
// text.
func progressUpdateReasoning(phase responses.Phase, signature *string, blocks []ContentBlock) *ContentBlock {
	if phase != responses.PhaseCommentary || signature == nil || *signature == "" {
		return nil
	}
	text := ""
	for _, b := range blocks {
		if b.Text != nil {
			text += *b.Text
		}
	}
	return &ContentBlock{ReasoningContent: &ReasoningContent{
		ReasoningText: &ReasoningText{Text: text, Signature: *signature},
	}}
}

func convertReasoningToAssistant(rm *responses.ReasoningMessage) *ConverseMessage {
	var blocks []ContentBlock

	if rm.IsRedacted() {
		// Redacted reasoning goes back as redactedContent, as it arrived.
		blocks = append(blocks, ContentBlock{
			ReasoningContent: &ReasoningContent{RedactedContent: rm.EncryptedContent},
		})
	} else if rm.EncryptedContent != nil && *rm.EncryptedContent != "" {
		// If we have encrypted content (signature), send as reasoning with signature
		summaryText := ""
		if len(rm.Summary) > 0 {
			summaryText = rm.Summary[0].Text
		}
		blocks = append(blocks, ContentBlock{
			ReasoningContent: &ReasoningContent{
				ReasoningText: &ReasoningText{
					Text:      summaryText,
					Signature: *rm.EncryptedContent,
				},
			},
		})
	} else if len(rm.Summary) > 0 {
		// Summary text only (no signature)
		for _, s := range rm.Summary {
			blocks = append(blocks, ContentBlock{
				ReasoningContent: &ReasoningContent{
					ReasoningText: &ReasoningText{
						Text: s.Text,
					},
				},
			})
		}
	}

	if len(blocks) == 0 {
		return nil
	}

	return &ConverseMessage{
		Role:    "assistant",
		Content: blocks,
	}
}

func convertInputContent(content responses.InputContent) []ContentBlock {
	var blocks []ContentBlock

	for _, c := range content {
		if c.OfInputText != nil {
			blocks = append(blocks, ContentBlock{Text: utils.Ptr(c.OfInputText.Text)})
		}

		if c.OfOutputText != nil {
			blocks = append(blocks, ContentBlock{Text: utils.Ptr(c.OfOutputText.Text)})
		}

		if c.OfInputImage != nil {
			blocks = append(blocks, nativeImageToBlock(c.OfInputImage))
		}

		if c.OfInputFile != nil {
			blocks = append(blocks, nativeFileToBlock(c.OfInputFile))
		}
	}

	return blocks
}

// Converse carries an attachment exactly one way: the bytes, inline. There is
// no URL it will fetch and no file store to reference, so anything that is not
// already bytes cannot be sent — and says so, rather than going missing, which
// is what these used to do.

func nativeImageToBlock(img *responses.InputImageContent) ContentBlock {
	if img.FileID != nil && *img.FileID != "" {
		return undeliverable("an image", "this model takes image data inline and cannot resolve a file id")
	}

	if img.ImageURL == nil || *img.ImageURL == "" {
		return undeliverable("an image", "it carried neither image data, a URL, nor a file id")
	}

	if !strings.HasPrefix(*img.ImageURL, "data:") {
		return undeliverable("an image", "this model takes image data inline and will not fetch a URL")
	}

	contentType, data, err := utils.ParseDataURL(*img.ImageURL)
	if err != nil {
		slog.Error("bedrock: image data URL could not be parsed", slog.Any("error", err))
		return undeliverable("an image", "its inline data could not be read")
	}

	format := "png"
	switch {
	case strings.Contains(contentType, "jpeg"), strings.Contains(contentType, "jpg"):
		format = "jpeg"
	case strings.Contains(contentType, "gif"):
		format = "gif"
	case strings.Contains(contentType, "webp"):
		format = "webp"
	}

	// data from ParseDataURL is already base64-encoded
	// Converse API expects raw bytes base64-encoded
	return ContentBlock{Image: &ImageBlock{
		Format: format,
		Source: ImageSourceBlock{Bytes: data},
	}}
}

func nativeFileToBlock(file *responses.InputFileContent) ContentBlock {
	name := "document"
	if file.FileName != nil && *file.FileName != "" {
		name = *file.FileName
	}

	if file.FileID != nil && *file.FileID != "" {
		return undeliverable("a file", "this model takes file data inline and cannot resolve a file id")
	}

	if file.FileData == nil || *file.FileData == "" {
		if file.FileURL != nil && *file.FileURL != "" {
			return undeliverable("a file", "this model takes file data inline and will not fetch a URL")
		}
		return undeliverable("a file", "it carried neither file data, a URL, nor a file id")
	}

	data := *file.FileData
	format := documentFormat(name)
	if strings.HasPrefix(data, "data:") {
		contentType, encoded, err := utils.ParseDataURL(data)
		if err != nil {
			slog.Error("bedrock: file data URL could not be parsed", slog.Any("error", err))
			return undeliverable("a file", "its inline data could not be read")
		}
		data = encoded
		if f := documentFormatFromMediaType(contentType); f != "" {
			format = f
		}
	}

	return ContentBlock{Document: &DocumentBlock{
		Format: format,
		Name:   documentName(name),
		Source: DocumentSourceBlock{Bytes: data},
	}}
}

func undeliverable(kind, reason string) ContentBlock {
	slog.Error("bedrock: attachment dropped from the request",
		slog.String("kind", kind), slog.String("reason", reason))
	return ContentBlock{Text: utils.Ptr(responses.UndeliverableAttachment(kind, reason))}
}

// documentFormat is Converse's own vocabulary, which is a bare word rather
// than a media type. Preserve unknown extensions for the provider to handle;
// only files with no extension retain the legacy PDF default.
func documentFormat(filename string) string {
	extension := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch extension {
	case "csv":
		return "csv"
	case "doc":
		return "doc"
	case "docx":
		return "docx"
	case "html", "htm":
		return "html"
	case "txt":
		return "txt"
	case "md", "markdown":
		return "md"
	case "xls":
		return "xls"
	case "xlsx":
		return "xlsx"
	default:
		if extension != "" {
			return extension
		}
		return "pdf"
	}
}

// documentName is a Converse restriction rather than a filesystem one: a
// document name takes alphanumerics, single spaces, hyphens, parentheses and
// square brackets, and nothing else. A single dot is enough to fail the whole
// request — "123.csv" comes back as "The document file name can only contain
// alphanumeric characters, whitespace characters, hyphens, parentheses, and
// square brackets" — so the name a person actually uploaded cannot be passed
// through as it stands.
//
// The extension goes first, because Format already carries it and the dot is
// the usual reason a name is rejected. Every other illegal run collapses to
// one space, which leaves "q3_sales" readable as "q3 sales" and satisfies the
// no-consecutive-whitespace half of the rule. Non-ASCII names keep nothing, so
// they fall back to "document": losing the name costs the model a little
// context, while sending it costs the whole turn.
func documentName(filename string) string {
	trimmed := strings.TrimSuffix(filename, filepath.Ext(filename))

	var b strings.Builder
	separated := false
	for _, r := range trimmed {
		if !allowedInDocumentName(r) {
			separated = true
			continue
		}
		// Held back until something legal follows, so a name never leads or
		// trails with the space an illegal run would otherwise leave behind.
		if separated && b.Len() > 0 {
			b.WriteByte(' ')
		}
		separated = false
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "document"
	}
	return b.String()
}

func allowedInDocumentName(r rune) bool {
	switch {
	case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		return true
	}
	switch r {
	case '-', '(', ')', '[', ']':
		return true
	}
	return false
}

func documentFormatFromMediaType(mediaType string) string {
	switch {
	case strings.Contains(mediaType, "pdf"):
		return "pdf"
	case strings.Contains(mediaType, "csv"):
		return "csv"
	case strings.Contains(mediaType, "html"):
		return "html"
	case strings.Contains(mediaType, "markdown"):
		return "md"
	case strings.Contains(mediaType, "text/plain"):
		return "txt"
	case strings.Contains(mediaType, "wordprocessingml"):
		return "docx"
	case strings.Contains(mediaType, "spreadsheetml"):
		return "xlsx"
	case strings.Contains(mediaType, "msword"):
		return "doc"
	case strings.Contains(mediaType, "ms-excel"):
		return "xls"
	default:
		return ""
	}
}

func nativeRoleToConverseRole(role constants.Role) string {
	switch role {
	case constants.RoleAssistant:
		return "assistant"
	default:
		return "user"
	}
}

// mergeConsecutiveMessages merges consecutive messages with the same role.
// Converse API requires alternating user/assistant roles.
func mergeConsecutiveMessages(msgs []ConverseMessage) []ConverseMessage {
	if len(msgs) <= 1 {
		return msgs
	}

	var merged []ConverseMessage
	current := msgs[0]

	for i := 1; i < len(msgs); i++ {
		if msgs[i].Role == current.Role {
			current.Content = append(current.Content, msgs[i].Content...)
		} else {
			merged = append(merged, current)
			current = msgs[i]
		}
	}
	merged = append(merged, current)

	return merged
}

// ClaudeThinkingConfig maps the native reasoning settings onto the Claude
// `thinking` and `output_config` fields sent in additionalModelRequestFields.
// It returns a nil thinking config when none should be sent.
//
// Claude 4.6 and later models get adaptive thinking with effort and display;
// they reject (Claude 5 and Opus 4.7+) or deprecate (4.6) the budget form.
// Other models keep the budget form, as before, and ignore Display.
func ClaudeThinkingConfig(in *responses.Request) (*anthropic_responses.ThinkingParam, *anthropic_responses.OutputConfig) {
	if in.Reasoning == nil {
		return nil, nil
	}

	effort := ""
	if in.Reasoning.Effort != nil {
		effort = *in.Reasoning.Effort
	}

	if !isAdaptiveThinkingModel(in.Model) {
		if effort == "" || effort == "none" {
			return nil, nil
		}
		return &anthropic_responses.ThinkingParam{
			Type:         utils.Ptr(anthropic_responses.ThinkingTypeEnabled),
			BudgetTokens: utils.Ptr(effortToBudgetTokens(effort)),
		}, nil
	}

	display := string(in.Reasoning.Display)

	switch effort {
	case "none":
		// Omitting thinking leaves it on for the Claude 5 family, so send the
		// model's own thinking-off setting (see anthropic_responses.ThinkingOff).
		thinking, outputConfig := anthropic_responses.ThinkingOff(in.Model)
		if *thinking.Type == anthropic_responses.ThinkingTypeAdaptive {
			thinking.Display = display
		}
		return thinking, outputConfig
	case "":
		if display == "" {
			// As before, no effort means no thinking config.
			return nil, nil
		}
		return &anthropic_responses.ThinkingParam{
			Type:    utils.Ptr(anthropic_responses.ThinkingTypeAdaptive),
			Display: display,
		}, nil
	}

	thinking := &anthropic_responses.ThinkingParam{
		Type:    utils.Ptr(anthropic_responses.ThinkingTypeAdaptive),
		Display: display,
	}
	switch effort {
	case "low", "medium", "high", "xhigh":
		return thinking, &anthropic_responses.OutputConfig{Effort: utils.Ptr(effort)}
	}
	// Same fallback as the Anthropic provider for an unrecognised effort.
	return thinking, &anthropic_responses.OutputConfig{Effort: utils.Ptr("high")}
}

// ReturnsProgressUpdates reports whether the Converse request built from in
// returns Claude's progress updates as text (see
// anthropic_responses.Request.ReturnsProgressUpdates). Every reasoning block
// with text in the response is then a progress update.
func ReturnsProgressUpdates(in *responses.Request) bool {
	thinking, _ := ClaudeThinkingConfig(in)
	return thinking.ReturnsProgressUpdates()
}

// adaptiveThinkingModels are the Claude model-name fragments, as they appear in
// Bedrock model and inference-profile IDs, that take adaptive thinking.
var adaptiveThinkingModels = []string{
	"claude-fable-",
	"claude-mythos-",
	"claude-opus-5",
	"claude-sonnet-5",
	"claude-haiku-5",
	"claude-opus-4-8",
	"claude-opus-4-7",
	"claude-opus-4-6",
	"claude-sonnet-4-6",
}

func isAdaptiveThinkingModel(model string) bool {
	for _, m := range adaptiveThinkingModels {
		if strings.Contains(model, m) {
			return true
		}
	}
	return false
}

// effortToBudgetTokens maps native reasoning effort levels to Bedrock budget_tokens.
func effortToBudgetTokens(effort string) int {
	switch effort {
	case "low":
		return 1024
	case "medium":
		return 3000
	case "high":
		return 6000
	case "xhigh":
		return 10000
	default:
		return 3000
	}
}

// ImageBytesToBase64 converts raw image bytes to base64 string.
func ImageBytesToBase64(data []byte) string {
	return base64.StdEncoding.EncodeToString(data)
}
