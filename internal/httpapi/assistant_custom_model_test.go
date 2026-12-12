package httpapi

// A custom 3MF from the assistant: an order's item with some values changed
// keeps the rest of the order's values; typed values need every required
// field; a field the product does not have is refused, never guessed.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

func TestIntegrationAssistantCustomModelFile(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	seedDualNamePlank(t, store)
	id := seedOrder(t, store, 9304, []map[string]any{{"sku": "SC-PLANK", "quantity": 1, "properties": []map[string]string{
		{"name": "step 2 first name", "value": "TUSHAR"},
		{"name": "step 3 second name", "value": "SUTHAR"},
		{"name": "step 1 colour", "value": "RED"},
	}}})
	var number string
	_ = store.Pool.QueryRow(ctx,
		`UPDATE orders SET brand_slug = 'gifting' WHERE id = $1 RETURNING order_number`, id).Scan(&number)
	minter := newTokenMinter(t)
	s := assistantServer(t, store, auth.NewGuards(minter.verifier, ""))

	run := func(input string) map[string]any {
		t.Helper()
		out, err := s.assistantPrepareCustomModel(ctx, json.RawMessage(input), "gifting")
		if err != nil {
			t.Fatalf("%s: %v", input, err)
		}
		return out.(map[string]any)
	}

	// The order's item with one name changed: the other name and the colour stay.
	got := run(`{"order":"` + number + `","values":{"name1":"ARKIT"}}`)
	values, _ := got["values"].(map[string]string)
	if got["can_build"] != true || values["step 2 first name"] != "ARKIT" ||
		values["step 3 second name"] != "SUTHAR" || values["step 1 colour"] != "RED" {
		t.Fatalf("changed one name = %+v", got)
	}
	if changed, _ := got["changed"].([]string); len(changed) != 1 || changed[0] != "step 2 first name" {
		t.Errorf("changed = %v, want only the first name", got["changed"])
	}

	// A field the plank does not have is refused with its real fields named.
	got = run(`{"order":"` + number + `","values":{"font":"Bold"}}`)
	if got["can_build"] != false {
		t.Errorf("an unknown field was accepted: %+v", got)
	}

	// Typed from nothing, a missing required name is refused; all filled, it can build.
	if got = run(`{"sku":"SC-PLANK","values":{"step 2 first name":"ASHA"}}`); got["can_build"] != false {
		t.Errorf("a half-typed plank was accepted: %+v", got)
	}
	got = run(`{"sku":"SC-PLANK","values":{"name1":"ASHA","name2":"RAVI","text_color":"BLUE"}}`)
	if got["can_build"] != true || got["order_number"] != manualOrderNumber {
		t.Errorf("a fully typed plank = %+v", got)
	}

	// The fields tool lists what may be typed.
	fields, err := s.assistantModelFields(ctx, json.RawMessage(`{"sku":"SC-PLANK"}`))
	if err != nil || len(fields.(map[string]any)["fields"].([]manualFieldDTO)) != 3 {
		t.Errorf("model_fields = %+v %v, want the 3 fields that are not fixed", fields, err)
	}
}
