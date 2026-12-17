// Package typesafe is TypeSafe AI's provider: the Jev decision models, served
// by the System One API. It answers decision requests only.
package typesafe

import (
	"bytes"
	"context"
	"net/http"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/base"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/typesafe/typesafe_decisions"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

type ClientOptions struct {
	// https://api.typesafe.ai, or https://api.us.typesafe.ai for US-only
	// processing.
	BaseURL string
	ApiKey  string
	Headers map[string]string

	// HTTPClient allows callers to configure timeouts and transports.
	HTTPClient *http.Client
}

type Client struct {
	*base.BaseProvider
	opts *ClientOptions
}

func NewClient(opts *ClientOptions) *Client {
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	if opts.BaseURL == "" {
		opts.BaseURL = "https://api.typesafe.ai"
	}
	return &Client{opts: opts}
}

// NewDecision asks a Jev model typed questions about an input.
func (c *Client) NewDecision(ctx context.Context, in *decisions.Request) (*decisions.Response, error) {
	var converter typesafe_decisions.Converter
	tsRequest, err := converter.NativeRequestToRequest(in)
	if err != nil {
		return nil, err
	}
	payload, err := sonic.Marshal(tsRequest)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opts.BaseURL+"/v1/systemone", bytes.NewBuffer(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.opts.ApiKey)
	for k, v := range c.opts.Headers {
		req.Header.Set(k, v)
	}

	res, err := c.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, base.ParseErrorResponse(res)
	}

	var tsResponse typesafe_decisions.Response
	if err := utils.DecodeJSON(res.Body, &tsResponse); err != nil {
		return nil, err
	}
	return converter.ToNativeResponse(&tsResponse), nil
}
