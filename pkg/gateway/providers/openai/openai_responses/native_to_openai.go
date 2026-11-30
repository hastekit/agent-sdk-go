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
	// Gemini's thought signatures are not part of OpenAI's format either; they
	// reach here when a conversation moves from Gemini to OpenAI.
	req.Input.OfInputMessageList = in.Input.OfInputMessageList.WithoutThoughtSignatures()

	return req
}

func NativeResponseToResponse(in *responses2.Response) *Response {
	return &Response{
		*in,
	}
}
