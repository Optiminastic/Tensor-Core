package httpapi

// Products added to an order as Globo add-ons.
//
// The Christmas Cake Toppers pack is ONE product the customer configures and
// pays for, with each topper they pick linked in Globo to its own ₹0 product.
// With Globo's "merge" setting the cart shows one line, and the order arrives
// as the pack line plus one line per topper:
//
//	Christmas Cake Toppers (CCT-PACK-10)  _gpo_product_group=X, toppers8, TextTopper2, name1, name2
//	Gingerbread (part)  (CCT-GINGERBREAD)  _gpo_parent_product_group=X
//	...
//	Wreath + text (part)  (CCT-WREATH-TEXT)  _gpo_parent_product_group=X
//
// Everything the customer typed sits on the pack line; the toppers carry only
// the link back to it. That is the same shape as a Shopify product bundle,
// whose fields sit on the bundle rather than its parts, so it is handled the
// same way: the pack's fields are handed down to each topper, narrowBundleProps
// then keeps on each topper only what its own product reads, and the pack line
// itself prints nothing.

import (
	"context"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/personalise"
)

const (
	// addonGroupProperty is written by Globo on the line its add-ons belong to.
	addonGroupProperty = "_gpo_product_group"
	// addonParentProperty is written on each add-on line, naming that group.
	addonParentProperty = "_gpo_parent_product_group"
)

// shareAddonProps hands an add-on group's fields down to its add-on lines and
// marks the line they hang from as a container - but only for a group whose
// add-ons are what gets printed.
//
// Globo's "merge" setting is store-wide, so EVERY product with a Globo add-on
// arrives in this shape, not only the toppers pack. A Dream Name Plank with a
// "1 Red Heart" add-on is a plank line marked _gpo_product_group plus a heart
// line: there the plank is the product and the heart an extra, and marking the
// plank a container made no job for the plank at all (orders T3DPS-117305 to
// 117343, December 2026). So a group is a pack only when at least one of its
// add-ons is a product Tensor makes (isMadeHere: a SKU the registry knows).
// Any other group is left exactly as it arrived.
//
// Only the customer's own fields travel: a key starting "_" is Globo's
// bookkeeping (the group id, "_has_gpo") and says nothing about the topper.
// The container keeps every field it had, so the order still records exactly
// what was typed even after each topper has kept only its share.
func shareAddonProps(items []shopifyLineItem, isMadeHere func(sku string) bool) []shopifyLineItem {
	parents := map[string]int{}
	for i, li := range items {
		if g := addonProp(li.Properties, addonGroupProperty); g != "" {
			parents[g] = i
		}
	}
	if len(parents) == 0 {
		return items
	}
	addons := map[int][]int{}
	for i, li := range items {
		if p, ok := parents[addonProp(li.Properties, addonParentProperty)]; ok && p != i {
			addons[p] = append(addons[p], i)
		}
	}
	for p, children := range addons {
		if !anyMadeHere(items, children, isMadeHere) {
			continue
		}
		for _, i := range children {
			handDown(items, p, i)
		}
		items[p].Container = true
	}
	return items
}

// anyMadeHere reports whether any of these lines is a product Tensor makes.
func anyMadeHere(items []shopifyLineItem, lines []int, isMadeHere func(string) bool) bool {
	for _, i := range lines {
		if sku := strings.TrimSpace(items[i].SKU); sku != "" && isMadeHere(sku) {
			return true
		}
	}
	return false
}

// handDown gives add-on line i its pack's customer fields.
func handDown(items []shopifyLineItem, parent, i int) {
	props := append([]shopifyLineProp(nil), items[i].Properties...)
	for _, pp := range items[parent].Properties {
		if !strings.HasPrefix(strings.TrimSpace(pp.Name), "_") {
			props = append(props, pp)
		}
	}
	items[i].Properties = props
	items[i].FromBundle = true
	if strings.TrimSpace(items[i].Bundle) == "" {
		items[i].Bundle = firstNonEmpty(items[parent].Title, items[parent].Name)
	}
}

// registryMakes reports whether a SKU is a product in the registry - the test
// shareAddonProps uses to tell a pack of printed parts from a product with
// extras.
func (s *Server) registryMakes(ctx context.Context) func(sku string) bool {
	return func(sku string) bool {
		_, err := s.store.Q.FindVariantBySKU(ctx, strings.TrimSpace(sku))
		return err == nil
	}
}

// ownProps is what an add-on line carried before its container's fields were
// handed down: Globo's "_" bookkeeping, which is all an add-on line holds.
func ownProps(props []shopifyLineProp) []shopifyLineProp {
	out := make([]shopifyLineProp, 0, 1)
	for _, p := range props {
		if strings.HasPrefix(strings.TrimSpace(p.Name), "_") {
			out = append(out, p)
		}
	}
	return out
}

// isAddonLine reports whether a line was added to its order as a Globo add-on.
func isAddonLine(li shopifyLineItem) bool {
	return addonProp(li.Properties, addonParentProperty) != ""
}

// lineProp is the value of the property with exactly this name, or "".
func addonProp(props []shopifyLineProp, name string) string {
	for _, p := range props {
		if strings.TrimSpace(p.Name) == name {
			return strings.TrimSpace(p.Value)
		}
	}
	return ""
}

// numberedShares gives each add-on its numbered copy of a field it reads.
//
// A pack of 10 has two text toppers but one form: the customer types name1
// for the first text topper they picked and name2 for the second. The topper
// products map a plain "name", so the n-th line in the group that reads
// "name" takes "name n" (spelled "name1" or "name 1"). Globo lists the add-ons
// in the order they were picked, which is the order the lines arrive in.
//
// Counted per group and per field, and counted whether or not that number was
// filled in: a pack whose first text is blank still sends the second text to
// the second topper, not the first.
func numberedShares(
	props []shopifyLineProp, used map[string]bool, group string, seen map[string]int,
) []shopifyLineProp {
	have := map[string]bool{}
	for _, p := range props {
		have[personalise.NormaliseKey(p.Name)] = true
	}
	for key := range used {
		if have[key] || trailingNumber(key) != "" {
			continue
		}
		counter := group + "\x00" + key
		seen[counter]++
		n := itoa(seen[counter])
		for _, p := range props {
			k := personalise.NormaliseKey(p.Name)
			if k == key+n || k == key+" "+n {
				props = append(props, shopifyLineProp{Name: key, Value: p.Value})
				break
			}
		}
	}
	return props
}
