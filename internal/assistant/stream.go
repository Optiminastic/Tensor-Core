// Package assistant is the Tensor Assistant: a chat where the warehouse asks
// questions about orders, jobs, batches and the win-back agent, answered by
// Claude using read-only lookups into Tensor.
//
// The package owns the conversation loop and the wire format the chat page
// reads. The lookups themselves live with the handlers (internal/httpapi),
// which already hold the store and the Shopify client.
package assistant

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// StreamHeader is the header the AI SDK's chat hook checks before reading a
// response as a UI message stream.
const StreamHeader = "x-vercel-ai-ui-message-stream"

// Stream writes the AI SDK "UI message stream": server-sent events, one JSON
// chunk each, ending with [DONE]. The chat page reads it with useChat, so the
// only AI code in the frontend is the hook that draws what arrives here.
type Stream struct {
	w     io.Writer
	flush func()
	err   error
}

// NewStream wraps a response writer. Flushing after every chunk is what makes
// the answer appear word by word instead of all at the end.
func NewStream(w io.Writer) *Stream {
	s := &Stream{w: w, flush: func() {}}
	if f, ok := w.(http.Flusher); ok {
		s.flush = f.Flush
	}
	return s
}

// Err is the first write error, if the reader went away.
func (s *Stream) Err() error { return s.err }

func (s *Stream) send(chunk map[string]any) {
	if s.err != nil {
		return
	}
	b, err := json.Marshal(chunk)
	if err != nil {
		s.err = err
		return
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", b); err != nil {
		s.err = err
		return
	}
	s.flush()
}

// Start opens the assistant's reply.
func (s *Stream) Start(messageID string) {
	s.send(map[string]any{"type": "start", "messageId": messageID})
}

// StartStep and FinishStep bracket one call to Claude; a reply that used tools
// has several.
func (s *Stream) StartStep()  { s.send(map[string]any{"type": "start-step"}) }
func (s *Stream) FinishStep() { s.send(map[string]any{"type": "finish-step"}) }

// TextStart, TextDelta and TextEnd carry one block of the written answer.
func (s *Stream) TextStart(id string) { s.send(map[string]any{"type": "text-start", "id": id}) }
func (s *Stream) TextDelta(id, delta string) {
	s.send(map[string]any{"type": "text-delta", "id": id, "delta": delta})
}
func (s *Stream) TextEnd(id string) { s.send(map[string]any{"type": "text-end", "id": id}) }

// ToolInput announces a lookup before it runs, so the page can show
// "Looking up order 117899" while it does.
func (s *Stream) ToolInput(callID, name string, input json.RawMessage) {
	s.send(map[string]any{"type": "tool-input-available", "toolCallId": callID,
		"toolName": name, "input": input, "dynamic": true})
}

// ToolOutput is what the lookup found.
func (s *Stream) ToolOutput(callID string, output any) {
	s.send(map[string]any{"type": "tool-output-available", "toolCallId": callID,
		"output": output, "dynamic": true})
}

// ToolError is a lookup that failed or was refused.
func (s *Stream) ToolError(callID, text string) {
	s.send(map[string]any{"type": "tool-output-error", "toolCallId": callID,
		"errorText": text, "dynamic": true})
}

// Error ends the reply with a sentence the page shows in place of an answer.
func (s *Stream) Error(text string) { s.send(map[string]any{"type": "error", "errorText": text}) }

// Finish closes the reply and the stream.
func (s *Stream) Finish() {
	s.send(map[string]any{"type": "finish"})
	if s.err == nil {
		if _, err := io.WriteString(s.w, "data: [DONE]\n\n"); err != nil {
			s.err = err
			return
		}
		s.flush()
	}
}
