package httpapi

// A job whose order line was stored without a field gets it back once the
// line is corrected (T3DPS-117306: the plank lost its charm).

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

func TestIntegrationAJobRereadsItsFieldsFromTheOrder(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	s := NewServer(config.Settings{Environment: "development", AuthAudience: "tensor-core"},
		store, auth.NewGuards(newTokenMinter(t).verifier, ""), nil)

	props := func(charm bool) []map[string]string {
		p := []map[string]string{
			{"name": "STEP 3-", "value": "0 RED HEART"},
			{"name": "STEP 4-First Name-", "value": "YASH"},
			{"name": "STEP 5-Second Name", "value": "HARLEEN"},
		}
		if charm {
			p = append(p, map[string]string{"name": "Charm", "value": "Ghost Lovers"})
		}
		return p
	}
	line := func(charm bool) []map[string]any {
		return []map[string]any{{"product_id": "p", "sku": "DNP-BLU",
			"product_name": "Dual Name Plank - BLUE / NO LIGHT", "quantity": 1, "material": "PLA",
			"properties": props(charm)}}
	}
	order := seedOrder(t, store, 17306, line(false))
	if _, err := s.CreateJobsForOrder(ctx, order); err != nil {
		t.Fatalf("create jobs: %v", err)
	}
	var job gen.ProductionJob
	jobs, err := store.Q.ListProductionJobsForOrder(ctx, &order)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %v, %v", jobs, err)
	}
	job = jobs[0]

	// Nothing to change while the order still has the old line.
	if _, changed, err := s.refreshJobFieldsFromOrder(ctx, job); err != nil || changed {
		t.Fatalf("unchanged line: changed=%v err=%v", changed, err)
	}

	// The sync after the fix stores the line with its charm.
	fixed, _ := json.Marshal(line(true))
	if _, err := store.Pool.Exec(ctx, `UPDATE orders SET line_items = $1 WHERE id = $2`, fixed, order); err != nil {
		t.Fatalf("correct the line: %v", err)
	}
	got, changed, err := s.refreshJobFieldsFromOrder(ctx, job)
	if err != nil || !changed {
		t.Fatalf("corrected line: changed=%v err=%v", changed, err)
	}
	reloaded, err := store.Q.GetProductionJobByID(ctx, job.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, j := range []gen.ProductionJob{got, reloaded} {
		var p []production.LineProp
		_ = json.Unmarshal(j.PersonalisationProperties, &p)
		charm := ""
		for _, x := range p {
			if x.Name == "Charm" {
				charm = x.Value
			}
		}
		if charm != "Ghost Lovers" {
			t.Errorf("job fields %v, want the charm", p)
		}
	}
}
