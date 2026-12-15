package httpapi

// An order that got too few jobs - the plank of a plank-plus-add-on order
// imported between 1 and 3 December 2026 - gets the missing ones, and only
// those, however many times it is asked.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

func strp(s string) *string { return &s }

func TestMissingJobParamsCountsOneForOne(t *testing.T) {
	plank := gen.InsertProductionJobParams{Sku: strp("DNP-BLU"), ProductName: strp("Dual Name Plank")}
	heart := gen.InsertProductionJobParams{ProductName: strp("Add-on Red Heart - 1 RED HEART")}
	existing := []gen.ProductionJob{
		{Sku: nil, ProductName: strp("add-on red heart - 1 red heart"), PartRole: "body"},
		{Sku: strp("dnp-blu"), ProductName: strp("Dual Name Plank"), PartRole: "body"},
	}
	got := missingJobParams([]gen.InsertProductionJobParams{plank, plank, heart}, existing)
	if len(got) != 1 || deref(got[0].Sku) != "DNP-BLU" {
		t.Fatalf("missing = %v, want the second plank only", got)
	}
}

func TestIntegrationAnOrderGetsTheJobsItIsMissing(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	s := NewServer(config.Settings{Environment: "development", AuthAudience: "tensor-core"},
		store, auth.NewGuards(newTokenMinter(t).verifier, ""), nil)

	order := seedOrder(t, store, 17310, []map[string]any{
		{"product_id": "p", "sku": "PDNP-PUR", "product_name": "PREMIUM DUAL NAME PLANK - Purple", "quantity": 1, "material": "PLA"},
		{"product_id": "h", "product_name": "Add-on Red Heart - 2 RED HEART", "quantity": 1, "material": "PLA"},
	})
	if _, err := s.CreateJobsForOrder(ctx, order); err != nil {
		t.Fatalf("create jobs: %v", err)
	}
	// What the December bug left behind: the add-on's job and no plank.
	if _, err := store.Pool.Exec(ctx,
		`DELETE FROM production_jobs WHERE order_id = $1 AND sku = 'PDNP-PUR'`, order); err != nil {
		t.Fatalf("drop the plank job: %v", err)
	}

	added, err := s.AddMissingJobsForOrder(ctx, order)
	if err != nil {
		t.Fatalf("add missing: %v", err)
	}
	if len(added) != 1 || deref(added[0].Sku) != "PDNP-PUR" {
		t.Fatalf("added %d jobs (%v), want the plank alone", len(added), added)
	}
	if n := len(jobNumbersForOrder(t, store, order)); n != 2 {
		t.Fatalf("order has %d jobs, want 2", n)
	}

	again, err := s.AddMissingJobsForOrder(ctx, order)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(again) != 0 {
		t.Errorf("a second run added %d more jobs", len(again))
	}

	if _, err := s.AddMissingJobsForOrder(ctx, uuid.New()); !isNoRows(err) {
		t.Errorf("unknown order: err = %v, want not found", err)
	}
}
