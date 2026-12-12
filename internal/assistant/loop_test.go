package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

func message(t *testing.T, raw string) anthropic.BetaMessage {
	t.Helper()
	var m anthropic.BetaMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("message: %v", err)
	}
	return m
}

// scripted is a fake Claude that answers each call with the next reply and
// records what it was sent.
type scripted struct {
	t       *testing.T
	replies []string
	sent    []anthropic.BetaMessageNewParams
}

func (s *scripted) model(_ context.Context, p anthropic.BetaMessageNewParams, ev TextEvents) (anthropic.BetaMessage, error) {
	s.sent = append(s.sent, p)
	m := message(s.t, s.replies[len(s.sent)-1])
	for i, block := range m.Content {
		if block.Type == "text" {
			ev.Start(i)
			ev.Delta(i, block.Text)
			ev.End(i)
		}
	}
	return m, nil
}

const toolReply = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5",
 "stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5},
 "content":[{"type":"tool_use","id":"toolu_1","name":"find_order","input":{"query":"117899"}}]}`

const finalReply = `{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-5-5",
 "stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":7},
 "content":[{"type":"text","text":"Order 117899 is in batch B-7."}]}`

func newTurn(out *bytes.Buffer, saved *[]Saved, can func(string) bool) Turn {
	return Turn{
		Context:  "Today is Monday.",
		Question: "Which batch is 117899 in?",
		Can:      can,
		Out:      NewStream(out),
		Save:     func(s Saved) error { *saved = append(*saved, s); return nil },
	}
}

func findOrderTool(ran *bool) Tool {
	return Tool{Name: "find_order", Permission: "order:read",
		Properties: map[string]any{"query": map[string]any{"type": "string"}},
		Run: func(_ context.Context, input json.RawMessage) (any, error) {
			*ran = true
			return map[string]any{"order": "T3DPS-117899", "batch": "B-7"}, nil
		}}
}

func TestRunLooksUpThenAnswers(t *testing.T) {
	fake := &scripted{t: t, replies: []string{toolReply, finalReply}}
	ran := false
	agent := Agent{Model: fake.model, System: "sys", Tools: []Tool{findOrderTool(&ran)},
		ModelID: DefaultModel, MaxTokens: 1000}
	var out bytes.Buffer
	var saved []Saved
	if err := agent.Run(context.Background(), newTurn(&out, &saved, func(string) bool { return true })); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the lookup did not run")
	}
	if len(fake.sent) != 2 {
		t.Fatalf("Claude was called %d times, want 2", len(fake.sent))
	}
	// The second call carries question, tool call and tool result.
	if got := len(fake.sent[1].Messages); got != 3 {
		t.Fatalf("second call sent %d messages, want 3", got)
	}
	// question, tool call, tool result, answer
	roles := []string{}
	for _, s := range saved {
		roles = append(roles, s.Role)
	}
	if strings.Join(roles, ",") != "user,assistant,user,assistant" {
		t.Fatalf("saved roles %v", roles)
	}
	if len(saved[1].ToolCalls) != 1 || saved[1].ToolCalls[0].Name != "find_order" {
		t.Fatalf("tool call not recorded: %+v", saved[1].ToolCalls)
	}
	stream := out.String()
	for _, want := range []string{`"type":"start"`, `"type":"tool-input-available"`,
		`"type":"tool-output-available"`, `"delta":"Order 117899 is in batch B-7."`,
		`"type":"finish"`, "data: [DONE]"} {
		if !strings.Contains(stream, want) {
			t.Errorf("stream is missing %s:\n%s", want, stream)
		}
	}
}

func TestRunRefusesALookupTheRoleLacks(t *testing.T) {
	fake := &scripted{t: t, replies: []string{toolReply, finalReply}}
	ran := false
	agent := Agent{Model: fake.model, Tools: []Tool{findOrderTool(&ran)}, ModelID: DefaultModel, MaxTokens: 1000}
	var out bytes.Buffer
	var saved []Saved
	if err := agent.Run(context.Background(), newTurn(&out, &saved, func(string) bool { return false })); err != nil {
		t.Fatal(err)
	}
	if ran {
		t.Fatal("a lookup ran for a role without its permission")
	}
	if saved[1].ToolCalls[0].Error == "" || !strings.Contains(out.String(), "tool-output-error") {
		t.Fatal("the refusal was not recorded and streamed")
	}
}

func TestReplayedHistoryIsSentUnchanged(t *testing.T) {
	fake := &scripted{t: t, replies: []string{finalReply}}
	agent := Agent{Model: fake.model, ModelID: DefaultModel, MaxTokens: 1000}
	earlier := json.RawMessage(`{"role":"user","content":[{"type":"text","text":"hello"}]}`)
	answer := json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"hi"}]}`)
	var out bytes.Buffer
	var saved []Saved
	turn := newTurn(&out, &saved, func(string) bool { return true })
	turn.History = []json.RawMessage{earlier, answer}
	if err := agent.Run(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(fake.sent[0].Messages[:2])
	if err != nil {
		t.Fatal(err)
	}
	want := "[" + string(earlier) + "," + string(answer) + "]"
	if string(body) != want {
		t.Fatalf("history changed on replay:\n got %s\nwant %s", body, want)
	}
}

func TestUIMessagesShowQuestionsAndJoinRounds(t *testing.T) {
	var out bytes.Buffer
	var saved []Saved
	fake := &scripted{t: t, replies: []string{toolReply, finalReply}}
	ran := false
	agent := Agent{Model: fake.model, Tools: []Tool{findOrderTool(&ran)}, ModelID: DefaultModel, MaxTokens: 1000}
	if err := agent.Run(context.Background(), newTurn(&out, &saved, func(string) bool { return true })); err != nil {
		t.Fatal(err)
	}
	rows := make([]StoredMessage, 0, len(saved))
	for i, s := range saved {
		calls, _ := json.Marshal(s.ToolCalls)
		rows = append(rows, StoredMessage{ID: string(rune('a' + i)), Role: s.Role, Content: s.Content, ToolCalls: calls})
	}
	ui := UIMessages(rows)
	if len(ui) != 2 {
		t.Fatalf("got %d UI messages, want question + one reply: %+v", len(ui), ui)
	}
	if ui[0].Parts[0].Text != "Which batch is 117899 in?" {
		t.Fatalf("question shown as %q", ui[0].Parts[0].Text)
	}
	if len(ui[1].Parts) != 2 || ui[1].Parts[0].Type != "dynamic-tool" || ui[1].Parts[1].Type != "text" {
		t.Fatalf("reply parts %+v", ui[1].Parts)
	}
}

func TestTitle(t *testing.T) {
	if got := Title("  which batch is\n117899 in?"); got != "which batch is" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("word ", 30)
	if got := Title(long); len([]rune(got)) > 61 || !strings.HasSuffix(got, "…") {
		t.Fatalf("got %q", got)
	}
}
