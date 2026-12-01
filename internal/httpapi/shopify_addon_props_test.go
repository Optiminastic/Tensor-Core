package httpapi

// A Globo add-on pack (the Christmas Cake Toppers) hands each topper only its
// own fields, and the pack line prints nothing.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
)

// toppersOrder is order T3DPS-117279 as Shopify sent it, cut to two plain
// toppers: everything typed sits on the pack, the toppers carry only the link.
func toppersOrder() []shopifyLineItem {
	group := []shopifyLineProp{{Name: addonParentProperty, Value: "1796109540237"}}
	line := func(sku string) shopifyLineItem {
		return shopifyLineItem{SKU: sku, Title: sku, Quantity: 1,
			Properties: append([]shopifyLineProp(nil), group...)}
	}
	return []shopifyLineItem{
		{SKU: "CCT-PACK-10", Title: "Christmas Cake Toppers", Quantity: 1, Properties: []shopifyLineProp{
			{Name: "_has_gpo", Value: "1897247"},
			{Name: "toppers8", Value: "Gingerbread, Elf hat"},
			{Name: "TextTopper2", Value: "Wreath, Tree"},
			{Name: "name1", Value: "HAPPY BIRTHDAY"},
			{Name: "name2", Value: "HAPPY CHRISTMAS"},
			{Name: addonGroupProperty, Value: "1796109540237"},
		}},
		line("CCT-GINGERBREAD"),
		line("CCT-ELF-HAT"),
		line("CCT-WREATH-TEXT"),
		line("CCT-TREE-TEXT"),
	}
}

func TestIntegrationAddonPackHandsEachTopperItsOwnText(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	seedProductWithVariant(t, store, "CCTG", "CCT-GINGERBREAD") // plain: maps nothing
	seedProductWithVariant(t, store, "CCTE", "CCT-ELF-HAT")
	for _, p := range []struct{ code, sku string }{{"CCTW", "CCT-WREATH-TEXT"}, {"CCTT", "CCT-TREE-TEXT"}} {
		productID, _ := seedProductWithVariant(t, store, p.code, p.sku)
		if _, err := store.Pool.Exec(ctx, `
			INSERT INTO product_field_maps
			       (id, product_id, role, property_key, scad_variable, value_type, required, position)
			VALUES ($1, $2, 'body', 'name', 'Text', 'string', true, 0)`,
			uuid.New(), productID); err != nil {
			t.Fatalf("map %s: %v", p.sku, err)
		}
	}
	s := NewServer(config.Settings{Environment: "development", AuthAudience: "tensor-core"},
		store, auth.NewGuards(newTokenMinter(t).verifier, ""), nil)

	items := mapShopifyLineItems(s.narrowBundleProps(ctx, shareAddonProps(toppersOrder())))

	if !items[0].Container || len(items[0].Properties) != 6 {
		t.Errorf("pack: container=%v props=%v, want a container keeping all six fields",
			items[0].Container, items[0].Properties)
	}
	for _, i := range []int{1, 2} {
		if items[i].Container || len(items[i].Properties) != 1 ||
			items[i].Properties[0].Name != addonParentProperty {
			t.Errorf("%s kept %v, want only its link to the pack", *items[i].SKU, items[i].Properties)
		}
	}
	text := func(i int) string {
		for _, p := range items[i].Properties {
			if p.Name == "name" {
				return p.Value
			}
		}
		return ""
	}
	if got := text(3); got != "HAPPY BIRTHDAY" || len(items[3].Properties) != 1 {
		t.Errorf("first text topper: %q in %v, want only name1", got, items[3].Properties)
	}
	if got := text(4); got != "HAPPY CHRISTMAS" || len(items[4].Properties) != 1 {
		t.Errorf("second text topper: %q in %v, want only name2", got, items[4].Properties)
	}
	if items[3].Bundle != "Christmas Cake Toppers" {
		t.Errorf("topper bundle = %q, want the pack's title", items[3].Bundle)
	}
}

// A Globo product with no add-ons in the order is an ordinary line.
func TestAddonParentWithoutAddonsIsNotAContainer(t *testing.T) {
	got := shareAddonProps([]shopifyLineItem{{SKU: "CTS-TREE-CLASSIC", Properties: []shopifyLineProp{
		{Name: addonGroupProperty, Value: "42"}, {Name: "Design", Value: "Deer"},
	}}})
	if got[0].Container || got[0].FromBundle {
		t.Errorf("a lone Globo line became container=%v bundle=%v", got[0].Container, got[0].FromBundle)
	}
}
