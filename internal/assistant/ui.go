package assistant

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// StoredMessage is one saved message, as the database returns it.
type StoredMessage struct {
	ID        string
	Role      string
	Content   json.RawMessage
	ToolCalls json.RawMessage
}

// UIMessage is the AI SDK's message shape, so a reopened conversation renders
// with the same components as one being streamed.
type UIMessage struct {
	ID    string   `json:"id"`
	Role  string   `json:"role"`
	Parts []UIPart `json:"parts"`
}

// UIPart is a text part or a "dynamic-tool" part (one lookup).
type UIPart struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	State      string          `json:"state,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     any             `json:"output,omitempty"`
	ErrorText  string          `json:"errorText,omitempty"`
}

type storedBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type storedContent struct {
	Content []storedBlock `json:"content"`
}

// UIMessages turns a stored conversation into what the chat page draws.
//
// A user message is shown as its question only: the first text block is the
// context note ("Today is…") and messages made of tool results are Claude's
// working, not something anybody typed. Consecutive assistant messages - one
// per round of lookups - are joined into one reply, as they streamed.
func UIMessages(rows []StoredMessage) []UIMessage {
	var out []UIMessage
	for _, row := range rows {
		var content storedContent
		if json.Unmarshal(row.Content, &content) != nil {
			continue
		}
		switch row.Role {
		case "user":
			question := questionText(content.Content)
			if question == "" {
				continue
			}
			out = append(out, UIMessage{ID: row.ID, Role: "user",
				Parts: []UIPart{{Type: "text", Text: question}}})
		case "assistant":
			parts := assistantParts(content.Content, row.ToolCalls)
			if len(parts) == 0 {
				continue
			}
			if n := len(out); n > 0 && out[n-1].Role == "assistant" {
				out[n-1].Parts = append(out[n-1].Parts, parts...)
				continue
			}
			out = append(out, UIMessage{ID: row.ID, Role: "assistant", Parts: parts})
		}
	}
	if out == nil {
		out = []UIMessage{}
	}
	return out
}

func questionText(blocks []storedBlock) string {
	texts := 0
	last := ""
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return ""
		case "text":
			texts++
			last = b.Text
		}
	}
	if texts == 0 {
		return ""
	}
	return last
}

func assistantParts(blocks []storedBlock, rawCalls json.RawMessage) []UIPart {
	var calls []ToolCall
	_ = json.Unmarshal(rawCalls, &calls)
	byID := make(map[string]ToolCall, len(calls))
	for _, call := range calls {
		byID[call.ID] = call
	}
	var parts []UIPart
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				parts = append(parts, UIPart{Type: "text", Text: b.Text})
			}
		case "tool_use":
			part := UIPart{Type: "dynamic-tool", ToolCallID: b.ID, ToolName: b.Name,
				Input: b.Input, State: "output-available"}
			if call, ok := byID[b.ID]; ok {
				if call.Error != "" {
					part.State, part.ErrorText = "output-error", call.Error
				} else {
					part.Output = call.Output
				}
			}
			if part.Input == nil {
				part.Input = json.RawMessage(`{}`)
			}
			parts = append(parts, part)
		}
	}
	return parts
}

// Title makes a chat's name from its first question: the first line, cut to
// 60 characters at a word.
func Title(question string) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(question), "\n", 2)[0])
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) <= 60 {
		return line
	}
	runes := []rune(line)[:60]
	cut := string(runes)
	if i := strings.LastIndex(cut, " "); i > 30 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}
