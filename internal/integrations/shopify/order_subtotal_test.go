package shopify

import (
	"encoding/json"
	"testing"
)

func orderFromJSON(t *testing.T, raw string) orderNode {
	t.Helper()
	var n orderNode
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func amt(v string) string { return `{"shopMoney":{"amount":"` + v + `"}}` }

func line(unit string, qty string) string {
	return `{"quantity":` + qty + `,"originalUnitPriceSet":` + amt(unit) + `}`
}

// T3DPS-117392: four lines worth ₹2,211 and a 20% discount of ₹442.20.
// Shopify's subtotalPriceSet is the discounted ₹1,768.80; the receipt's
// Subtotal is ₹2,211.00.
func TestSubtotalIsBeforeDiscountsLikeShopifysReceipt(t *testing.T) {
	n := orderFromJSON(t, `{
		"subtotalPriceSet":`+amt("1768.8")+`,
		"totalDiscountsSet":`+amt("442.2")+`,
		"totalPriceSet":`+amt("1768.8")+`,
		"lineItems":{"nodes":[`+line("329.0", "2")+`,`+line("79.0", "3")+`,`+line("329.0", "3")+`,`+line("329.0", "1")+`]}
	}`)
	if got := toOrderSummary(n).SubtotalPrice; got != "2211.00" {
		t.Fatalf("subtotal = %s, want 2211.00 (before the discount)", got)
	}
}

func TestSubtotalWithoutDiscountIsUnchanged(t *testing.T) {
	n := orderFromJSON(t, `{
		"subtotalPriceSet":`+amt("658.0")+`,
		"totalDiscountsSet":`+amt("0.0")+`,
		"lineItems":{"nodes":[`+line("329.0", "2")+`]}
	}`)
	if got := toOrderSummary(n).SubtotalPrice; got != "658.00" {
		t.Fatalf("subtotal = %s, want 658.00", got)
	}
}

// With no lines to add up, the discounts are put back on Shopify's
// after-discount subtotal.
func TestSubtotalFallsBackToSubtotalPlusDiscounts(t *testing.T) {
	n := orderFromJSON(t, `{
		"subtotalPriceSet":`+amt("1768.8")+`,
		"totalDiscountsSet":`+amt("442.2")+`
	}`)
	if got := toOrderSummary(n).SubtotalPrice; got != "2211.00" {
		t.Fatalf("subtotal = %s, want 2211.00", got)
	}
}
