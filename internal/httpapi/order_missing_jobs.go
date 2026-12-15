package httpapi

// Adding the jobs an order should have and does not.
//
// Job creation is all-or-nothing per order: once an order has any job,
// CreateJobsForOrder refuses it, so that a re-sync can never duplicate work.
// That left no way back for an order whose first pass built too little. Between
// 1 and 3 December 2026 a plank bought with a Globo add-on (a red heart, a
// charm) was taken for a pack: the add-on got a job and the plank got none
// (T3DPS-117286 to 117343; fixed in d571aee for new orders). Those orders sit
// "queued" for ever with nothing to print.
//
// This builds the order's jobs exactly as a fresh import would today, then keeps
// only the ones the order does not already have - matched by SKU, product and
// part, one for one - so running it twice, or on a healthy order, adds nothing.
//
// It does NOT open the customer's window. These are old orders and the customer
// already chose their values; a message about them now would be noise.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// jobIdentity is what makes two jobs of one order the same job.
func jobIdentity(sku, productName, partRole *string) string {
	role := strings.TrimSpace(deref(partRole))
	if role == "" {
		role = "body"
	}
	return strings.ToUpper(strings.TrimSpace(deref(sku))) + "|" +
		strings.ToLower(strings.TrimSpace(deref(productName))) + "|" + role
}

// missingJobParams returns the planned jobs that the existing ones do not cover.
// One existing job covers one planned job, so an order of three identical
// planks with one job still gets the other two.
func missingJobParams(
	planned []gen.InsertProductionJobParams, existing []gen.ProductionJob,
) []gen.InsertProductionJobParams {
	have := map[string]int{}
	for _, j := range existing {
		have[jobIdentity(j.Sku, j.ProductName, &j.PartRole)]++
	}
	out := make([]gen.InsertProductionJobParams, 0)
	for _, p := range planned {
		key := jobIdentity(p.Sku, p.ProductName, p.PartRole)
		if have[key] > 0 {
			have[key]--
			continue
		}
		out = append(out, p)
	}
	return out
}

// AddMissingJobsForOrder creates the jobs this order should have and does not.
func (s *Server) AddMissingJobsForOrder(ctx context.Context, orderID uuid.UUID) ([]gen.ProductionJob, error) {
	order, err := s.store.Q.GetOrderByID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("load order: %w", err)
	}
	if !ShouldCreateJobs(order) {
		return nil, fmt.Errorf("%s: %w", order.OrderNumber, ErrOrderOutsideRun)
	}
	var items []production.LineItem
	if err := json.Unmarshal(order.LineItems, &items); err != nil {
		return nil, fmt.Errorf("order line items are corrupt: %w", err)
	}
	planned, err := s.buildJobsForOrder(ctx, order, items)
	if err != nil {
		return nil, fmt.Errorf("prepare jobs: %w", err)
	}

	var created []gen.ProductionJob
	err = s.store.InTx(ctx, func(q *gen.Queries) error {
		// The same lock job creation takes, so this cannot race an import.
		if err := q.LockOrderForJobCreation(ctx, orderID.String()); err != nil {
			return err
		}
		existing, err := q.ListProductionJobsForOrder(ctx, &orderID)
		if err != nil {
			return err
		}
		for _, p := range missingJobParams(planned, existing) {
			job, err := q.InsertProductionJob(ctx, p)
			if err != nil {
				return err
			}
			if err := recordJobEvent(ctx, q, jobEvent{
				JobID: job.ID, EventType: production.EventJobCreated, ActorID: systemActor,
				Metadata: map[string]any{"order_id": orderID.String(), "reason": "missing_job_added"},
			}); err != nil {
				return err
			}
			created = append(created, job)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("insert jobs: %w", err)
	}
	return created, nil
}

// addMissingJobs is POST /production-jobs/from-order/:order_id/missing.
func (s *Server) addMissingJobs(c *gin.Context) {
	orderID, ok := parseUUIDParam(c, "order_id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	jobs, err := s.AddMissingJobsForOrder(ctx, orderID)
	if err != nil {
		switch {
		case errors.Is(err, ErrOrderOutsideRun):
			detail(c, http.StatusUnprocessableEntity,
				"This order is outside the current production run, so there is nothing to build from it.")
		case isNoRows(err):
			detail(c, http.StatusNotFound, "That order does not exist.")
		default:
			detail(c, http.StatusInternalServerError, "Could not add the missing production jobs.")
		}
		return
	}
	if len(jobs) > 0 {
		s.enqueueModelGeneration(ctx, jobs)
		s.triggerBatchPlanIfThresholdMet(ctx)
	}
	c.JSON(http.StatusCreated, s.productionJobsDTO(ctx, jobs))
}
