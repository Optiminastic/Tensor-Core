package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/production"
	"github.com/Optiminastic/tensor-core/internal/slicing"
)

// matchDesignForSKU is the Validation stage's SKU-matching step: it looks up
// an approved design by SKU and assembles the print facts a matched job
// should snapshot (material, colours, STL, printer profile, slice metrics).
// A nil Design comes back with a Reason from the Issue* taxonomy instead of
// an error - the caller creates the job anyway, flagged with that reason,
// never silently drops it.
func (s *Server) matchDesignForSKU(ctx context.Context, sku *string) production.MatchResult {
	if sku == nil || strings.TrimSpace(*sku) == "" {
		return production.MatchResult{Reason: production.IssueSKUMissing}
	}
	// The registry's link first: an operator pointing a SKU at an uploaded
	// design is the deliberate answer to "what prints this". The design's
	// own SKU field is the older route and still answers for every product
	// nobody has linked.
	d, ok := s.registryLinkedDesign(ctx, *sku)
	if !ok {
		found, err := s.store.Q.GetDesignBySKU(ctx, sku)
		if err != nil {
			return production.MatchResult{Reason: production.IssueNoApprovedDesign}
		}
		d = found
	}

	fileID, bboxX, bboxY, bboxZ, ok := s.getOrCreateFileAssetForDesign(ctx, d)
	if !ok {
		return production.MatchResult{Reason: production.IssueSTLMissing}
	}

	colours := colourSetOf(d.Colour)
	// A multi-colour model file knows its colours better than the design's
	// one colour field: a cake topper with icing and a bow prints in three,
	// and colour decides which printer can take the bed.
	if fromFile := s.designFileColours(ctx, d.StlKey); len(fromFile) > 0 {
		colours = fromFile
	}
	facts := &production.DesignFacts{
		DesignID: d.ID, Material: d.Material, Colours: colours, PrintFileID: fileID,
		QualityMM: slicing.LayerHeightMM(d.Quality),
		BboxXMM:   bboxX, BboxYMM: bboxY, BboxZMM: bboxZ,
	}

	if m, err := s.store.Q.GetLatestMetricsForDesign(ctx, d.ID); err == nil {
		minutes := int(m.PrintTimeHr * 60)
		grams := m.FilamentG
		facts.PrintTimeMin, facts.FilamentGrams = &minutes, &grams
		facts.SupportWeightG, facts.PurgeWeightG = &m.SupportG, &m.PurgeG
		colourCount := int(m.ColourChanges)
		facts.ColourCount = &colourCount
		facts.SupportUsed, facts.InfillPct = &m.SupportUsed, &m.InfillDensityPct
	}

	if d.MachineID != nil {
		if p, err := s.store.Q.GetMachineProfileFull(ctx, *d.MachineID); err == nil {
			facts.LeftNozzleMM, facts.MachineFamily = &p.NozzleMm, p.Family
			facts.RightNozzleMM = db.NumFloatPtr(p.RightNozzleMm)
			flow := flowPercent(p.Flow)
			facts.FlowPct = &flow
		}
	}

	return production.MatchResult{Design: facts}
}

// registryLinkedDesign is the uploaded design the registry says prints this
// SKU, when it says one.
//
// A non-personalised product - a plain cake topper - is printed from the
// designer's ready 3MF: uploaded on the Designs page, then linked to the SKU
// in the registry. Any status counts. The link is somebody's explicit choice
// of file, and printing needs the file, not the pricing an approval is about.
// The preview role is skipped: it is drawn for the customer, never printed.
func (s *Server) registryLinkedDesign(ctx context.Context, sku string) (gen.GetDesignBySKURow, bool) {
	variant, err := s.store.Q.FindVariantBySKU(ctx, strings.TrimSpace(sku))
	if err != nil {
		return gen.GetDesignBySKURow{}, false
	}
	rows, err := s.store.Q.ListVariantDesigns(ctx, variant.ID)
	if err != nil {
		return gen.GetDesignBySKURow{}, false
	}
	for _, r := range rows {
		if r.DesignID == nil || strings.EqualFold(r.Role, designRolePreview) {
			continue
		}
		d, err := s.store.Q.GetDesignByID(ctx, *r.DesignID)
		if err != nil {
			continue
		}
		return gen.GetDesignBySKURow(d), true
	}
	return gen.GetDesignBySKURow{}, false
}

// designFileColoursCache holds the colours read from each design file, by
// storage key. A key names one uploaded file and is never overwritten (a new
// upload is a new key), so an answer never goes stale; caching it saves a
// download per job for a pack that makes ten of them at once.
var designFileColoursCache sync.Map

// designFileColours is every colour a 3MF design file prints in, or nil for an
// STL, an unreadable file, or one that names no colours - the caller then keeps
// the design's own colour, as before.
func (s *Server) designFileColours(ctx context.Context, key string) []string {
	if !strings.EqualFold(filepath.Ext(key), ".3mf") || s.storage == nil {
		return nil
	}
	if cached, ok := designFileColoursCache.Load(key); ok {
		return cached.([]string)
	}
	tmp, err := os.CreateTemp("", "tensor-design-colours-*.3mf")
	if err != nil {
		return nil
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := s.storage.Download(ctx, key, tmpPath); err != nil {
		return nil
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil
	}
	parts, err := meshio.Read3MF(data)
	if err != nil {
		return nil
	}
	colours := modelColours(parts)
	designFileColoursCache.Store(key, colours)
	return colours
}

// colourSetOf wraps a design's single colour string into the one-element
// colours[] a job snapshots - designs don't yet have their own multi-colour
// concept (out of scope; see the plan's confirmed decisions).
func colourSetOf(colour *string) []string {
	if colour == nil || strings.TrimSpace(*colour) == "" {
		return []string{}
	}
	return []string{*colour}
}

// flowPercent converts machine_profiles.flow's categorical value into an
// approximate numeric percentage for the job snapshot. Bambu's "high flow"
// nozzles push roughly 30% more volume than standard - not a precise
// per-nozzle figure, but a reasonable placeholder until a real per-profile
// number is tracked.
func flowPercent(flow string) float64 {
	if flow == "high_flow" {
		return 130
	}
	return 100
}

// getOrCreateFileAssetForDesign resolves the file_assets row for a design's
// STL, downloading it and computing its bounding box on first use (an
// approved design is never re-created after upload, so the design's own
// stl_key is a stable cache key across jobs). Also surfaces the bbox it just
// measured or found cached, so matchDesignForSKU doesn't need a second
// lookup to snapshot it onto the job. Returns ok=false when the object can't
// be read or its bbox can't be measured.
func (s *Server) getOrCreateFileAssetForDesign(
	ctx context.Context, d gen.GetDesignBySKURow,
) (fileID *uuid.UUID, bboxX, bboxY, bboxZ *float64, ok bool) {
	if existing, err := s.store.Q.GetFileAssetByStorageKey(ctx, d.StlKey); err == nil {
		id := existing.ID
		return &id, db.NumFloatPtr(existing.BboxXMm), db.NumFloatPtr(existing.BboxYMm), db.NumFloatPtr(existing.BboxZMm), true
	}
	if s.storage == nil {
		return nil, nil, nil, nil, false
	}

	ext := filepath.Ext(d.StlKey)
	tmp, err := os.CreateTemp("", "tensor-design-*"+ext)
	if err != nil {
		return nil, nil, nil, nil, false
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := s.storage.Download(ctx, d.StlKey, tmpPath); err != nil {
		return nil, nil, nil, nil, false
	}
	bx, by, bz := modelBBox(tmpPath, ext)
	if bx == nil || by == nil || bz == nil {
		return nil, nil, nil, nil, false
	}

	row, err := s.store.Q.InsertFileAsset(ctx, gen.InsertFileAssetParams{
		ID: uuid.New(), Filename: filepath.Base(d.StlKey), ContentType: "application/octet-stream",
		SizeBytes: fileSize(tmpPath), StorageKey: d.StlKey, IsTemplate: false, UploadedBy: "system",
		BboxXMm: bx, BboxYMm: by, BboxZMm: bz,
	})
	if err != nil {
		return nil, nil, nil, nil, false
	}
	return &row.ID, bx, by, bz, true
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
