package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db"
)

func assistantServer(t *testing.T, store *db.Store, guards *auth.Guards) *Server {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(),
		`TRUNCATE assistant_conversations CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	cfg := config.Settings{Environment: "development", AuthAudience: "tensor-core",
		CORSOrigins: []string{"http://localhost:3001"}}
	return NewServer(cfg, store, guards, nil)
}

func TestIntegrationAssistantChatsArePrivate(t *testing.T) {
	store := setupStore(t)
	minter := newTokenMinter(t)
	router := assistantServer(t, store, auth.NewGuards(minter.verifier, "")).Router()
	alice := tokenFor(t, minter, auth.RoleAdmin, "usr_alice")
	bob := tokenFor(t, minter, auth.RoleOperator, "usr_bob")

	rr := doJSON(router, http.MethodPost, "/assistant/conversations", alice, map[string]any{"brand_slug": "gifting"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rr.Code, rr.Body.String())
	}
	var conv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &conv)

	rr = doJSON(router, http.MethodGet, "/assistant/conversations", bob, nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), conv.ID) {
		t.Fatalf("bob's list shows alice's chat: %d %s", rr.Code, rr.Body.String())
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rr = doJSON(router, method, "/assistant/conversations/"+conv.ID, bob, nil)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("bob %s alice's chat = %d", method, rr.Code)
		}
	}
	rr = doJSON(router, http.MethodPatch, "/assistant/conversations/"+conv.ID, alice, map[string]any{"title": "Batches"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("rename = %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(router, http.MethodGet, "/assistant/conversations", alice, nil)
	if !strings.Contains(rr.Body.String(), `"title":"Batches"`) {
		t.Fatalf("alice's list = %s", rr.Body.String())
	}
	// No API key on this server: the question is refused with a reason.
	rr = doJSON(router, http.MethodPost, "/assistant/conversations/"+conv.ID+"/messages", alice, map[string]any{"question": "hi"})
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "ANTHROPIC_API_KEY") {
		t.Fatalf("no key = %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(router, http.MethodDelete, "/assistant/conversations/"+conv.ID, alice, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rr.Code)
	}
	rr = doJSON(router, http.MethodGet, "/assistant/conversations/"+conv.ID, alice, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("deleted chat still opens: %d", rr.Code)
	}
}

func TestIntegrationAssistantAnswersAndKeepsTheConversation(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	orderID := seedOrder(t, store, 9301, []map[string]any{{"sku": "DNP-BLU", "quantity": 1, "product_name": "Dual Name Plank"}})
	var number string
	_ = store.Pool.QueryRow(context.Background(), `SELECT order_number FROM orders WHERE id = $1`, orderID).Scan(&number)

	minter := newTokenMinter(t)
	s := assistantServer(t, store, auth.NewGuards(minter.verifier, ""))
	calls := 0
	s.assistantModel = func(_ context.Context, p anthropic.BetaMessageNewParams, ev assistant.TextEvents) (anthropic.BetaMessage, error) {
		calls++
		raw := `{"id":"m1","type":"message","role":"assistant","model":"x","stop_reason":"tool_use",
			"usage":{"input_tokens":1,"output_tokens":1},
			"content":[{"type":"tool_use","id":"tu1","name":"find_order","input":{"query":"` + number + `"}}]}`
		if calls > 1 {
			raw = `{"id":"m2","type":"message","role":"assistant","model":"x","stop_reason":"end_turn",
				"usage":{"input_tokens":1,"output_tokens":1},"content":[{"type":"text","text":"Found it."}]}`
			ev.Start(0)
			ev.Delta(0, "Found it.")
			ev.End(0)
		}
		var m anthropic.BetaMessage
		err := json.Unmarshal([]byte(raw), &m)
		return m, err
	}
	router := s.Router()
	token := tokenFor(t, minter, auth.RoleAdmin, "usr_alice")

	rr := doJSON(router, http.MethodPost, "/assistant/conversations", token, map[string]any{"brand_slug": "gifting"})
	var conv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &conv)

	rr = doJSON(router, http.MethodPost, "/assistant/conversations/"+conv.ID+"/messages", token,
		map[string]any{"question": "Which batch is " + number + " in?"})
	if rr.Code != http.StatusOK || rr.Header().Get(assistant.StreamHeader) != "v1" {
		t.Fatalf("ask = %d %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "tool-output-available") || !strings.Contains(body, number) ||
		!strings.Contains(body, "Found it.") {
		t.Fatalf("stream did not carry the lookup and the answer:\n%s", body)
	}

	rr = doJSON(router, http.MethodGet, "/assistant/conversations/"+conv.ID, token, nil)
	var got struct {
		Conversation struct {
			Title string `json:"title"`
		} `json:"conversation"`
		Messages []assistant.UIMessage `json:"messages"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v %s", err, rr.Body.String())
	}
	if !strings.HasPrefix(got.Conversation.Title, "Which batch is") {
		t.Fatalf("title = %q", got.Conversation.Title)
	}
	if len(got.Messages) != 2 || got.Messages[1].Parts[0].Type != "dynamic-tool" {
		t.Fatalf("messages = %+v", got.Messages)
	}
}

// Every lookup's SQL runs against the real schema.
func TestIntegrationAssistantLookupsRun(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	_ = seedOrder(t, store, 9302, []map[string]any{{"sku": "DNP-RED", "quantity": 1}})
	minter := newTokenMinter(t)
	s := assistantServer(t, store, auth.NewGuards(minter.verifier, ""))
	inputs := map[string]string{
		"find_order":              `{"query":"9302"}`,
		"find_job":                `{"query":"JOB"}`,
		"find_batch":              `{"query":"B"}`,
		"recent_batches":          `{"status":""}`,
		"list_machines":           `{}`,
		"production_summary":      `{}`,
		"count_recovery_contacts": `{"from":"2026-12-07","to":"2026-12-13"}`,
		"find_registry_product":   `{"query":"DNP"}`,
	}
	for _, tool := range s.assistantTools("gifting") {
		input, ok := inputs[tool.Name]
		if !ok {
			continue // abandoned_checkouts reads Shopify, not the database
		}
		if _, err := tool.Run(context.Background(), json.RawMessage(input)); err != nil {
			t.Errorf("%s: %v", tool.Name, err)
		}
	}
	if _, err := s.assistantFindOrder(context.Background(), json.RawMessage(`{"query":"  "}`)); err == nil {
		t.Error("a blank search was allowed")
	}
}
