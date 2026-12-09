package sdk

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var providerToolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type nameSvc struct{}

func (*nameSvc) Send(_ context.Context, in lookupIn) (string, error) { return in.Query, nil }

func TestDefaultToolName(t *testing.T) {
	for in, want := range map[string]string{
		"main.getWeather":                        "getWeather",
		"github.com/acme/tools.Send":             "Send",
		"github.com/acme/agent-sdk-go.lookup":    "lookup",
		"github.com/acme/tools.(*Svc).Send-fm":   "Svc_Send",
		"github.com/acme/tools.Svc.Send-fm":      "Svc_Send",
		"main.main.func1":                        "main_func1",
		"github.com/acme/tools.Fetch[...]":       "Fetch",
		"github.com/acme/tools.Fetch[...].func2": "Fetch_func2",
	} {
		got := defaultToolName(in)
		assert.Equal(t, want, got, in)
		assert.Regexp(t, providerToolName, got, in)
	}
}

// Names that lose information (non-ASCII replaced, too long, or nothing
// left) get a hash of the full runtime name, so they stay distinct.
func TestDefaultToolNameKeepsLossyNamesDistinct(t *testing.T) {
	names := map[string]string{}
	for _, in := range []string{
		"main.获取天气",
		"main.查询订单",
		"main.getWeather天气",
		"main.getWeather气候",
		"main." + strings.Repeat("x", 100) + "a",
		"main." + strings.Repeat("x", 100) + "b",
		"",
	} {
		got := defaultToolName(in)
		assert.Regexp(t, providerToolName, got, in)
		if other, ok := names[got]; ok {
			t.Fatalf("%q and %q both became %q", in, other, got)
		}
		names[got] = in
	}
	assert.Regexp(t, `^getWeather_[0-9a-f]{8}$`, defaultToolName("main.getWeather天气"))
	assert.Equal(t, "getWeather", defaultToolName("main.getWeather"), "an ASCII name is left alone")
}

// Tools defined outside package main used to get names like
// "com/hastekit/agent-sdk-go.lookup", which every provider rejects.
func TestNewToolDerivesAValidName(t *testing.T) {
	assert.Equal(t, "lookup", NewTool(lookup).GetToolDescriptor().ToolUnion.OfFunction.Name)

	svc := &nameSvc{}
	assert.Equal(t, "nameSvc_Send", NewTool(svc.Send).GetToolDescriptor().ToolUnion.OfFunction.Name)

	closure := NewTool(func(_ context.Context, in lookupIn) (string, error) { return in.Query, nil })
	assert.Regexp(t, providerToolName, closure.GetToolDescriptor().ToolUnion.OfFunction.Name)

	assert.Equal(t, "custom", NewTool(lookup, WithName("custom")).GetToolDescriptor().ToolUnion.OfFunction.Name)

	background := NewBackgroundTool(func(_ context.Context, in lookupIn, _ ProgressReporter) (string, error) { return in.Query, nil })
	assert.Regexp(t, providerToolName, background.GetToolDescriptor().ToolUnion.OfFunction.Name, "background tools derive names the same way")
}
