package httpapi

// More of the Tensor Assistant's tools: orders by date and by product, the
// win-back agent's contacts one by one, and the one tool that leads to an
// action - proposing a 3MF build, which only a person's click then starts
// (see assistant_actions.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

// buildModelFileTool is the tool whose proposal a person confirms.
const buildModelFileTool = "prepare_model_file"

func (s *Server) moreAssistantTools(brand string) []assistant.Tool {
	return []assistant.Tool{
		{
			Name: "recent_orders",
			Description: "Orders newest first between two dates (inclusive, India time), optionally one status " +
				"(for example queued, completed). Returns how many match in total and up to 20 of them with " +
				"their items. Use it for the latest orders, or how many orders came in a period.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{
				"from":   stringProp("First day, YYYY-MM-DD"),
				"to":     stringProp("Last day, YYYY-MM-DD"),
				"status": stringProp("Optional order status; empty for any"),
				"limit":  intProp("How many to list, 1-20 (default 10)"),
				"brand":  stringProp("Brand slug; empty for every brand"),
			},
			Required: []string{"from", "to"},
			Run:      s.assistantRecentOrders,
		},
		{
			Name: "orders_with_product",
			Description: "Order lines with a product, found by SKU prefix (DESK-NP finds DESK-NP-GLD-BLK) or by " +
				"words in the product name, newest first, over the last N days. Returns the total lines and " +
				"pieces that match and up to 30 lines with their order numbers.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{
				"query": stringProp("SKU or SKU prefix, or words of the product name"),
				"days":  intProp("How many days back, 1-365 (default 30)"),
				"brand": stringProp("Brand slug; empty for every brand"),
			},
			Required: []string{"query"},
			Run:      s.assistantOrdersWithProduct,
		},
		{
			Name: "list_recovery_contacts",
			Description: "The win-back agent's Sarvam voice calls and WhatsApp messages to abandoned checkouts one " +
				"by one, newest first, between two dates (inclusive, India time): when, channel, status " +
				"(placed or sent means it went out, failed means it did not, with the reason), customer, " +
				"checkout and the code offered. Use it for the latest call or who was called.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{
				"from":    stringProp("First day, YYYY-MM-DD"),
				"to":      stringProp("Last day, YYYY-MM-DD"),
				"channel": stringProp("voice or whatsapp; empty for both"),
				"limit":   intProp("How many to list, 1-30 (default 10)"),
				"brand":   stringProp("Brand slug; leave empty for the conversation's brand"),
			},
			Required: []string{"from", "to"},
			Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return s.assistantRecoveryList(ctx, raw, brand)
			},
		},
		{
			Name: buildModelFileTool,
			Description: "Prepare a 3MF print file for an order's registry products (name planks and the other " +
				"products in the registry), optionally only one product code (for example DNP). This does NOT " +
				"build anything: it checks the order can be built and shows the person a Generate 3MF button. " +
				"Use it whenever someone asks for, or to generate, an order's 3MF or model file.",
			Permission: auth.ProductionRead.Key(),
			Properties: map[string]any{
				"order":        stringProp("Order number, with or without its prefix"),
				"product_code": stringProp("Optional registry product code, e.g. DNP; empty for every registry item"),
			},
			Required: []string{"order"},
			Run:      s.assistantPrepareModelFile,
		},
	}
}

// dayRange reads an inclusive from/to pair of days into [since, until).
func dayRange(from, to string) (time.Time, time.Time, error) {
	start, err := parseDay(from, "from")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := parseDay(to, "to")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, errors.New("to is before from")
	}
	return start, end.AddDate(0, 0, 1), nil
}

func clampLimit(n, fallback, most int) int32 {
	if n < 1 {
		return int32(fallback)
	}
	return int32(min(n, most))
}

func tstz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func (s *Server) assistantRecentOrders(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Status string `json:"status"`
		Limit  int    `json:"limit"`
		Brand  string `json:"brand"`
	}](raw)
	if err != nil {
		return nil, err
	}
	since, until, err := dayRange(in.From, in.To)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Q.AssistantRecentOrders(ctx, gen.AssistantRecentOrdersParams{
		BrandSlug: strings.TrimSpace(in.Brand), Status: strings.TrimSpace(in.Status),
		Since: tstz(since), Until: tstz(until), MaxRows: clampLimit(in.Limit, 10, 20),
	})
	if err != nil {
		return nil, err
	}
	total := 0
	out := make([]map[string]any, 0, len(rows))
	for _, o := range rows {
		total = int(o.Total)
		placed := ts(o.PlacedAt)
		if placed == nil {
			placed = ts(o.ImportedAt)
		}
		out = append(out, map[string]any{
			"order_number": o.OrderNumber, "brand": deref(o.BrandSlug), "customer": deref(o.CustomerName),
			"status": o.Status, "payment": o.FinancialStatus, "fulfillment": deref(o.FulfillmentStatus),
			"total":     fmt.Sprintf("%.2f %s", db.NumFloat(o.TotalPrice), o.Currency),
			"placed_at": placed, "items": orderLines(o.LineItems),
		})
	}
	return map[string]any{"from": in.From, "to": in.To, "total_matching": total,
		"listed": len(out), "orders": out}, nil
}

func (s *Server) assistantOrdersWithProduct(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[struct {
		Query string `json:"query"`
		Days  int    `json:"days"`
		Brand string `json:"brand"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Query)
	if err != nil {
		return nil, err
	}
	days := in.Days
	if days < 1 {
		days = 30
	}
	days = min(days, 365)
	rows, err := s.store.Q.AssistantOrdersWithProduct(ctx, gen.AssistantOrdersWithProductParams{
		BrandSlug: strings.TrimSpace(in.Brand), Query: q, MaxRows: 30,
		Since: tstz(time.Now().AddDate(0, 0, -days)),
	})
	if err != nil {
		return nil, err
	}
	lines, pieces := 0, 0
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		lines, pieces = int(r.TotalLines), int(r.TotalQuantity)
		placed := ts(r.PlacedAt)
		if placed == nil {
			placed = ts(r.ImportedAt)
		}
		out = append(out, map[string]any{
			"order_number": r.OrderNumber, "brand": deref(r.BrandSlug), "customer": deref(r.CustomerName),
			"status": r.Status, "placed_at": placed, "sku": r.Sku, "product": r.ProductName,
			"variant": r.VariantTitle, "quantity": r.Quantity,
		})
	}
	return map[string]any{"query": q, "days": days, "total_lines": lines, "total_pieces": pieces,
		"listed": len(out), "lines": out}, nil
}

func (s *Server) assistantRecoveryList(ctx context.Context, raw json.RawMessage, brand string) (any, error) {
	in, err := decodeInput[struct {
		From    string `json:"from"`
		To      string `json:"to"`
		Channel string `json:"channel"`
		Limit   int    `json:"limit"`
		Brand   string `json:"brand"`
	}](raw)
	if err != nil {
		return nil, err
	}
	since, until, err := dayRange(in.From, in.To)
	if err != nil {
		return nil, err
	}
	if b := strings.TrimSpace(in.Brand); b != "" {
		brand = b
	}
	rows, err := s.store.Q.AssistantRecoveryContacts(ctx, gen.AssistantRecoveryContactsParams{
		BrandSlug: brand, Channel: strings.ToLower(strings.TrimSpace(in.Channel)),
		Since: tstz(since), Until: tstz(until), MaxRows: clampLimit(in.Limit, 10, 30),
	})
	if err != nil {
		return nil, err
	}
	total := 0
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		total = int(r.Total)
		out = append(out, map[string]any{
			"at": ts(r.CreatedAt), "last_attempt_at": ts(r.LastAttemptAt), "channel": r.Channel,
			"status": r.Status, "checkout": r.CheckoutName, "customer": r.CustomerName,
			"phone_last4": r.PhoneLast4, "attempts": r.Attempts, "detail": r.Detail,
			"discount_code": r.DiscountCode,
		})
	}
	return map[string]any{"brand": brand, "from": in.From, "to": in.To, "total_matching": total,
		"listed": len(out), "contacts": out}, nil
}

// modelFileProposal is what prepare_model_file stores and the person
// confirms. The confirm step reads only these three fields and works the
// rest out afresh, so nothing else in a stored output is trusted.
type modelFileProposal struct {
	OrderNumber string `json:"order_number"`
	Brand       string `json:"brand"`
	ProductCode string `json:"product_code"`
}

func (s *Server) assistantPrepareModelFile(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[struct {
		Order       string `json:"order"`
		ProductCode string `json:"product_code"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Order)
	if err != nil {
		return nil, err
	}
	order, err := s.assistantOneOrder(ctx, q)
	if err != nil {
		return nil, err
	}
	code := strings.ToUpper(strings.TrimSpace(in.ProductCode))
	parts, problem := s.registryParts(ctx, order, code)
	if problem != "" {
		return map[string]any{"order_number": order.OrderNumber, "can_build": false, "reason": problem}, nil
	}
	items := make([]map[string]string, 0, len(parts))
	for _, p := range parts {
		items = append(items, map[string]string{"name": p.name, "sku": p.sku})
	}
	return map[string]any{
		"order_number": order.OrderNumber, "brand": deref(order.BrandSlug), "product_code": code,
		"can_build": true, "needs_confirmation": true, "items": items,
		"note": "Nothing is built yet. The person presses Generate 3MF under this step to start it; " +
			"the file then appears there to download.",
	}, nil
}

// assistantOneOrder finds the single order a typed number means: an exact
// match, else the one order whose number ends with it.
func (s *Server) assistantOneOrder(ctx context.Context, q string) (gen.Order, error) {
	found, err := s.store.Q.AssistantFindOrders(ctx, q)
	if err != nil {
		return gen.Order{}, err
	}
	var match []gen.AssistantFindOrdersRow
	for _, o := range found {
		if strings.EqualFold(o.OrderNumber, q) || strings.HasSuffix(strings.ToUpper(o.OrderNumber), "-"+strings.ToUpper(q)) {
			match = append(match, o)
		}
	}
	switch len(match) {
	case 0:
		return gen.Order{}, fmt.Errorf("no order numbered %s", q)
	case 1:
	default:
		return gen.Order{}, fmt.Errorf("%d orders match %s; give the full order number", len(match), q)
	}
	return s.store.Q.FindOrderByNumberForBrand(ctx, gen.FindOrderByNumberForBrandParams{
		BrandSlug: match[0].BrandSlug, Number: match[0].OrderNumber,
	})
}
