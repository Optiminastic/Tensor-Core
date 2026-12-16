package httpapi

// Re-reading a job's fields from its order.
//
// A job copies its line's fields when it is created and renders from that
// copy for ever after. When the order's line was stored wrong and is later
// corrected - a Shopify sync after a fix - the job keeps the wrong copy, and
// Rebuild re-renders the same wrong model. T3DPS-117306's plank was stored
// without "Charm: Ghost Lovers" (a bundle line trimmed to its mapped fields),
// so its job printed a plain plank.
//
// Rebuild with ?from_order=1 plans the order's jobs exactly as a fresh import
// would and gives this job the fields of the one that matches it. Opt-in: a
// field the shop or the customer corrected on the job itself is never thrown
// away by an ordinary Rebuild.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// errFieldsAmbiguous: the order has several jobs like this one with different
// fields, so which line it came from cannot be told.
var errFieldsAmbiguous = errors.New(
	"this order has several jobs like this one with different details, so Tensor cannot tell which line it came from")

// refreshJobFieldsFromOrder gives a job the fields its order line has today.
// Reports whether anything changed.
func (s *Server) refreshJobFieldsFromOrder(ctx context.Context, job gen.ProductionJob) (gen.ProductionJob, bool, error) {
	if job.OrderID == nil {
		return job, false, nil
	}
	order, err := s.store.Q.GetOrderByID(ctx, *job.OrderID)
	if err != nil {
		return job, false, fmt.Errorf("load order: %w", err)
	}
	var items []production.LineItem
	if err := json.Unmarshal(order.LineItems, &items); err != nil {
		return job, false, fmt.Errorf("order line items are corrupt: %w", err)
	}
	planned, err := s.buildJobsForOrder(ctx, order, items)
	if err != nil {
		return job, false, fmt.Errorf("plan jobs: %w", err)
	}
	want := jobIdentity(job.Sku, job.ProductName, &job.PartRole)
	var fields []byte
	found := false
	for _, p := range planned {
		if jobIdentity(p.Sku, p.ProductName, p.PartRole) != want {
			continue
		}
		if found && !sameJSON(fields, p.PersonalisationProperties) {
			return job, false, errFieldsAmbiguous
		}
		fields, found = p.PersonalisationProperties, true
	}
	if !found || len(fields) == 0 || sameJSON(fields, job.PersonalisationProperties) {
		return job, false, nil
	}
	if _, err := s.store.Pool.Exec(ctx,
		`UPDATE production_jobs SET personalisation_properties = $1, updated_at = now() WHERE id = $2`,
		fields, job.ID); err != nil {
		return job, false, fmt.Errorf("save fields: %w", err)
	}
	job.PersonalisationProperties = fields
	return job, true, nil
}

// sameJSON reports whether two JSON documents hold the same value.
func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return bytes.Equal(ja, jb)
}
