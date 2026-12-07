package shopify

import "math/big"

// orderLinesPage is how many line items one order query asks for
// (`lineItems(first: 50)` in listOrdersQuery).
const orderLinesPage = 50

// subtotalBeforeDiscounts is the figure Shopify's own order page prints as
// "Subtotal": every line at its original price times its quantity, before any
// discount.
//
// Shopify's subtotalPriceSet is NOT that figure. The API defines it as the
// line items' total AFTER discounts. Storing it as the subtotal made an order
// with a 20% discount read "Subtotal ₹1,768.80, Discount -₹442.20,
// Total ₹1,768.80" (T3DPS-117392), where the receipt says ₹2,211.00. The
// discount was taken off twice on the page.
//
// When the lines cannot be summed (no lines, a full page that may have more,
// or an amount that will not parse), the subtotal is subtotalPriceSet plus the
// order's discounts, which gives the same figure for a line or order discount.
func subtotalBeforeDiscounts(n orderNode) string {
	if sum, ok := sumOriginalLines(n); ok {
		return sum
	}
	after, okA := new(big.Rat).SetString(n.SubtotalPriceSet.ShopMoney.Amount)
	discounts, okD := new(big.Rat).SetString(n.TotalDiscountsSet.ShopMoney.Amount)
	if !okA {
		return n.SubtotalPriceSet.ShopMoney.Amount
	}
	if okD {
		after.Add(after, discounts)
	}
	return after.FloatString(2)
}

// sumOriginalLines adds up original unit price x quantity over every line.
func sumOriginalLines(n orderNode) (string, bool) {
	lines := n.LineItems.Nodes
	if len(lines) == 0 || len(lines) >= orderLinesPage {
		return "", false
	}
	total := new(big.Rat)
	for _, li := range lines {
		unit, ok := new(big.Rat).SetString(li.OriginalUnitPriceSet.ShopMoney.Amount)
		if !ok {
			return "", false
		}
		total.Add(total, unit.Mul(unit, big.NewRat(int64(li.Quantity), 1)))
	}
	return total.FloatString(2), true
}
