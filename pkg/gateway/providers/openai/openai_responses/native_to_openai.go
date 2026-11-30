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
	// Drop the history fields OpenAI doesn't define: Gemini's thought
	// signatures and the phase the SDK puts on Claude progress updates. They
	// reach here when a conversation moves to OpenAI from another provider.
	req.Input.OfInputMessageList = in.Input.OfInputMessageList.ForOpenAI()

	return req
}

func NativeResponseToResponse(in *responses2.Response) *Response {
	return &Response{
		*in,
	}
}
