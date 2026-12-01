package httpapi

// A SKU linked in the registry to an uploaded design prints from that design,
// even when the design carries no SKU of its own.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/pricing"
)

func TestIntegrationRegistryLinkedDesignPrintsTheSKU(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `TRUNCATE products CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	_, variantID := seedProductWithVariant(t, store, "CCTG", "CCT-GINGERBREAD")

	insertDesign := func(name, status, key string, sku *string) uuid.UUID {
		id := uuid.New()
		if _, err := store.Pool.Exec(ctx, `
			INSERT INTO designs (id, brand_slug, name, created_by, status, stl_key, material, finish,
			                     units_per_bed, quality, infill_pct, sku)
			VALUES ($1, $2, $3, 'test', $4, $5, 'PLA Basics', 'none', 1, '0.24-standard', 15, $6)`,
			id, string(pricing.BrandGifting), name, status, key, sku); err != nil {
			t.Fatalf("design %s: %v", name, err)
		}
		if _, err := store.Pool.Exec(ctx, `
			INSERT INTO file_assets (id, filename, content_type, size_bytes, storage_key, is_template, uploaded_by,
			                         bbox_x_mm, bbox_y_mm, bbox_z_mm)
			VALUES ($1, $2, 'model/3mf', 1, $3, false, 'test', 32, 70, 1.88)`, uuid.New(), key, key); err != nil {
			t.Fatalf("file %s: %v", key, err)
		}
		return id
	}
	// An older design still claiming the SKU, and the one the registry links.
	old := "CCT-GINGERBREAD"
	insertDesign("old gingerbread", "approved", "designs/old.3mf", &old)
	// Only priced, never approved: a registry link is a deliberate choice of file.
	linked := insertDesign("Gingerbread - 1 topper", "priced", "designs/cct/gingerbread.3mf", nil)

	s := NewServer(config.Settings{Environment: "development", AuthAudience: "tensor-core"},
		store, auth.NewGuards(newTokenMinter(t).verifier, ""), nil)
	sku := "CCT-GINGERBREAD"

	// Not linked yet: the design's own SKU answers, as it always has.
	if m := s.matchDesignForSKU(ctx, &sku); m.Design == nil || m.Design.DesignID == linked {
		t.Fatalf("unlinked SKU matched %+v, want the design carrying the SKU", m)
	}

	if _, err := store.Pool.Exec(ctx, `
		INSERT INTO variant_designs (id, variant_id, role, design_id, version, status)
		VALUES ($1, $2, 'body', $3, 1, 'active')`, uuid.New(), variantID, linked); err != nil {
		t.Fatalf("link: %v", err)
	}
	m := s.matchDesignForSKU(ctx, &sku)
	if m.Design == nil || m.Design.DesignID != linked {
		t.Fatalf("linked SKU matched %+v, want the registry's design %s", m, linked)
	}
	if m.Design.PrintFileID == nil {
		t.Errorf("the linked design's file was not given to the job")
	}
}
