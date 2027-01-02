package httpapi

// /photo in the Assistant: every photo print of one or more orders in one
// PDF. The tool only checks the orders and says what will be printed; the
// card under the step asks Product Creation's photo-pack for the file, with
// the person's own session, when they press Generate. Nothing is sent or
// changed - it is a print file, like the Product Creation page's.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
)

const photoPackTool = "prepare_photo_prints"

func (s *Server) photoPackTools(brand string) []assistant.Tool {
	return []assistant.Tool{{
		Name: photoPackTool,
		Description: "Prepare one PDF of every photo print in one or more orders: the customer photos on " +
			"shared A4 sheets (DuoSnap, fridge magnet, crossword, social sticker), filled page after page " +
			"across all the orders, then each product with its own print layout (Secret Message Frame, " +
			"Love Couple Frame, Memory Roll, Initials Heart Vase card, Memory Name Stand, DNP photo frame). " +
			"This does NOT build anything: it checks the orders and shows a Generate photo PDF button.",
		Permission: auth.ProductionRead.Key(),
		Properties: map[string]any{
			"orders": stringProp("Order numbers, with or without their prefix, separated by commas or spaces"),
		},
		Required: []string{"orders"},
		Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
			return s.assistantPreparePhotoPack(ctx, raw, brand)
		},
	}}
}

// photoPackOrder is what one order will add to the pack.
type photoPackOrder struct {
	Order string `json:"order"`
	// SheetPhotos is how many of its photos go on the shared A4 sheets.
	SheetPhotos int `json:"sheet_photos"`
	// Prints are its products with their own print layout.
	Prints []string `json:"prints"`
}

func (s *Server) assistantPreparePhotoPack(ctx context.Context, raw json.RawMessage, brand string) (any, error) {
	in, err := decodeInput[struct {
		Orders string `json:"orders"`
	}](raw)
	if err != nil {
		return nil, err
	}
	numbers := parseOrderNumbers(strings.Join(strings.Fields(in.Orders), ","))
	if len(numbers) == 0 {
		return nil, fmt.Errorf("give at least one order number")
	}
	if len(numbers) > maxPackOrders {
		return nil, fmt.Errorf("at most %d orders at a time", maxPackOrders)
	}
	rules := s.photoRulesResolver(ctx)
	orders := []photoPackOrder{}
	// Empty lists, never null: the card checks the shape of this output.
	skipped := []string{}
	packBrand := brand
	for _, n := range numbers {
		order, err := s.assistantOneOrder(ctx, n)
		if err != nil {
			skipped = append(skipped, n+": "+err.Error())
			continue
		}
		if b := deref(order.BrandSlug); b != "" {
			packBrand = b
		}
		photos, _ := orderPhotos(order, rules, nil)
		o := photoPackOrder{Order: order.OrderNumber, SheetPhotos: len(photos), Prints: []string{}}
		for _, p := range s.orderPrints(order) {
			o.Prints = append(o.Prints, p.product)
		}
		if o.SheetPhotos == 0 && len(o.Prints) == 0 {
			skipped = append(skipped, order.OrderNumber+": no photo personalisation in this order")
			continue
		}
		orders = append(orders, o)
	}
	if len(orders) == 0 {
		return map[string]any{"can_build": false, "skipped": skipped,
			"reason": "None of these orders has a photo print: " + strings.Join(skipped, "; ")}, nil
	}
	list := make([]string, len(orders))
	for i, o := range orders {
		list[i] = o.Order
	}
	return map[string]any{
		"can_build": true, "brand": packBrand, "order_numbers": list, "orders": orders, "skipped": skipped,
		"note": "Nothing is built yet. The person presses Generate photo PDF under this step; the PDF then " +
			"downloads there. Print it at 100% (actual size), not Fit to page.",
	}, nil
}
