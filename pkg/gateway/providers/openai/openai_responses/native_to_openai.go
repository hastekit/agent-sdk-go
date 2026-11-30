package openai_responses

import (
	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

func NativeRequestToRequest(in *responses2.Request) *Request {
	req := &Request{
		*in,
	}

	req.ExtraFields = nil
	// OpenAI has no reasoning.display and rejects unknown fields. Its progress
	// updates arrive on their own as phase="commentary" messages.
	req.Reasoning = in.Reasoning.WithoutDisplay()
	// Drop the provider signatures OpenAI doesn't define (Gemini's thought
	// signatures, Claude's thinking signatures). They reach here when a
	// conversation moves to OpenAI from another provider; a Claude progress
	// update then goes to OpenAI as the commentary message it already is.
	req.Input.OfInputMessageList = in.Input.OfInputMessageList.ForOpenAI()

	return req
}

// NativeResponseToResponse converts a native response to OpenAI's format, for
// serving OpenAI clients. Provider signatures on messages and function calls
// (thought_signature, thinking_signature) are kept: a client that sends the
// items back needs them for the same model to accept its own output.
func NativeResponseToResponse(in *responses2.Response) *Response {
	return &Response{
		*in,
	}
}
