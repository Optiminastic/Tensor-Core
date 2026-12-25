package httpapi

// Which orders the product switch lets through.
//
// The switch on a registry SKU is the only thing that turns the customer's
// check on. These pin the half of that rule that was missing: a product the
// registry does not know used to count as switched on, so a night lamp or a
// desk plank - products with no preview page - asked its customer to review a
// design nobody could show them.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

// seedAskingSKU puts one product with one variant in the registry, with the
// personalisation link switched on or off. The product code is the SKU, which
// also makes the variant the product's stand-in for SKU-less lines.
func seedAskingSKU(t *testing.T, store *db.Store, sku string, enabled bool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	productID := uuid.New()
	if _, err := store.Pool.Exec(ctx,
		`INSERT INTO products (id, code, name) VALUES ($1, $2, $2)`, productID, sku); err != nil {
		t.Fatalf("product %s: %v", sku, err)
	}
	if _, err := store.Pool.Exec(ctx,
		`INSERT INTO product_variants (id, product_id, name, sku, personalisation_link_enabled)
		 VALUES ($1, $2, $3, $3, $4)`, uuid.New(), productID, sku, enabled); err != nil {
		t.Fatalf("variant %s: %v", sku, err)
	}
	return productID
}

func TestIntegrationOnlyASwitchedOnRegistrySKUAsksTheCustomer(t *testing.T) {
	store := setupStore(t)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	seedAskingSKU(t, store, "DNP-ON", true)
	seedAskingSKU(t, store, "DIYA-OFF", false)
	standIn := seedAskingSKU(t, store, "COUPLES-DATE-PLANK", true)
	if _, err := store.Pool.Exec(ctx,
		`UPDATE products SET shopify_product_id = '8154757038293' WHERE id = $1`, standIn); err != nil {
		t.Fatalf("shopify id: %v", err)
	}

	s := &Server{store: store}
	cases := []struct {
		name      string
		lineItems string
		want      bool
	}{
		{
			name:      "a SKU switched on in the registry asks",
			lineItems: `[{"sku":"DNP-ON","personalisation_required":true,"quantity":1}]`,
			want:      true,
		},
		{
			name:      "the match ignores case and spaces",
			lineItems: `[{"sku":" dnp-on ","personalisation_required":true,"quantity":1}]`,
			want:      true,
		},
		{
			name:      "a SKU switched off does not ask",
			lineItems: `[{"sku":"DIYA-OFF","personalisation_required":true,"quantity":1}]`,
			want:      false,
		},
		{
			name:      "a SKU the registry has never seen does not ask",
			lineItems: `[{"sku":"NIGHT-LAMP","personalisation_required":true,"quantity":1}]`,
			want:      false,
		},
		{
			name:      "a line with no SKU that no product claims does not ask",
			lineItems: `[{"product_name":"Desk Name Plank","personalisation_required":true,"quantity":1}]`,
			want:      false,
		},
		{
			name:      "a line with no SKU asks through its product's stand-in",
			lineItems: `[{"product_id":"8154757038293","product_name":"Couple's Date Plank","personalisation_required":true,"quantity":1}]`,
			want:      true,
		},
		{
			name: "one switched-on SKU is enough for the whole order",
			lineItems: `[{"sku":"NIGHT-LAMP","personalisation_required":true,"quantity":1},
			             {"sku":"DNP-ON","personalisation_required":true,"quantity":1}]`,
			want: true,
		},
		{
			name: "a switched-on SKU that is not personalised does not count",
			lineItems: `[{"sku":"DNP-ON","quantity":1},
			             {"sku":"NIGHT-LAMP","personalisation_required":true,"quantity":1}]`,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			order := gen.Order{OrderNumber: "T3DPS-TEST", LineItems: []byte(tc.lineItems)}
			if got := s.orderAsksTheCustomer(ctx, order); got != tc.want {
				t.Errorf("orderAsksTheCustomer = %v, want %v", got, tc.want)
			}
		})
	}
}
