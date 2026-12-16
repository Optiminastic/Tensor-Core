package httpapi

// A plank sold as part of a Shopify bundle keeps its charm (T3DPS-117306).

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
)

func TestIntegrationBundlePlankKeepsItsCharm(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	productID, _ := seedProductWithVariant(t, store, "DNP", "DNP-BLU")
	for i, key := range []string{"step 4 first name", "step 5 second name", "step 3"} {
		if _, err := store.Pool.Exec(ctx, `
			INSERT INTO product_field_maps
			       (id, product_id, role, property_key, scad_variable, value_type, required, position)
			VALUES ($1, $2, 'body', $3, $4, 'string', false, $5)`,
			uuid.New(), productID, key, "v"+itoa(i), i); err != nil {
			t.Fatalf("map %s: %v", key, err)
		}
	}
	s := NewServer(config.Settings{Environment: "development", AuthAudience: "tensor-core"},
		store, auth.NewGuards(newTokenMinter(t).verifier, ""), nil)

	got := s.narrowBundleProps(ctx, []shopifyLineItem{{SKU: "DNP-BLU", FromBundle: true, Properties: []shopifyLineProp{
		{Name: "STEP 1 - Colour", Value: "BLUE"},
		{Name: "_has_gpo", Value: "1847472"},
		{Name: "STEP 3-", Value: "0 RED HEART"},
		{Name: "STEP 4-First Name-", Value: "YASH"},
		{Name: "STEP 5-Second Name", Value: "HARLEEN"},
		{Name: "Charm", Value: "Ghost Lovers"},
		{Name: "_gpo_product_group", Value: "1796190077742"},
	}}})

	kept := map[string]string{}
	for _, p := range got[0].Properties {
		kept[p.Name] = p.Value
	}
	if kept["Charm"] != "Ghost Lovers" {
		t.Errorf("plank kept %v, want the charm too", got[0].Properties)
	}
	if kept["STEP 4-First Name-"] != "YASH" || kept["STEP 5-Second Name"] != "HARLEEN" {
		t.Errorf("plank lost its names: %v", got[0].Properties)
	}
	if _, ok := kept["STEP 1 - Colour"]; ok {
		t.Errorf("an unmapped field survived: %v", got[0].Properties)
	}
}
