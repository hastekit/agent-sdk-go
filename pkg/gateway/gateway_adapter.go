package gateway

// InternalLLMGateway is the in-process gateway an LLMClient sends through.
type InternalLLMGateway = LLMGateway

// NewInternalLLMGateway returns gw as an LLMGatewayAdapter.
func NewInternalLLMGateway(gw *LLMGateway) *InternalLLMGateway { return gw }
