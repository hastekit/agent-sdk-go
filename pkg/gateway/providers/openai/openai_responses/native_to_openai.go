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

// NativeResponseToResponse converts a native response to OpenAI's format, for
// serving OpenAI clients. It drops the phase the SDK puts on reasoning items
// (Claude progress updates), which OpenAI defines only on messages. in is not
// modified.
func NativeResponseToResponse(in *responses2.Response) *Response {
	out := *in
	out.Output = outputForOpenAI(in.Output)
	return &Response{out}
}

// NativeResponseChunkToResponseChunk is NativeResponseToResponse for a stream
// chunk: output_item.added, output_item.done and response.completed lose the
// phase on reasoning items. Other chunks pass through. in is not modified.
func NativeResponseChunkToResponseChunk(in *responses2.ResponseChunk) *ResponseChunk {
	out := *in

	switch {
	case in.OfOutputItemAdded != nil && reasoningWithPhase(in.OfOutputItemAdded.Item):
		item := *in.OfOutputItemAdded
		item.Item.Phase = ""
		out.OfOutputItemAdded = &item

	case in.OfOutputItemDone != nil && reasoningWithPhase(in.OfOutputItemDone.Item):
		item := *in.OfOutputItemDone
		item.Item.Phase = ""
		out.OfOutputItemDone = &item

	case in.OfResponseCompleted != nil:
		completed := *in.OfResponseCompleted
		completed.Response.Output = outputForOpenAI(in.OfResponseCompleted.Response.Output)
		out.OfResponseCompleted = &completed
	}

	return &ResponseChunk{out}
}

func reasoningWithPhase(item responses2.ChunkOutputItemData) bool {
	return item.Type == "reasoning" && item.Phase != ""
}

// outputForOpenAI returns output with Phase cleared on reasoning items,
// copying only what changes. Messages keep their phase.
func outputForOpenAI(output []responses2.OutputMessageUnion) []responses2.OutputMessageUnion {
	var out []responses2.OutputMessageUnion
	for i, item := range output {
		if item.OfReasoning == nil || item.OfReasoning.Phase == "" {
			if out != nil {
				out = append(out, item)
			}
			continue
		}
		if out == nil {
			out = append(make([]responses2.OutputMessageUnion, 0, len(output)), output[:i]...)
		}
		r := *item.OfReasoning
		r.Phase = ""
		out = append(out, responses2.OutputMessageUnion{OfReasoning: &r})
	}
	if out == nil {
		return output
	}
	return out
}
