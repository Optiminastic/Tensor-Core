package httpapi

// Rebuild model on a job whose SKU prints a registry .3mf attaches that file,
// for a job created before the product was set up.

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

func TestIntegrationRebuildAttachesTheRegistryReadyModel(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	_, variantID := seedProductWithVariant(t, store, "CCT-GINGERBREAD", "CCT-GINGERBREAD")
	fileID := uuid.New()
	exec(`INSERT INTO file_assets (id, filename, content_type, size_bytes, storage_key, is_template, uploaded_by,
	                               bbox_x_mm, bbox_y_mm, bbox_z_mm)
	      VALUES ($1, 'cct_gingerbread.3mf', 'model/3mf', 1, 'templates/cct_gingerbread/x.3mf', false, 't', 32, 70, 1.88)`, fileID)
	exec(`INSERT INTO design_templates (id, template_key, file_id, version, status, uploaded_by)
	      VALUES ($1, 'cct_gingerbread', $2, 1, 'active', 't')`, uuid.New(), fileID)
	exec(`INSERT INTO variant_designs (id, variant_id, role, template_key, version, status)
	      VALUES ($1, $2, 'body', 'cct_gingerbread', 1, 'active')`, uuid.New(), variantID)

	// The job as an order that arrived before the setup left it: no model.
	jobID := uuid.New()
	exec(`INSERT INTO orders (id, shopify_order_id, order_number, financial_status, total_price, currency, line_items, status)
	      VALUES ('00000000-0000-0000-0000-0000000000c9', 9, 'T-9', 'paid', 0, 'INR', '[]', 'imported')`)
	exec(`INSERT INTO production_jobs (id, job_number, description, order_id, sku, product_name, issue_reason)
	      VALUES ($1, 'J-9', 'x', '00000000-0000-0000-0000-0000000000c9', 'CCT-GINGERBREAD', 'Gingerbread', 'no_approved_design')`, jobID)

	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionUpdate.Key()})

	rec := doJSON(router, http.MethodPost, "/production-jobs/"+jobID.String()+"/rerender", token, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("rebuild = %d %s, want 202", rec.Code, rec.Body.String())
	}
	job, err := store.Q.GetProductionJobByID(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.PrintFileID == nil || *job.PrintFileID != fileID {
		t.Errorf("print file = %v, want the registry .3mf %s", job.PrintFileID, fileID)
	}
	if job.IssueReason != nil {
		t.Errorf("issue reason %q still set; the file is the remedy", *job.IssueReason)
	}
}
