package httpapi

// Product Creation from typed values: the inputs are the registry's mapping
// for the SKU and nothing else, the values are checked against it before a
// build is queued, and the stored line renders through the order path.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// seedDualNamePlank is a plank whose .scad takes two names and a colour,
// plus one fixed value the operator is never asked for.
func seedDualNamePlank(t *testing.T, store *db.Store) {
	t.Helper()
	ctx := context.Background()
	productID, variantID := seedProductWithVariant(t, store, "SCPLANK", "SC-PLANK")
	if _, err := store.Pool.Exec(ctx,
		`INSERT INTO variant_designs (id, variant_id, role, template_key)
		 VALUES ($1, $2, 'plank', 'sc_plank')`, uuid.New(), variantID); err != nil {
		t.Fatalf("design: %v", err)
	}
	rows := []struct {
		key, variable string
		required      bool
		fixed         *string
	}{
		{"step 2 first name", "name1", true, nil},
		{"step 3 second name", "name2", true, nil},
		{"step 1 colour", "text_color", true, nil},
		{"heart style", "heart", false, ptr("single")},
	}
	for i, r := range rows {
		if _, err := store.Pool.Exec(ctx,
			`INSERT INTO product_field_maps
			   (id, product_id, property_key, scad_variable, value_type, role, required,
			    fixed_value, position)
			 VALUES ($1, $2, $3, $4, 'string', 'plank', $5, $6, $7)`,
			uuid.New(), productID, r.key, r.variable, r.required, r.fixed, i); err != nil {
			t.Fatalf("map %s: %v", r.key, err)
		}
	}
}

func TestIntegrationManualBuildInputsComeFromTheRegistry(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	seedDualNamePlank(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	base := "/brands/gifting/product-creation/manual"

	rr := doJSON(router, http.MethodGet, base+"/products", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("products = %d %s", rr.Code, rr.Body.String())
	}
	var products struct {
		Items []manualProductDTO `json:"items"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &products)
	if len(products.Items) != 1 || products.Items[0].Code != "SCPLANK" ||
		len(products.Items[0].Variants) != 1 || products.Items[0].Variants[0].SKU != "SC-PLANK" {
		t.Fatalf("products = %+v, want SCPLANK with SKU SC-PLANK", products.Items)
	}

	rr = doJSON(router, http.MethodGet, base+"/fields?sku=SC-PLANK", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("fields = %d %s", rr.Code, rr.Body.String())
	}
	var fields struct {
		Fields []manualFieldDTO `json:"fields"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &fields)
	var got []string
	for _, f := range fields.Fields {
		got = append(got, f.Variable)
	}
	if len(got) != 3 || got[0] != "name1" || got[1] != "name2" || got[2] != "text_color" {
		t.Fatalf("fields = %v, want [name1 name2 text_color] - the fixed heart is not asked for", got)
	}

	// A missing name is refused now, with the registry's own words.
	rr = doJSON(router, http.MethodPost, base+"/builds", token, map[string]any{
		"sku": "SC-PLANK", "values": map[string]string{"step 2 first name": "Asha"},
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("half-filled build = %d %s, want 422", rr.Code, rr.Body.String())
	}

	// Filled in, it passes the check and reaches the queue - which this test
	// server has none of, so 409 is the proof the values were accepted.
	rr = doJSON(router, http.MethodPost, base+"/builds", token, map[string]any{
		"sku": "SC-PLANK", "values": map[string]string{
			"step 2 first name": "Asha", "step 3 second name": "Ravi", "step 1 colour": "RED",
		},
	})
	if rr.Code != http.StatusConflict {
		t.Fatalf("filled build = %d %s, want 409 (no queue in tests)", rr.Code, rr.Body.String())
	}
}

func TestIntegrationAManualLineRendersThroughTheOrderPath(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	seedDualNamePlank(t, store)
	s := registryServer(t, store)

	sku := "SC-PLANK"
	line, _ := json.Marshal([]production.LineItem{{SKU: &sku, Quantity: 1, Properties: []production.LineProp{
		{Name: "step 2 first name", Value: "Asha"},
		{Name: "step 3 second name", Value: "Ravi"},
		{Name: "step 1 colour", Value: "RED"},
	}}})
	order := manualOrder(gen.ProductCreationBuild{BrandSlug: "gifting", OrderNumber: manualOrderNumber, ManualLine: line})
	parts, problem := s.registryParts(ctx, order, "")
	if problem != "" || len(parts) != 1 || parts[0].role != "plank" {
		t.Fatalf("parts = %+v problem = %q, want the plank", parts, problem)
	}
	job := gen.ProductionJob{JobNumber: "MANUAL-PLANK", Sku: &sku, PartRole: "plank", Colours: []byte("[]")}
	plan, err := s.resolveRenderPlan(ctx, job, parts[0].line.Properties)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.Args["name1"] != `"Asha"` || plan.Args["name2"] != `"Ravi"` || plan.Args["heart"] != `"single"` {
		t.Fatalf("args = %v, want the typed names and the fixed heart", plan.Args)
	}
}
