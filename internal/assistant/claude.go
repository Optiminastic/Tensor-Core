package assistant

import (
	"context"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultModel is the Claude model the assistant answers with.
const DefaultModel = "claude-opus-5-5"

// ClaudeModel streams one reply from the Claude API, passing written text on
// as it arrives and returning the whole message once it ends.
func ClaudeModel(apiKey string) Model {
	client := anthropic.NewClient(option.WithAPIKey(apiKey))
	return func(ctx context.Context, p anthropic.BetaMessageNewParams, ev TextEvents) (anthropic.BetaMessage, error) {
		stream := client.Beta.Messages.NewStreaming(ctx, p)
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
