package httpapi

// The Tensor Assistant's lookups. Each is read-only, answers from the same
// tables the dashboard pages read, and returns a small JSON object with the
// ids it used so an answer can say where it got its numbers.
//
// Permissions are checked by the agent before any of these runs (see
// internal/assistant/loop.go): a lookup carries the permission the matching
// dashboard page needs, so the assistant never sees more than its user can.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

// assistantZone is the warehouse's clock: "this week" and "today" mean India.
var assistantZone = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		return time.FixedZone("IST", 5*3600+1800)
	}
	return loc
}()

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func intProp(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

// decodeInput reads a tool's arguments, refusing a blank search term - an
// empty ILIKE pattern would match every row.
func decodeInput[T any](raw json.RawMessage) (T, error) {
	var in T
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, fmt.Errorf("the arguments were not valid: %w", err)
	}
	return in, nil
}

type queryInput struct {
	Query string `json:"query"`
}

func requireQuery(q string) (string, error) {
	q = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(q), "#"))
	if q == "" {
		return "", errors.New("query must not be empty")
	}
	return q, nil
}

func ts(t pgtype.Timestamptz) *string {
	if !t.Valid {
		return nil
	}
	s := t.Time.In(assistantZone).Format("2006-01-02 15:04")
	return &s
}

// assistantTools is the lookup set for one request. brand is the brand the
// conversation was started in, used where a lookup needs one and the question
// does not name it.
func (s *Server) assistantTools(brand string) []assistant.Tool {
	tools := append(s.baseAssistantTools(brand), s.moreAssistantTools(brand)...)
	tools = append(tools, s.photoPackTools(brand)...)
	return append(tools, s.customModelTools(brand)...)
}

func (s *Server) baseAssistantTools(brand string) []assistant.Tool {
	return []assistant.Tool{
		{
			Name: "find_order",
			Description: "Find an order by its number (any part, e.g. 117423 finds T3DPS-117423) " +
				"or by the customer's name. Returns up to 5 orders with their items, status, " +
				"and every production job made from each, with the job's batch.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{"query": stringProp("Order number or customer name")},
			Required:   []string{"query"},
			Run:        s.assistantFindOrder,
		},
		{
			Name: "find_job",
			Description: "Find production jobs by job number (any part, e.g. 110203 finds JOB-110203-1). " +
				"Returns each job's stage statuses, hold, model error, its batch and that batch's " +
				"errors, recorded failures and its latest events. Use it to answer whether a job has a problem.",
			Permission: auth.ProductionRead.Key(),
			Properties: map[string]any{"query": stringProp("Job number")},
			Required:   []string{"query"},
			Run:        s.assistantFindJob,
		},
		{
			Name: "find_batch",
			Description: "Find a batch (one printer bed) by batch number. Returns its status, machine, " +
				"print and slice errors, timings and the jobs and orders on it.",
			Permission: auth.BatchRead.Key(),
			Properties: map[string]any{"query": stringProp("Batch number")},
			Required:   []string{"query"},
			Run:        s.assistantFindBatch,
		},
		{
			Name:        "recent_batches",
			Description: "The 25 newest batches, optionally only those with one status (for example printing, failed, completed, draft).",
			Permission:  auth.BatchRead.Key(),
			Properties:  map[string]any{"status": stringProp("Optional batch status; empty for any")},
			Run:         s.assistantRecentBatches,
		},
		{
			Name:        "list_machines",
			Description: "Every printer with its status, the batch it is printing, progress and minutes left.",
			Permission:  auth.MachineRead.Key(),
			Properties:  map[string]any{},
			Run:         s.assistantMachines,
		},
		{
			Name:        "production_summary",
			Description: "Open production jobs counted by status, with how many are held and how many have a model error.",
			Permission:  auth.ProductionRead.Key(),
			Properties:  map[string]any{},
			Run:         s.assistantProductionSummary,
		},
		{
			Name: "count_recovery_contacts",
			Description: "Count the win-back agent's Sarvam voice calls and WhatsApp messages to abandoned " +
				"checkouts between two dates (inclusive, India time), by channel and outcome. Counted in " +
				"the database, so it is exact for any period.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{
				"from":  stringProp("First day, YYYY-MM-DD"),
				"to":    stringProp("Last day, YYYY-MM-DD"),
				"brand": stringProp("Brand slug; leave empty for the conversation's brand"),
			},
			Required: []string{"from", "to"},
			Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return s.assistantRecoveryCounts(ctx, raw, brand)
			},
		},
		{
			Name: "abandoned_checkouts",
			Description: "Abandoned checkouts from Shopify for the last N days (1-60): how many, their value, " +
				"how many were later completed, and the 15 newest.",
			Permission: auth.OrderRead.Key(),
			Properties: map[string]any{
				"days":  intProp("How many days back, 1-60"),
				"brand": stringProp("Brand slug; leave empty for the conversation's brand"),
			},
			Required: []string{"days"},
			Run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return s.assistantAbandoned(ctx, raw, brand)
			},
		},
		{
			Name:        "find_registry_product",
			Description: "Find products in the registry by product code, name or SKU, with their variants.",
			Permission:  auth.RegistryRead.Key(),
			Properties:  map[string]any{"query": stringProp("Product code, name or SKU")},
			Required:    []string{"query"},
			Run:         s.assistantRegistry,
		},
	}
}

type assistantLine struct {
	Product  string `json:"product,omitempty"`
	Variant  string `json:"variant,omitempty"`
	SKU      string `json:"sku,omitempty"`
	Quantity int    `json:"quantity,omitempty"`
}

func orderLines(raw []byte) []assistantLine {
	var items []struct {
		ProductName  string `json:"product_name"`
		VariantTitle string `json:"variant_title"`
		SKU          string `json:"sku"`
		Quantity     int    `json:"quantity"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]assistantLine, 0, len(items))
	for _, it := range items {
		out = append(out, assistantLine{Product: it.ProductName, Variant: it.VariantTitle,
			SKU: it.SKU, Quantity: it.Quantity})
	}
	return out
}

func (s *Server) assistantFindOrder(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[queryInput](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Query)
	if err != nil {
		return nil, err
	}
	orders, err := s.store.Q.AssistantFindOrders(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(orders))
	for _, o := range orders {
		jobs, err := s.store.Q.AssistantJobsForOrder(ctx, &o.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"order_number":       o.OrderNumber,
			"brand":              deref(o.BrandSlug),
			"customer":           deref(o.CustomerName),
			"status":             o.Status,
			"payment":            o.FinancialStatus,
			"fulfillment":        deref(o.FulfillmentStatus),
			"delivery":           deref(o.DeliveryStatus),
			"total":              fmt.Sprintf("%.2f %s", db.NumFloat(o.TotalPrice), o.Currency),
			"placed_at":          ts(o.PlacedAt),
			"job_creation_error": o.JobCreationError,
			"items":              orderLines(o.LineItems),
			"jobs":               jobs,
		})
	}
	return map[string]any{"orders": out, "found": len(out)}, nil
}

func (s *Server) assistantFindJob(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[queryInput](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Query)
	if err != nil {
		return nil, err
	}
	jobs, err := s.store.Q.AssistantFindJobs(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(jobs))
	for i, j := range jobs {
		row := map[string]any{"job": j}
		// Failures and events only for the closest matches: they are what
		// answers "is there a problem", and ten jobs' histories would drown it.
		if i < 3 {
			failures, err := s.store.Q.AssistantJobFailures(ctx, j.ID)
			if err != nil {
				return nil, err
			}
			events, err := s.store.Q.AssistantJobRecentEvents(ctx, j.ID)
			if err != nil {
				return nil, err
			}
			row["failures"], row["recent_events"] = failures, events
		}
		out = append(out, row)
	}
	return map[string]any{"jobs": out, "found": len(out)}, nil
}

func (s *Server) assistantFindBatch(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[queryInput](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Query)
	if err != nil {
		return nil, err
	}
	batches, err := s.store.Q.AssistantFindBatches(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(batches))
	for _, b := range batches {
		jobs, err := s.store.Q.AssistantJobsInBatch(ctx, &b.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"batch": b, "jobs": jobs})
	}
	return map[string]any{"batches": out, "found": len(out)}, nil
}

func (s *Server) assistantRecentBatches(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[struct {
		Status string `json:"status"`
	}](raw)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Q.AssistantRecentBatches(ctx, strings.TrimSpace(in.Status))
	if err != nil {
		return nil, err
	}
	return map[string]any{"batches": rows}, nil
}

func (s *Server) assistantMachines(ctx context.Context, _ json.RawMessage) (any, error) {
	rows, err := s.store.Q.AssistantMachines(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"machines": rows}, nil
}

func (s *Server) assistantProductionSummary(ctx context.Context, _ json.RawMessage) (any, error) {
	rows, err := s.store.Q.AssistantJobStatusCounts(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"open_jobs_by_status": rows}, nil
}

func parseDay(value, field string) (time.Time, error) {
	day, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(value), assistantZone)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be a date like 2026-12-08", field)
	}
	return day, nil
}

func (s *Server) assistantRecoveryCounts(ctx context.Context, raw json.RawMessage, brand string) (any, error) {
	in, err := decodeInput[struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Brand string `json:"brand"`
	}](raw)
	if err != nil {
		return nil, err
	}
	from, err := parseDay(in.From, "from")
	if err != nil {
		return nil, err
	}
	to, err := parseDay(in.To, "to")
	if err != nil {
		return nil, err
	}
	if to.Before(from) {
		return nil, errors.New("to is before from")
	}
	if b := strings.TrimSpace(in.Brand); b != "" {
		brand = b
	}
	until := to.AddDate(0, 0, 1)
	rows, err := s.store.Q.AssistantRecoveryContactCounts(ctx, gen.AssistantRecoveryContactCountsParams{
		BrandSlug: brand,
		Since:     pgtype.Timestamptz{Time: from, Valid: true},
		Until:     pgtype.Timestamptz{Time: until, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"brand": brand, "from": in.From, "to": in.To,
		"note":                  "contacts = rows (one per checkout and channel); attempts = calls or sends including retries",
		"by_channel_and_status": rows}, nil
}

func (s *Server) assistantAbandoned(ctx context.Context, raw json.RawMessage, brand string) (any, error) {
	in, err := decodeInput[struct {
		Days  int    `json:"days"`
		Brand string `json:"brand"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if in.Days < 1 || in.Days > 60 {
		return nil, errors.New("days must be between 1 and 60")
	}
	if b := strings.TrimSpace(in.Brand); b != "" {
		brand = b
	}
	if s.shopify == nil {
		return nil, errors.New("Shopify is not configured on this server")
	}
	conn, err := s.store.Q.GetConnectionWithToken(ctx,
		gen.GetConnectionWithTokenParams{BrandSlug: brand, Provider: shopifyProvider})
	shop, token, connected := shopifyCredentials(conn, err)
	if !connected {
		return nil, fmt.Errorf("brand %s has no connected Shopify store", brand)
	}
	items, err := s.shopify.ListAbandonedCheckouts(ctx, shop, token, 0,
		time.Now().AddDate(0, 0, -in.Days))
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	completed, value := 0, 0.0
	newest := make([]map[string]any, 0, 15)
	for i, ck := range items {
		if ck.CompletedAt != nil {
			completed++
		}
		var amount float64
		_, _ = fmt.Sscanf(ck.TotalAmount, "%f", &amount)
		value += amount
		if i < 15 {
			newest = append(newest, map[string]any{"id": ck.ID, "name": ck.Name,
				"customer": ck.CustomerName, "city": ck.City, "total": ck.TotalAmount,
				"created_at": ck.CreatedAt.In(assistantZone).Format("2006-01-02 15:04"),
				"completed":  ck.CompletedAt != nil})
		}
	}
	return map[string]any{"brand": brand, "days": in.Days, "count": len(items),
		"completed_later": completed, "total_value": fmt.Sprintf("%.2f", value),
		"newest": newest}, nil
}

func (s *Server) assistantRegistry(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeInput[queryInput](raw)
	if err != nil {
		return nil, err
	}
	q, err := requireQuery(in.Query)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Q.AssistantFindRegistryProducts(ctx, q)
	if err != nil {
		return nil, err
	}
	return map[string]any{"products": rows, "found": len(rows)}, nil
}
