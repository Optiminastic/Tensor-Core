package assistant

import (
	"context"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultModel is the Claude model the assistant answers with on the Claude API.
const DefaultModel = "claude-opus-5-5"

// DefaultOpenRouterModel is the model used through OpenRouter.
const DefaultOpenRouterModel = "anthropic/claude-sonnet-5.5"

// openRouterBase is OpenRouter's Anthropic-compatible endpoint. The SDK adds
// /v1/messages itself, so the base carries no /v1.
const openRouterBase = "https://openrouter.ai/api"

// Connection says where the assistant's requests go. An Anthropic key wins
// over an OpenRouter key; with neither there is no assistant.
type Connection struct {
	AnthropicKey  string
	OpenRouterKey string
	// Model overrides the default model for whichever service is used.
	Model string
}

// NewModel returns the streaming model for the connection and the model id
// to ask for, or a nil Model when no key is configured.
func NewModel(c Connection) (Model, string) {
	switch {
	case c.AnthropicKey != "":
		client := anthropic.NewClient(option.WithAPIKey(c.AnthropicKey))
		return streamWith(client, false), pick(c.Model, DefaultModel)
	case c.OpenRouterKey != "":
		client := anthropic.NewClient(
			option.WithBaseURL(openRouterBase),
			option.WithAuthToken(c.OpenRouterKey),
			// The Claude API key from the environment must never ride along.
			option.WithHeaderDel("x-api-key"),
		)
		return streamWith(client, true), pick(c.Model, DefaultOpenRouterModel)
	}
	return nil, ""
}

func pick(override, fallback string) string {
	if override != "" {
		return override
	}
	return fallback
}

// streamWith streams one reply, passing written text on as it arrives and
// returning the whole message once it ends. Through OpenRouter the Claude
// API's refusal fallback is left off: OpenRouter's "fallbacks" field is a
// different shape (a list of models), and it adds beta headers itself.
func streamWith(client anthropic.Client, openRouter bool) Model {
	return func(ctx context.Context, p anthropic.BetaMessageNewParams, ev TextEvents) (anthropic.BetaMessage, error) {
		var opts []option.RequestOption
		if openRouter {
			p.Betas = nil
			p.Fallbacks = anthropic.BetaFallbacksParamUnion{}
			opts = append(opts, option.WithQueryDel("beta"))
		}
		stream := client.Beta.Messages.NewStreaming(ctx, p, opts...)
		defer func() { _ = stream.Close() }()

		var msg anthropic.BetaMessage
		text := map[int]bool{}
		for stream.Next() {
			event := stream.Current()
			if err := msg.Accumulate(event); err != nil {
				return msg, err
			}
			switch e := event.AsAny().(type) {
			case anthropic.BetaRawContentBlockStartEvent:
				if e.ContentBlock.Type == "text" {
					text[int(e.Index)] = true
					ev.Start(int(e.Index))
				}
			case anthropic.BetaRawContentBlockDeltaEvent:
				if d, ok := e.Delta.AsAny().(anthropic.BetaTextDelta); ok {
					ev.Delta(int(e.Index), d.Text)
				}
			case anthropic.BetaRawContentBlockStopEvent:
				if text[int(e.Index)] {
					ev.End(int(e.Index))
				}
			}
		}
		return msg, stream.Err()
	}
}
