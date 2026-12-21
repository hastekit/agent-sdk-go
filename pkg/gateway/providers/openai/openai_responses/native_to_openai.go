package openai_responses

import (
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

func NativeRequestToRequest(in *responses2.Request) *Request {
	req := &Request{
		*responses2.UnsignedReasoningAsText(responses2.WithoutSDKFields(in)),
	}

	req.ExtraFields = nil
	moveInstructionsToInput(&req.Request)

	return req
}

// moveInstructionsToInput sends the system prompt as the first input message.
// From GPT-6.2 on, OpenAI never caches the top-level instructions field.
func moveInstructionsToInput(req *responses2.Request) {
	instructions := req.Instructions
	req.Instructions = nil
	if instructions == nil || *instructions == "" {
		return
	}

	inputMessageList := responses2.InputMessageList{easyMessage(constants.RoleDeveloper, instructions)}
	if req.Input.OfString != nil {
		inputMessageList = append(inputMessageList, easyMessage(constants.RoleUser, req.Input.OfString))
	}
	req.Input = responses2.InputUnion{
		OfInputMessageList: append(inputMessageList, req.Input.OfInputMessageList...),
	}
}

func easyMessage(role constants.Role, text *string) responses2.InputMessageUnion {
	return responses2.InputMessageUnion{OfEasyInput: &responses2.EasyMessage{
		Role:    role,
		Content: responses2.EasyInputContentUnion{OfString: text},
	}}
}

func NativeResponseToResponse(in *responses2.Response) *Response {
	return &Response{
		*in,
	}
}
