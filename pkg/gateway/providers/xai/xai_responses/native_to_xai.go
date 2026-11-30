package xai_responses

import (
	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/openai/openai_responses"
)

func NativeRequestToRequest(in *responses2.Request) *Request {
	r := &Request{
		Request: &openai_responses.Request{
			Request: *in,
		},
	}

	// Grok doesn't support reasoning effort except for older models like grok-3,
	// nor reasoning.display. Work on a copy so the caller's request is untouched.
	if in.Reasoning != nil {
		r.Reasoning = in.Reasoning.WithoutDisplay()
		r.Reasoning.Effort = nil
	}

	// Gemini's thought signatures are not part of the OpenAI-style format.
	r.Input.OfInputMessageList = in.Input.OfInputMessageList.WithoutThoughtSignatures()

	// Filter out image generation tools as xAI doesn't support image generation as a tool.
	// xAI supports image generation via a separate api.
	tools := []responses2.ToolUnion{}
	for _, tool := range in.Tools {
		if tool.OfImageGeneration != nil {
			continue
		}
		tools = append(tools, tool)
	}
	r.Tools = tools

	return r
}

func NativeResponseToResponse(in *responses2.Response) *Response {
	return &Response{
		Response: *in,
	}
}
