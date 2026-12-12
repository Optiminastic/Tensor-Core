package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
	"github.com/google/uuid"
)

// MaxToolRounds bounds how many times one question may go back to Claude
// with lookup results. A real question needs two or three ("find the order",
// "now its jobs"); eight is room for a hard one without a loop that never ends.
const MaxToolRounds = 8

// Tool is one read-only lookup the assistant may make.
type Tool struct {
	Name        string
	Description string
	// Permission the asking user must hold. The assistant can never see more
	// than its user can on the dashboard.
	Permission string
	Properties map[string]any
	Required   []string
	Run        func(ctx context.Context, input json.RawMessage) (any, error)
}

// ToolCall is the readable record of one lookup, stored beside the message.
type ToolCall struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input"`
	Output     any             `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	DurationMS int64           `json:"duration_ms"`
}

// Saved is one message as it is written to the database.
type Saved struct {
	Role      string
	Content   json.RawMessage
	ToolCalls []ToolCall
	TokensIn  *int32
	TokensOut *int32
}

// TextEvents receive the written answer as Claude streams it.
type TextEvents struct {
	Start func(index int)
	Delta func(index int, text string)
	End   func(index int)
}

// Model makes one call to Claude and returns the whole message. The real one
// streams (claude.go); tests pass a fake.
type Model func(ctx context.Context, p anthropic.BetaMessageNewParams, ev TextEvents) (anthropic.BetaMessage, error)

// Agent answers questions with a fixed system prompt and tool set.
type Agent struct {
	Model  Model
	System string
	Tools  []Tool
	// ModelID is the Claude model; MaxTokens bounds one reply.
	ModelID   string
	MaxTokens int64
}

// Turn is one question in a conversation.
type Turn struct {
	// History is every earlier message, exactly as stored.
	History []json.RawMessage
	// Context is a short note sent with the question ("today is…, brand is…")
	// - with the question rather than in the system prompt, which must not
	// change between requests or the prompt cache is lost.
	Context  string
	Question string
	Can      func(permission string) bool
	Out      *Stream
	Save     func(Saved) error
}

// Run answers one question: it streams the reply to Out and saves every
// message through Save as it goes, so a dropped connection loses nothing that
// was already said.
func (a Agent) Run(ctx context.Context, t Turn) error {
	messages := make([]anthropic.BetaMessageParam, 0, len(t.History)+2)
	for _, raw := range t.History {
		messages = append(messages, param.Override[anthropic.BetaMessageParam](raw))
	}

	question := anthropic.NewBetaUserMessage(
		anthropic.NewBetaTextBlock(t.Context),
		anthropic.NewBetaTextBlock(t.Question),
	)
	if err := a.save(t, "user", question, nil, nil); err != nil {
		return err
	}
	messages = append(messages, question)

	t.Out.Start(uuid.NewString())
	for round := 0; round < MaxToolRounds; round++ {
		t.Out.StartStep()
		msg, err := a.Model(ctx, a.params(messages), a.textEvents(t.Out))
		if err != nil {
			t.Out.Error(friendlyError(err))
			t.Out.Finish()
			return err
		}
		reply := msg.ToParam()
		messages = append(messages, reply)

		if msg.StopReason == anthropic.BetaStopReasonRefusal {
			_ = a.save(t, "assistant", reply, nil, &msg.Usage)
			t.Out.Error("Claude declined to answer that. Try asking it differently.")
			t.Out.Finish()
			return nil
		}

		calls, results := a.runTools(ctx, t, msg)
		if err := a.save(t, "assistant", reply, calls, &msg.Usage); err != nil {
			return err
		}
		t.Out.FinishStep()
		if msg.StopReason != anthropic.BetaStopReasonToolUse || len(results) == 0 {
			t.Out.Finish()
			return nil
		}

		toolTurn := anthropic.NewBetaUserMessage(results...)
		if err := a.save(t, "user", toolTurn, nil, nil); err != nil {
			return err
		}
		messages = append(messages, toolTurn)
	}
	t.Out.Error("That needed more lookups than one question is allowed. Ask about one thing at a time.")
	t.Out.Finish()
	return nil
}

func (a Agent) params(messages []anthropic.BetaMessageParam) anthropic.BetaMessageNewParams {
	tools := make([]anthropic.BetaToolUnionParam, 0, len(a.Tools))
	for _, tool := range a.Tools {
		def := anthropic.BetaToolParam{
			Name:        tool.Name,
			Description: anthropic.String(tool.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties: tool.Properties,
				Required:   tool.Required,
			},
		}
		tools = append(tools, anthropic.BetaToolUnionParam{OfTool: &def})
	}
	return anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(a.ModelID),
		MaxTokens: a.MaxTokens,
		System: []anthropic.BetaTextBlockParam{{
			Text:         a.System,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		}},
		Tools:    tools,
		Messages: messages,
		// Caches the conversation so far, so each follow-up question re-reads
		// the history at a tenth of the price.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffortMedium},
		// A request Claude declines is answered by another model in the same
		// call rather than coming back empty.
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
	}
}

// textEvents turns Claude's content-block indexes into text part ids.
func (a Agent) textEvents(out *Stream) TextEvents {
	id := func(index int) string { return fmt.Sprintf("text-%d", index) }
	return TextEvents{
		Start: func(index int) { out.TextStart(id(index)) },
		Delta: func(index int, text string) { out.TextDelta(id(index), text) },
		End:   func(index int) { out.TextEnd(id(index)) },
	}
}

// runTools runs every lookup Claude asked for in one reply. All their results
// go back together in one message, which is what lets Claude ask for several
// at once.
func (a Agent) runTools(ctx context.Context, t Turn, msg anthropic.BetaMessage) ([]ToolCall, []anthropic.BetaContentBlockParamUnion) {
	var calls []ToolCall
	var results []anthropic.BetaContentBlockParamUnion
	for _, block := range msg.Content {
		use, ok := block.AsAny().(anthropic.BetaToolUseBlock)
		if !ok {
			continue
		}
		input := json.RawMessage(use.JSON.Input.Raw())
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		t.Out.ToolInput(use.ID, use.Name, input)

		started := time.Now()
		output, err := a.runTool(ctx, t, use.Name, input)
		call := ToolCall{ID: use.ID, Name: use.Name, Input: input,
			DurationMS: time.Since(started).Milliseconds()}
		if err != nil {
			call.Error = err.Error()
			t.Out.ToolError(use.ID, call.Error)
			results = append(results, anthropic.NewBetaToolResultBlock(use.ID, call.Error, true))
		} else {
			call.Output = output
			t.Out.ToolOutput(use.ID, output)
			body, marshalErr := json.Marshal(output)
			if marshalErr != nil {
				body = []byte(`{"error":"the result could not be encoded"}`)
			}
			results = append(results, anthropic.NewBetaToolResultBlock(use.ID, string(body), false))
		}
		calls = append(calls, call)
	}
	return calls, results
}

// ErrNotAllowed is a lookup the asking user's role may not make.
var ErrNotAllowed = errors.New("not allowed")

func (a Agent) runTool(ctx context.Context, t Turn, name string, input json.RawMessage) (any, error) {
	for _, tool := range a.Tools {
		if tool.Name != name {
			continue
		}
		if tool.Permission != "" && !t.Can(tool.Permission) {
			return nil, fmt.Errorf("%w: this person's role does not include %s, so this lookup was refused - tell them so", ErrNotAllowed, tool.Permission)
		}
		return tool.Run(ctx, input)
	}
	return nil, fmt.Errorf("there is no tool called %q", name)
}

func (a Agent) save(t Turn, role string, msg anthropic.BetaMessageParam, calls []ToolCall, usage *anthropic.BetaUsage) error {
	content, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	s := Saved{Role: role, Content: content, ToolCalls: calls}
	if usage != nil {
		in := int32(usage.InputTokens + usage.CacheReadInputTokens + usage.CacheCreationInputTokens)
		out := int32(usage.OutputTokens)
		s.TokensIn, s.TokensOut = &in, &out
	}
	return t.Save(s)
}

// friendlyError is the sentence shown when Claude could not be reached. The
// detail goes to the log; the warehouse needs to know what to do next.
func friendlyError(err error) string {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401, 403:
			return "The assistant's API key was refused. Ask an admin to check ANTHROPIC_API_KEY."
		case 429:
			return "The assistant is busy right now. Try again in a minute."
		case 529, 503:
			return "Claude is overloaded right now. Try again in a minute."
		}
	}
	if errors.Is(err, context.Canceled) {
		return "Stopped."
	}
	return "The assistant could not answer just now. Try again."
}
