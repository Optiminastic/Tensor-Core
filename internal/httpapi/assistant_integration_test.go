package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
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
	seeded := seedOrder(t, store, 9302, []map[string]any{{"sku": "DNP-RED", "quantity": 1}})
	var seededNumber string
	_ = store.Pool.QueryRow(context.Background(),
		`UPDATE orders SET brand_slug = 'gifting' WHERE id = $1 RETURNING order_number`, seeded).Scan(&seededNumber)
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
		"recent_orders":           `{"from":"2000-01-01","to":"2100-01-01","limit":5}`,
		"orders_with_product":     `{"query":"DNP-RED","days":365}`,
		"list_recovery_contacts":  `{"from":"2026-12-07","to":"2026-12-13"}`,
		"prepare_model_file":      `{"order":"` + seededNumber + `"}`,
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
	got, err := s.assistantOrdersWithProduct(context.Background(), json.RawMessage(`{"query":"dnp-red","days":365}`))
	if err != nil || got.(map[string]any)["total_lines"].(int) < 1 {
		t.Errorf("orders_with_product did not find the DNP-RED line: %v %v", got, err)
	}
	if _, err := s.assistantFindOrder(context.Background(), json.RawMessage(`{"query":"  "}`)); err == nil {
		t.Error("a blank search was allowed")
	}
}

// A Generate 3MF click only confirms a proposal in the person's own chat.
func TestIntegrationAssistantConfirmNeedsAProposal(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	orderID := seedOrder(t, store, 9303, []map[string]any{{"sku": "DNP-RED", "quantity": 1}})
	var number string
	_ = store.Pool.QueryRow(context.Background(),
		`UPDATE orders SET brand_slug = 'gifting' WHERE id = $1 RETURNING order_number`, orderID).Scan(&number)
	minter := newTokenMinter(t)
	router := assistantServer(t, store, auth.NewGuards(minter.verifier, "")).Router()
	alice := tokenFor(t, minter, auth.RoleAdmin, "usr_alice")
	bob := tokenFor(t, minter, auth.RoleAdmin, "usr_bob")

	rr := doJSON(router, http.MethodPost, "/assistant/conversations", alice, map[string]any{"brand_slug": "gifting"})
	var conv struct {
		ID uuid.UUID `json:"id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &conv)
	calls, _ := json.Marshal([]assistant.ToolCall{
		{ID: "tu_ok", Name: buildModelFileTool, Output: map[string]any{
			"order_number": number, "brand": "gifting", "can_build": true, "needs_confirmation": true}},
		{ID: "tu_no", Name: buildModelFileTool, Output: map[string]any{"order_number": number, "can_build": false}},
		{ID: "tu_lookup", Name: "find_order", Output: map[string]any{"order_number": number}},
	})
	if err := store.Q.InsertAssistantMessage(context.Background(), gen.InsertAssistantMessageParams{
		ID: uuid.New(), ConversationID: conv.ID, Role: "user",
		Content: []byte(`{"role":"user","content":[]}`), ToolCalls: calls,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	path := "/assistant/conversations/" + conv.ID.String() + "/actions"
	cases := []struct {
		name  string
		token string
		call  string
		want  []int
	}{
		{"someone else's chat", bob, "tu_ok", []int{http.StatusNotFound}},
		{"no such step", alice, "tu_missing", []int{http.StatusNotFound}},
		{"a lookup, not a proposal", alice, "tu_lookup", []int{http.StatusNotFound}},
		{"nothing to build", alice, "tu_no", []int{http.StatusUnprocessableEntity}},
		// The test server has no build queue, and the test registry may not
		// know DNP: either refusal shows the proposal was found and re-checked.
		{"a real proposal", alice, "tu_ok", []int{http.StatusConflict, http.StatusUnprocessableEntity}},
	}
	for _, c := range cases {
		rr := doJSON(router, http.MethodPost, path, c.token, map[string]any{"tool_call_id": c.call})
		if !slices.Contains(c.want, rr.Code) {
			t.Errorf("%s = %d %s, want %v", c.name, rr.Code, rr.Body.String(), c.want)
		}
	}
}
