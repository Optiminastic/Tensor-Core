package httpapi

// Any registry product can be made from an order on Product Creation: the
// page lists the registry's products and sends the one chosen as
// product_code; nothing is written per product.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

func TestBuilderForKnowsEveryRegistryProduct(t *testing.T) {
	if _, ok := builderFor(registryProduct); !ok {
		t.Fatal("the whole-order registry build has no builder")
	}
	if _, ok := builderFor(registryCodePrefix + "DNP"); !ok {
		t.Fatal("reg:DNP has no builder")
	}
	for _, p := range []string{"reg:", "nonsense"} {
		if _, ok := builderFor(p); ok {
			t.Fatalf("%q has a builder", p)
		}
	}
}

func TestIntegrationAnOrderBuildsOneRegistryProduct(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	seedDualNamePlank(t, store)
	id := seedOrder(t, store, 9201, []map[string]any{{"sku": "SC-PLANK", "quantity": 1,
		"properties": []map[string]any{
			{"name": "step 2 first name", "value": "ASHA"}, {"name": "step 3 second name", "value": "DEV"},
		}}})
	if _, err := store.Pool.Exec(ctx, `UPDATE orders SET brand_slug = 'gifting' WHERE id = $1`, id); err != nil {
		t.Fatalf("brand: %v", err)
	}
	var number string
	_ = store.Pool.QueryRow(ctx, `SELECT order_number FROM orders WHERE id = $1`, id).Scan(&number)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	path := "/brands/gifting/product-creation/registry/builds"

	// A product the order does not hold is named.
	rr := doJSON(router, http.MethodPost, path, token, map[string]any{"order_number": number, "product_code": "dnp"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "has no DNP") {
		t.Fatalf("other product = %d %s", rr.Code, rr.Body.String())
	}
	// The one it holds gets past the order check to the build queue (this
	// test server has no object storage, which is the refusal it meets).
	rr = doJSON(router, http.MethodPost, path, token, map[string]any{"order_number": number, "product_code": "scplank"})
	if rr.Code == http.StatusUnprocessableEntity || rr.Code == http.StatusNotFound {
		t.Fatalf("its product = %d %s", rr.Code, rr.Body.String())
	}
}
