package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/bedpack"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/orientation"
	"github.com/Optiminastic/tensor-core/internal/production"
)

type batchResponse struct {
	ID                          string     `json:"id"`
	BatchNumber                 string     `json:"batch_number"`
	MachineID                   *string    `json:"machine_id"`
	Status                      string     `json:"status"`
	ApprovedBy                  *string    `json:"approved_by"`
	ApprovedAt                  *time.Time `json:"approved_at"`
	MaterialShortage            bool       `json:"material_shortage"`
	MergedFileID                *string    `json:"merged_file_id"`
	PreviewFileID               *string    `json:"preview_file_id"`
	UnitsPerBed                 *int32     `json:"units_per_bed"`
	TotalPrintTimeMinutes       *int32     `json:"total_print_time_minutes"`
	EffectiveTimePerUnitMinutes *float64   `json:"effective_time_per_unit_minutes"`
	TotalFilamentGrams          *float64   `json:"total_filament_grams"`
	BedUtilizationPercent       *float64   `json:"bed_utilization_percent"`
	PackingStrategy             *string    `json:"packing_strategy"`
	CreatedAt                   time.Time  `json:"created_at"`
	UpdatedAt                   time.Time  `json:"updated_at"`
	JobsCount                   *int64     `json:"jobs_count,omitempty"`
	// OrderNumbers is which Shopify orders are on this bed, ascending and
	// deduplicated - what the Batches table's Jobs column renders as tags.
	// Carried on the list response, where jobs_count deliberately is not: the
	// question standing at a printer is whose work is on the plate.
	OrderNumbers []string `json:"order_numbers,omitempty"`
	// HasPriority is true when ANY plank on this bed came from an order that
	// paid for priority dispatch, which is what the Batches table's Priority
	// tab filters on. Any rather than all: a bed carrying one priority plank
	// IS the bed somebody is waiting on, and colour batching mixes a priority
	// order in with three standard ones as a matter of course.
	HasPriority bool `json:"has_priority"`
	// PriorityOrderNumbers is the subset of OrderNumbers that paid for priority
	// dispatch, so the Jobs column can tint those tags without the frontend
	// having to know the shipping rule.
	PriorityOrderNumbers []string `json:"priority_order_numbers,omitempty"`
	// Colours is the distinct filament colours on this bed, with the swatch to
	// draw each one. One entry under colour batching; more only on a
	// hand-assembled batch.
	Colours []BatchColour `json:"colours,omitempty"`
	// OccupiedAreaMm2/FreeAreaMm2 are derived from BedUtilizationPercent at
	// response time (bedpack.BedXMM*BedYMM is the same denominator the
	// percentage was computed against) - no new column, cheap on every
	// response including list views.
	OccupiedAreaMm2 *float64 `json:"occupied_area_mm2"`
	FreeAreaMm2     *float64 `json:"free_area_mm2"`
	// PlateBbox* is the merged plate's overall combined size, in mm - only
	// attached on the single-batch GET (see attachPlateBbox), never on list
	// responses, so listing batches never pays for a per-row file lookup.
	PlateBboxXMm *float64 `json:"plate_bbox_x_mm,omitempty"`
	PlateBboxYMm *float64 `json:"plate_bbox_y_mm,omitempty"`
	PlateBboxZMm *float64 `json:"plate_bbox_z_mm,omitempty"`
	// PlateSlicedAt says whether TotalPrintTimeMinutes is a measurement of
	// this actual bed or batchTimeFromJobs' MAX-of-jobs approximation. Null
	// means the latter - the plate slice has not run, is still queued, or
	// failed (in which case PlateSliceError says why).
	PlateSlicedAt   *time.Time `json:"plate_sliced_at"`
	PlateSliceError *string    `json:"plate_slice_error"`
	// PrintError is why the batch never reached the printer, in BambuBuddy's
	// own words where it gave any. Null on a batch that printed or was never
	// sent - the two are told apart by whether it is Locked and unqueued.
	PrintError *string `json:"print_error"`
	// AutoQueue reports whether Tensor sends a locked bed to a printer by
	// itself. Answered here rather than left to the browser: whether a person
	// still has to press Queue depends on a server flag the browser cannot see,
	// and a UI that guessed would either hide the only way to send a bed or
	// keep offering a button for work already done.
	AutoQueue bool `json:"auto_queue"`
	// Stage is where the bed is between locking and coming off the printer,
	// derived from the dispatcher's own marker columns - see batch_stage.go.
	//
	// status says 'open' for a bed uploading, a bed slicing, a bed sitting in a
	// printer's queue and a bed waiting on a spool nobody has loaded. Those are
	// four different things to an operator and one word on the board, which is
	// why a locked bed looked identical whether it was working or stuck.
	//
	// Derived, never stored: there is no stage column to fall out of step with
	// the markers, and the Kanban keeps its four draggable statuses.
	Stage      string `json:"stage"`
	StageLabel string `json:"stage_label"`
	// QueueItemID is BambuBuddy's queue item, so a sent batch can be followed
	// rather than only observed at the moment of sending.
	QueueItemID *int32 `json:"queue_item_id"`
	// Measured on the merged plate, present only once it has been sliced.
	// Support and purge in particular are properties of the combined plate
	// rather than of any single job on it, which is why they cannot be summed
	// from per-job estimates.
	TotalLayers      *int32          `json:"total_layers"`
	SupportGrams     *float64        `json:"support_grams"`
	PurgeGrams       *float64        `json:"purge_grams"`
	ColourChanges    *int32          `json:"colour_changes"`
	FilamentByColour json.RawMessage `json:"filament_by_colour"`
}

func (s *Server) batchDTO(b gen.Batch) batchResponse {
	utilisation := db.NumFloatPtr(b.BedUtilizationPercent)
	occupied, free := occupiedFreeArea(utilisation)
	stage := batchStageOf(b, time.Now())
	return batchResponse{
		ID: b.ID.String(), BatchNumber: b.BatchNumber, MachineID: uuidPtrStr(b.MachineID),
		Status: b.Status, ApprovedBy: b.ApprovedBy, ApprovedAt: db.TimePtr(b.ApprovedAt),
		MaterialShortage: b.MaterialShortage, MergedFileID: uuidPtrStr(b.MergedFileID),
		PreviewFileID: uuidPtrStr(b.PreviewFileID), UnitsPerBed: b.UnitsPerBed,
		TotalPrintTimeMinutes: b.TotalPrintTimeMinutes, EffectiveTimePerUnitMinutes: db.NumFloatPtr(b.EffectiveTimePerUnitMinutes),
		TotalFilamentGrams: db.NumFloatPtr(b.TotalFilamentGrams), BedUtilizationPercent: utilisation,
		OccupiedAreaMm2: occupied, FreeAreaMm2: free,
		PackingStrategy: b.PackingStrategy, CreatedAt: db.Time(b.CreatedAt), UpdatedAt: db.Time(b.UpdatedAt),
		PlateSlicedAt: db.TimePtr(b.PlateSlicedAt), PlateSliceError: b.PlateSliceError,
		PrintError: b.PrintError, QueueItemID: b.QueueItemID,
		Stage: string(stage), StageLabel: stageLabel[stage],
		AutoQueue:   s.cfg.BatchAutoDispatch,
		TotalLayers: b.TotalLayers, SupportGrams: db.NumFloatPtr(b.SupportGrams),
		PurgeGrams: db.NumFloatPtr(b.PurgeGrams), ColourChanges: b.ColourChanges,
		FilamentByColour: rawOrEmptyArray(b.FilamentByColour),
	}
}

// rawOrEmptyArray keeps a null or empty JSONB column rendering as [] rather
// than null, so the frontend's array schema never has to special-case it.
func rawOrEmptyArray(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("[]")
	}
	return raw
}

// occupiedFreeArea derives absolute occupied/free mm^2 from a utilisation
// percentage, against the same full-nominal-bed denominator
// bedpack.UtilisationPercent used to compute that percentage in the first
// place - so the three numbers can never disagree with each other.
func occupiedFreeArea(percent *float64) (occupied, free *float64) {
	if percent == nil {
		return nil, nil
	}
	const bedAreaMM2 = bedpack.BedXMM * bedpack.BedYMM
	o := *percent / 100 * bedAreaMM2
	f := bedAreaMM2 - o
	if f < 0 {
		f = 0
	}
	return &o, &f
}

func (s *Server) registerBatches(r *gin.Engine) {
	g := r.Group("/batches")
	g.Use(s.guards.RequireUser())
	g.GET("", s.guards.RequirePermission(auth.BatchRead.Key()), s.listBatches)
	g.POST("", s.guards.RequirePermission(auth.BatchManage.Key()), s.createBatch)
	g.POST("/auto-create", s.guards.RequirePermission(auth.BatchManage.Key()), s.autoCreateBatches)
	// Building a bed by hand: the pool to choose from, and the bed itself. Both
	// behind batch:manage - choosing what prints together IS managing batches,
	// whoever the chooser is.
	g.GET("/batchable-jobs", s.guards.RequirePermission(auth.BatchManage.Key()), s.listBatchableJobs)
	g.POST("/custom", s.guards.RequirePermission(auth.BatchManage.Key()), s.createCustomBatch)
	g.GET("/:id", s.guards.RequirePermission(auth.BatchRead.Key()), s.getBatch)
	g.PATCH("/:id", s.guards.RequirePermission(auth.BatchManage.Key()), s.patchBatch)
	g.GET("/:id/preview", s.guards.RequirePermission(auth.BatchRead.Key()), s.previewBatch)
	g.POST("/:id/approve", s.guards.RequirePermission(auth.BatchManage.Key()), s.approveBatch)
	// Queueing a bed is now a choice an operator makes, not one Tensor makes
	// for them: queue-options reports which printers hold the bed's colours,
	// and queue sends it to the one they picked.
	g.GET("/:id/queue-options", s.guards.RequirePermission(auth.BatchRead.Key()), s.batchQueueOptions)
	g.POST("/:id/queue", s.guards.RequirePermission(auth.BatchManage.Key()), s.queueBatchToMachine)
	g.POST("/:id/rebuild", s.guards.RequirePermission(auth.BatchManage.Key()), s.rebuildBatchModels)
	g.POST("/:id/reprint", s.guards.RequirePermission(auth.BatchManage.Key()), s.reprintBatchJobs)
	g.DELETE("/:id", s.guards.RequirePermission(auth.BatchManage.Key()), s.deleteBatch)
	g.GET("/:id/compatible-jobs", s.guards.RequirePermission(auth.BatchManage.Key()), s.listCompatibleJobs)
	g.POST("/:id/jobs", s.guards.RequirePermission(auth.BatchManage.Key()), s.addJobsToBatch)
	g.DELETE("/:id/jobs/:jobId", s.guards.RequirePermission(auth.BatchManage.Key()), s.removeJobFromBatch)
	// Finishing a bed is a selection of planks, not a switch - see
	// batch_complete_jobs.go.
	g.POST("/:id/jobs/complete", s.guards.RequirePermission(auth.BatchManage.Key()), s.completeBatchJobs)
	s.registerBatchPrint(g)
}

func (s *Server) listBatches(c *gin.Context) {
	// ?page=N is a batch table's numbered page (batches_table.go), filtered
	// and cut in Postgres; without it the list answers as it always has.
	if numbered, paged, ok := parseOffsetPage(c); !ok {
		return
	} else if paged {
		s.listBatchesTable(c, numbered)
		return
	}
	page, ok := parsePageParams(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if !page.paginate {
		rows, err := s.store.Q.ListBatches(ctx, searchParam(c))
		if err != nil {
			// Logged, not just answered. "Could not list batches." on its own
			// tells an operator nothing and leaves whoever is diagnosing it
			// with no cause at all - which is exactly the position a 500 on
			// this page left us in.
			obs.FromContext(ctx).Error("could not list batches", "error", err)
			detail(c, http.StatusInternalServerError, "Could not list batches.")
			return
		}
		out := make([]batchResponse, 0, len(rows))
		for _, b := range rows {
			out = append(out, s.batchDTO(b))
		}
		c.JSON(http.StatusOK, s.decorateBatches(ctx, out, batchIDsOf(rows)))
		return
	}
	rows, err := s.store.Q.ListBatchesPage(ctx, gen.ListBatchesPageParams{
		CursorCreatedAt: page.cursorTS, CursorID: page.cursorID, PageLimit: page.limit,
		Search: searchParam(c),
	})
	if err != nil {
		obs.FromContext(ctx).Error("could not list batches (paged)", "error", err)
		detail(c, http.StatusInternalServerError, "Could not list batches.")
		return
	}
	out := make([]batchResponse, 0, len(rows))
	for _, b := range rows {
		out = append(out, s.batchDTO(b))
	}
	if n := len(rows); n > 0 {
		setNextCursor(c, n, page.limit, db.Time(rows[n-1].CreatedAt), rows[n-1].ID)
	}
	c.JSON(http.StatusOK, s.decorateBatches(ctx, out, batchIDsOf(rows)))
}

type createBatchRequest struct {
	MachineID *string `json:"machine_id"`
}

func (s *Server) createBatch(c *gin.Context) {
	var req createBatchRequest
	if !bindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	machineID, ok := s.resolveOptionalMachine(c, req.MachineID)
	if !ok {
		return
	}
	number, err := s.store.Q.NextBatchNumber(ctx)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not generate a batch number.")
		return
	}
	b, err := s.store.Q.InsertBatch(ctx, gen.InsertBatchParams{
		ID: uuid.New(), BatchNumber: number, MachineID: machineID, Status: production.BatchOpen,
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not create the batch.")
		return
	}
	c.JSON(http.StatusCreated, s.batchDTO(b))
}

type patchBatchRequest struct {
	Status    *string `json:"status"`
	MachineID *string `json:"machine_id"`
}

func (s *Server) patchBatch(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	body, ok := readBody(c)
	if !ok {
		return
	}
	var req patchBatchRequest
	if err := bindRawJSON(body, &req); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The request body is invalid.")
		return
	}
	ctx := c.Request.Context()

	params := gen.UpdateBatchParams{ID: id}
	if req.Status != nil {
		if !production.ValidBatchStatusTarget(*req.Status) {
			detail(c, http.StatusUnprocessableEntity, "That batch status is not valid.")
			return
		}
		params.Status = req.Status
	}
	if req.MachineID != nil {
		machineID, ok := s.resolveOptionalMachine(c, req.MachineID)
		if !ok {
			return
		}
		params.SetMachineID = true
		params.MachineID = machineID
	}
	batch, err := s.store.Q.GetBatchByID(ctx, id)
	if err != nil {
		dbError(c, err, "That batch does not exist.", "Could not load the batch.")
		return
	}
	// A locked bed's machine is not a preference any more. Approval reserved
	// that machine's filament, stamped it on the batch and sliced the plate for
	// it; moving it afterwards would leave the reservation on one printer and
	// the plate on another. Its status may still advance - that is how an
	// operator marks the bed Done - so only the machine is refused here.
	if params.SetMachineID && batch.Status != production.BatchPendingApproval {
		detail(c, http.StatusConflict,
			"This batch is locked; its machine can no longer be changed.")
		return
	}
	completing := req.Status != nil && *req.Status == production.BatchCompleted

	b, err := s.updateBatchAnd(ctx, params, completing)
	if err != nil {
		writeStatusError(c, err, "Could not update the batch.")
		return
	}
	c.JSON(http.StatusOK, s.batchDTO(b))
}

func (s *Server) getBatch(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	b, err := s.store.Q.GetBatchByID(ctx, id)
	if err != nil {
		dbError(c, err, "That batch does not exist.", "Could not load the batch.")
		return
	}
	dto := s.batchDTO(b)
	if count, err := s.store.Q.CountJobsInBatch(ctx, &id); err == nil {
		dto.JobsCount = &count
	}
	// Also on the detail, so the batch's own page names the same orders its row
	// in the table does.
	if one := s.decorateBatches(ctx, []batchResponse{dto}, []uuid.UUID{id}); len(one) == 1 {
		dto.OrderNumbers, dto.Colours = one[0].OrderNumbers, one[0].Colours
	}
	s.attachPlateBbox(ctx, &dto, b.MergedFileID, b.PreviewFileID)
	c.JSON(http.StatusOK, dto)
}

// attachPlateBbox best-effort loads the merged plate's overall dimensions
// (the approved merged file if the batch has one, else the Draft preview) so
// the batch detail page can show how much of the bed the combined plate
// actually uses. Never fails the response - a missing or not-yet-built file
// just leaves the fields nil.
func (s *Server) attachPlateBbox(ctx context.Context, dto *batchResponse, mergedFileID, previewFileID *uuid.UUID) {
	fileID := mergedFileID
	if fileID == nil {
		fileID = previewFileID
	}
	if fileID == nil {
		return
	}
	file, err := s.store.Q.GetFileAsset(ctx, *fileID)
	if err != nil {
		return
	}
	dto.PlateBboxXMm = db.NumFloatPtr(file.BboxXMm)
	dto.PlateBboxYMm = db.NumFloatPtr(file.BboxYMm)
	dto.PlateBboxZMm = db.NumFloatPtr(file.BboxZMm)
}

type autoCreateResponse struct {
	Created     []batchResponse          `json:"created"`
	Unbatchable []production.Unbatchable `json:"unbatchable"`
	// Held is every compatible, packed partition that landed under the
	// utilisation target with no override yet - not created, jobs stay
	// queued for the next run (see AutoCreateBatches/shouldCreateBatch).
	Held []heldPartitionResponse `json:"held"`
}

// heldPartitionResponse is production.PlannedBatch reduced to what a caller
// needs to know about a held (not yet created) partition.
type heldPartitionResponse struct {
	JobsCount             int     `json:"jobs_count"`
	BedUtilizationPercent float64 `json:"bed_utilization_percent"`
}

func heldDTO(held []production.PlannedBatch) []heldPartitionResponse {
	out := make([]heldPartitionResponse, 0, len(held))
	for _, h := range held {
		out = append(out, heldPartitionResponse{
			JobsCount: len(h.Jobs), BedUtilizationPercent: h.BedUtilisationPercent,
		})
	}
	return out
}

func (s *Server) autoCreateBatches(c *gin.Context) {
	// No storage needed here: footprints come from the file_assets bbox in the DB.
	// Merging the plate STL (which needs storage) happens at preview/approve.
	created, unbatchable, held, err := s.AutoCreateBatches(c.Request.Context())
	switch {
	case errors.Is(err, errListBatchableJobs):
		detail(c, http.StatusInternalServerError, "Could not read batchable jobs.")
		return
	case errors.Is(err, errPlanBatchableJobs):
		detail(c, http.StatusInternalServerError, "Could not read the jobs' print files.")
		return
	case err != nil:
		detail(c, http.StatusInternalServerError, "Could not create the batches.")
		return
	}

	out := make([]batchResponse, 0, len(created))
	for _, b := range created {
		out = append(out, s.batchDTO(b))
	}
	c.JSON(http.StatusOK, autoCreateResponse{Created: out, Unbatchable: unbatchable, Held: heldDTO(held)})
}

func (s *Server) previewBatch(c *gin.Context) {
	if !s.filesReady(c) {
		return
	}
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	batch, err := s.store.Q.GetBatchByID(ctx, id)
	if err != nil {
		dbError(c, err, "That batch does not exist.", "Could not load the batch.")
		return
	}
	// Cache-aside: reuse the stored preview plate if it is still in storage.
	if batch.PreviewFileID != nil {
		if file, err := s.store.Q.GetFileAsset(ctx, *batch.PreviewFileID); err == nil {
			if data, ok := s.fetchStored(ctx, *batch.PreviewFileID); ok {
				servePlate(c, file.Filename, file.ContentType, data)
				return
			}
		}
	}
	jobs, err := s.store.Q.ListJobsForBatch(ctx, &id)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the batch's jobs.")
		return
	}
	plate, herr := s.buildMergedPlate(ctx, jobs, batch.BatchNumber, batchPlateBed(batch, jobs))
	if herr != nil {
		detail(c, herr.status, herr.msg)
		return
	}
	fileID, err := s.storePlate(ctx, id, "preview", plate, c)
	if err != nil {
		return
	}
	if _, err := s.store.Q.SetBatchPreviewFile(ctx, gen.SetBatchPreviewFileParams{ID: id, PreviewFileID: &fileID}); err != nil {
		detail(c, http.StatusInternalServerError, "Could not cache the preview.")
		return
	}
	servePlate(c, plate.name+plate.ext, plate.contentType, plate.data)
}

// servePlate writes a merged plate to the response with its real type and name.
//
// Both used to be hard-coded to STL, so a coloured 3MF arrived as model/stl
// under whatever name the browser inferred from the URL - which is a uuid. The
// Content-Disposition is what makes a download land as
// "114556-114557-114558-BLUE.3mf" instead of the batch's id with no extension.
func servePlate(c *gin.Context, filename, contentType string, data []byte) {
	if contentType == "" {
		contentType = plateSTLContentType
	}
	if filename != "" {
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	}
	// A cached plate made before 2026-12 has its colours as basematerials,
	// which Bambu Studio 02.07 does not read. See meshio.UpgradeColourGroups.
	if strings.EqualFold(filepath.Ext(filename), ".3mf") {
		if upgraded, ok := meshio.UpgradeColourGroups(data); ok {
			data = upgraded
		}
	}
	c.Data(http.StatusOK, contentType, data)
}

type approveBatchRequest struct {
	// MachineID is optional: a Draft batch already has one assigned by the
	// batch worker's scheduler (see AutoCreateBatches/assignMachineForBatch).
	// Pass it only to override that choice.
	MachineID *string `json:"machine_id"`
}

func (s *Server) approveBatch(c *gin.Context) {
	if !s.filesReady(c) {
		return
	}
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req approveBatchRequest
	if !bindJSON(c, &req) {
		return
	}
	// Parsed here rather than in ApproveBatchFor: the override arrives as a
	// string only over HTTP, and a malformed one is a request-shape error.
	var machineID *uuid.UUID
	if req.MachineID != nil {
		parsed, err := uuid.Parse(*req.MachineID)
		if err != nil {
			detail(c, http.StatusUnprocessableEntity, "The machine_id is not a valid identifier.")
			return
		}
		machineID = &parsed
	}

	b, err := s.ApproveBatchFor(c.Request.Context(), id, machineID, currentUserID(c))
	if err != nil {
		writeStatusError(c, err, "Could not approve the batch.")
		return
	}
	// Locking a Draft by hand is the same event as the planner locking a full
	// one, and it means the same thing: this bed is ready for a printer. Every
	// other path that locks a bed says so - planning, editing, replating,
	// topping up, fulfilment - and this one did not, so a bed somebody locked
	// deliberately sat until the next periodic pass while beds nobody touched
	// went within seconds. The floor reads that as the button not working.
	s.triggerDispatch(c.Request.Context())
	c.JSON(http.StatusOK, s.batchDTO(b))
}

// --- job membership editing (Draft batches only) -------------------------

// compatibilityKeyOf builds a job's "same machine configuration" signature
// (see production.CompatibilityKey) from its already-loaded row.
//
// It took a SKU-to-pipeline map until the shop's rule was stated plainly:
// batching is by COLOUR, not by SKU. Two SKUs printing the same plank in the
// same gold now share a bed, and which process the plate slices with is
// settled at slice time by mappedPipelineFor.
func compatibilityKeyOf(j gen.ProductionJob) production.CompatibilityKey {
	return production.CompatibilityKey{
		Colour: jobColourKey(j),
		// The manual add-jobs path has to reach the SAME answer the planner
		// does, or the two would disagree about which jobs may share a plate.
		Family: production.ProductFamily(deref(j.Sku), deref(j.ProductName)),
	}
}

// jobColourKey is a job's canonical colour set.
//
// The jsonb `colours` array is what the planner groups on, but a job can carry
// only the scalar `colour` column - so this falls back to it, the same reading
// jobColourHex takes when it resolves a swatch. A key built from the jsonb
// alone would call such a job colourless and refuse to put it on any bed.
func jobColourKey(j gen.ProductionJob) string {
	colours := decodeColours(j.Colours)
	if len(colours) == 0 && j.Colour != nil {
		colours = []string{*j.Colour}
	}
	return production.NormalisedColourKey(colours)
}

// listCompatibleJobs returns unassigned jobs matching the batch's own
// configuration (derived from any one of its current jobs - they all share
// one key by construction, per how batches are grouped at creation).
func (s *Server) listCompatibleJobs(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if _, err := s.store.Q.GetBatchByID(ctx, id); err != nil {
		dbError(c, err, "That batch does not exist.", "Could not load the batch.")
		return
	}
	jobs, err := s.store.Q.ListJobsForBatch(ctx, &id)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the batch's jobs.")
		return
	}
	if len(jobs) == 0 {
		detail(c, http.StatusUnprocessableEntity, "This batch has no jobs yet to derive a compatible configuration from.")
		return
	}
	ref := jobs[0]
	key := compatibilityKeyOf(ref)
	if key.Colour == "" {
		// The planner's ReasonNoColour, at this end: colour decides which jobs
		// may share a plate, so a bed that records none has nothing to match
		// against and would otherwise accept anything.
		detail(c, http.StatusUnprocessableEntity,
			"This batch's jobs record no filament colour, so no job can be matched to it.")
		return
	}
	rows, err := s.store.Q.ListUnassignedCompatibleJobs(ctx)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not list compatible jobs.")
		return
	}

	// Colour is filtered here rather than in the SQL above, and it is now the
	// only filter there is. The predicate would be a second implementation of
	// NormalisedColourKey in another language - and Go sorts by byte where
	// Postgres sorts by collation, so the two would disagree on non-ASCII
	// names without an explicit COLLATE "C". One definition, in one place.
	//
	// The query used to narrow by material, nozzle, quality and machine family
	// first. Those are gone: a bed is a colour, and the offer should hold every
	// unassigned job that can share the filament load.
	compatible := make([]gen.ProductionJob, 0, len(rows))
	for _, r := range rows {
		if compatibilityKeyOf(r) == key {
			compatible = append(compatible, r)
		}
	}
	c.JSON(http.StatusOK, s.productionJobsDTO(ctx, compatible))
}

type addJobsToBatchRequest struct {
	JobIDs []string `json:"job_ids"`
}

// addJobsToBatch assigns one or more currently-unassigned, configuration-
// matching jobs onto a batch, then rebuilds the plate from what is now on the
// bed and refreshes its derived fields.
//
// Draft AND Locked. A locked bed used to refuse this because approval had
// already debited filament with no way back; there is a way back now (see
// beginBatchEdit), and refusing meant the only way to change a locked bed was
// to delete it and lose the three planks that were fine.
func (s *Server) addJobsToBatch(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req addJobsToBatchRequest
	if !bindJSON(c, &req) {
		return
	}
	if len(req.JobIDs) == 0 {
		detail(c, http.StatusUnprocessableEntity, "job_ids must not be empty.")
		return
	}
	ctx := c.Request.Context()
	batch, ok := s.requireEditableBatch(c, id)
	if !ok {
		return
	}
	// Two ways to be full, because the two strategies mean different things by
	// it. The optimiser fills a bed by area, so utilisation against its 80%
	// target is the measure. Colour batching fills it by count - and four
	// 200x50 planks cover 37.9%, so the area test alone can never fire and a
	// bed could be hand-loaded well past the four it is allowed to hold.
	if u := db.NumFloatPtr(batch.BedUtilizationPercent); u != nil && *u >= production.TargetBedUtilisationPercent {
		detail(c, http.StatusUnprocessableEntity, "This batch is full - remove a job before adding another.")
		return
	}
	if full, err := s.bedIsFull(ctx, id); err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the batch's jobs.")
		return
	} else if full {
		detail(c, http.StatusUnprocessableEntity, "This batch is full - remove a job before adding another.")
		return
	}

	existing, err := s.store.Q.ListJobsForBatch(ctx, &id)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the batch's jobs.")
		return
	}
	if len(existing) == 0 {
		detail(c, http.StatusUnprocessableEntity, "This batch has no jobs yet to derive a compatible configuration from.")
		return
	}
	key := compatibilityKeyOf(existing[0])

	ids := make([]uuid.UUID, 0, len(req.JobIDs))
	adding := 0
	for _, raw := range req.JobIDs {
		jobID, err := uuid.Parse(raw)
		if err != nil {
			detail(c, http.StatusUnprocessableEntity, "One of the job_ids is not a valid identifier.")
			return
		}
		job, err := s.store.Q.GetProductionJobByID(ctx, jobID)
		if err != nil {
			dbError(c, err, "One of the jobs does not exist.", "Could not load a job.")
			return
		}
		if job.BatchID != nil {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Job %s is already assigned to a batch.", job.JobNumber))
			return
		}
		if compatibilityKeyOf(job) != key {
			detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("Job %s's material/colour/nozzle/machine profile or slicing settings don't match this batch.", job.JobNumber))
			return
		}
		adding += int(jobQuantity(job.Quantity))
		ids = append(ids, jobID)
	}

	// The units being ADDED count against the cap, not just the ones already
	// there. The bedIsFull check above only refuses a bed that is already full,
	// so without this a bed at 3 of 4 accepted any number of jobs - or one job
	// of quantity 10 - and went to a printer holding more planks than a plate
	// has places.
	if cap := s.bedUnitCap(); unitsOf(existing)+adding > cap {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf(
			"This batch holds %d of %d products; these jobs would add %d.",
			unitsOf(existing), cap, adding))
		return
	}

	// Adding always ends in a new plate, so storage is required - checked here,
	// before anything is written, rather than when the rebuild reaches for it.
	if !s.plateableBatch(c, len(existing)+len(ids)) {
		return
	}
	// A locked bed gives its plate back and its filament back before it changes
	// - see batch_edit.go. Done here rather than at the top so a request that
	// fails validation above does not withdraw a plate from the printer queue
	// for an edit that never happens.
	if err := s.beginBatchEdit(ctx, batch); err != nil {
		writeStatusError(c, err, "Could not prepare the batch for editing.")
		return
	}
	if err := s.store.Q.AssignJobsToBatch(ctx, gen.AssignJobsToBatchParams{BatchID: &id, JobIds: ids}); err != nil {
		detail(c, http.StatusInternalServerError, "Could not add the jobs to the batch.")
		return
	}

	updated, ok := s.finishBatchEdit(ctx, c, batch)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, s.batchDTO(updated))
}

// removeJobFromBatch detaches one job from a batch, then rebuilds the plate
// from what is left on the bed and refreshes its derived fields - so a bed of
// four that loses one is re-plated with three, not left describing the plank
// that was taken off it.
//
// Draft AND Locked; see addJobsToBatch. Always allowed on
// a Draft batch (no utilisation gate) - this is what lets an operator drop
// below the full threshold and add a different job afterward.
func (s *Server) removeJobFromBatch(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	jobID, ok := parseUUIDParam(c, "jobId")
	if !ok {
		return
	}
	updated, ok := s.EditBatchByRemovingJob(c.Request.Context(), c, id, jobID)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, s.batchDTO(updated))
}

// recomputeBatchPlate re-merges a batch's plate from its current job set and
// persists the refreshed preview/units/utilisation/filament snapshot, called
// after a job add/remove so the batch's derived state never goes stale
// relative to its actual membership. An emptied-out batch (every job
// removed) just clears back to unset rather than erroring - and needs no
// object storage to do so, so filesReady is only checked on the path that
// actually re-merges files. Writes the error response itself and returns
// ok=false on failure, same convention as mergedPlateFor.
func (s *Server) recomputeBatchPlate(ctx context.Context, c *gin.Context, batch gen.Batch) (gen.Batch, bool) {
	jobs, err := s.store.Q.ListJobsForBatch(ctx, &batch.ID)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the batch's jobs.")
		return gen.Batch{}, false
	}
	if len(jobs) == 0 {
		updated, err := s.store.Q.UpdateBatchDerivedMetrics(ctx, gen.UpdateBatchDerivedMetricsParams{ID: batch.ID})
		if err != nil {
			detail(c, http.StatusInternalServerError, "Could not update the batch.")
			return gen.Batch{}, false
		}
		return updated, true
	}
	if !s.filesReady(c) {
		return gen.Batch{}, false
	}
	plate, herr := s.buildMergedPlate(ctx, jobs, batch.BatchNumber, batchPlateBed(batch, jobs))
	if herr != nil {
		detail(c, herr.status, herr.msg)
		return gen.Batch{}, false
	}
	fileID, err := s.storePlate(ctx, batch.ID, "preview", plate, c)
	if err != nil {
		return gen.Batch{}, false
	}
	filament := sumFilament(jobs)
	unitsPerBed := int32(plate.unitsPerBed)
	utilisation := plate.utilisation
	// Recomputed from the batch's NEW membership. Leaving these behind was a
	// real defect: the machine scheduler ranks load on total_print_time_minutes,
	// so a batch edited after creation was assigned on the strength of a plate
	// that no longer existed.
	total, effective := batchTimeFromJobs(jobs)
	// The class goes with them. plateBed just laid the plate out for this job
	// set, so the column has to name the same class or the scheduler will offer
	// the bed to printers it no longer fits.
	family := production.BedFamilyForUnits(unitsOf(jobs))
	updated, err := s.store.Q.UpdateBatchDerivedMetrics(ctx, gen.UpdateBatchDerivedMetricsParams{
		ID: batch.ID, PreviewFileID: &fileID, UnitsPerBed: &unitsPerBed,
		BedUtilizationPercent: &utilisation, TotalFilamentGrams: &filament,
		TotalPrintTimeMinutes: total, EffectiveTimePerUnitMinutes: effective,
		MachineFamily: &family,
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not update the batch.")
		return gen.Batch{}, false
	}
	// No re-slice here. UpdateBatchDerivedMetrics has already cleared
	// plate_sliced_at, because the measurement described a bed that no longer
	// exists, and the batch is back on the fast estimate recomputed just above.
	// This is a Draft being edited - still a proposal, still free to change
	// again - so it is measured at approval like every other bed, not on each
	// keystroke of a job being added or removed.
	return updated, true
}

// mergedPlateFor resolves a batch's merged plate file, reusing the cached
// Draft-time preview (built by the batch worker - see AutoCreateBatches) when
// present, instead of re-merging on the request path. Falls back to building
// it synchronously for a batch that never got one cached (created via POST
// /batches, or the worker's cache attempt failed). Writes the error response
// itself and returns ok=false on any failure, same convention as
// resolveOptionalMachine/resolveOptionalFile.
func (s *Server) mergedPlateFor(
	ctx context.Context, batch gen.Batch, jobs []gen.ProductionJob, uploadedBy string,
	bed bedpack.Bed,
) (fileID uuid.UUID, unitsPerBed *int32, utilisation *float64, err error) {
	if batch.PreviewFileID != nil {
		return *batch.PreviewFileID, batch.UnitsPerBed, db.NumFloatPtr(batch.BedUtilizationPercent), nil
	}
	// Building a plate downloads every job's model. The HTTP path checks this
	// via filesReady before the handler runs; a non-HTTP caller has no such
	// gate, and without this the nil client panics deep inside the merge
	// rather than reporting that storage was never configured.
	if s.storage == nil {
		return uuid.Nil, nil, nil, statusErr(http.StatusServiceUnavailable,
			"Object storage is not configured, so the merged plate cannot be built.")
	}
	plate, herr := s.buildMergedPlate(ctx, jobs, batch.BatchNumber, batchPlateBed(batch, jobs))
	if herr != nil {
		return uuid.Nil, nil, nil, statusErr(herr.status, herr.msg)
	}
	id, err := s.storePlateAs(ctx, batch.ID, "plate", plate, uploadedBy)
	if err != nil {
		return uuid.Nil, nil, nil, err
	}
	return id, int32ptr(plate.unitsPerBed), &plate.utilisation, nil
}

// --- merge orchestration ------------------------------------------------------

type plateResult struct {
	data        []byte
	unitsPerBed int
	utilisation float64
	bbox        meshio.Bbox
	// name is the plate's filename stem - the orders on the bed and their
	// colour, e.g. "114556-114557-114558-BLUE". See plateFileStem.
	name string
	// ext and contentType describe what data actually is. A bed whose models
	// all carry colour is written as a coloured 3MF; anything else falls back
	// to binary STL, exactly as before colour existed.
	ext         string
	contentType string
}

// The two shapes a merged plate can take.
const (
	plate3MFExt         = ".3mf"
	plate3MFContentType = "model/3mf"
	plateSTLExt         = ".stl"
	plateSTLContentType = "model/stl"
)

type httpErr struct {
	status int
	msg    string
}

// buildMergedPlate resolves each job's print-file footprint, packs the units onto
// one bed, downloads and merges the source models, and returns the plate STL. It
// yields a 409 when a job lacks a measurable print file or the batch overflows the
// bed.
// plateBed is the bed a batch's plate must be laid out on when no machine has
// been chosen for it yet.
//
// Derived from what the bed HOLDS, not from the machine_family column. The
// column is written once, by InsertBatch, and never updated - so a bed that was
// topped up or had a job taken off it carries the class it was planned as
// rather than the class it now is. Deriving it here means the geometry and the
// unit count can never disagree, whatever happened to the membership in
// between, and the caller writes the same answer back to the column.
//
// The rule itself is production.BedFamilyForUnits, the same one the planner
// used when it proposed the bed, so an untouched bed packs exactly as before.
func plateBed(jobs []gen.ProductionJob) bedpack.Bed {
	return bedpack.BedForFamily(production.BedFamilyForUnits(unitsOf(jobs)))
}

// plateBedForTarget is the bed to lay a plate out on for a KNOWN machine.
//
// The unit-count rule above is a routing heuristic - five units go to an H2C,
// four to an A2L, fewer to a P2S - and it was also deciding the geometry. That
// is fine while nobody has picked a machine and wrong once somebody has,
// because the classes are not nested: an H2C's two nozzles both reach only
// X 25..325, so a plate laid out on the P2S bed starts at X=10, 15mm inside
// the strip the second nozzle cannot reach. A one-job bed is always a P2S
// plate under the old rule, so no small bed could ever two-colour print on an
// H2C - 115450-PURPLE sliced and then failed with "Found G-code in unprintable
// area of multi-extruder printers".
//
// So once a machine is chosen the plate is laid out for ITS class. An unknown
// or unrecognised family falls back to the unit count, which is what every bed
// did before and what a bed with no machine still does.
func plateBedForTarget(jobs []gen.ProductionJob, family string) bedpack.Bed {
	if _, ok := bedpack.BedForKnownFamily(family); ok {
		return bedpack.BedForFamily(family)
	}
	return plateBed(jobs)
}

// batchPlateBed is the bed a batch's plate is laid out on: the class the
// planner packed it for (machine_family), else the unit count.
//
// The planner chooses the class by SIZE - a bed of one 200 x 281 mm Family
// Plank is promoted past the P2S's 256 x 256 because it does not fit there
// (production.bedFamilyFitting) - and records it on the batch. Laying the
// preview out by the unit count alone put that one plank back on a P2S bed,
// and the batch it had just planned answered "The batch's jobs do not fit on
// a single bed": no plate preview, and Download plate saved the error as
// preview.json. BATCH-1001950.
func batchPlateBed(b gen.Batch, jobs []gen.ProductionJob) bedpack.Bed {
	return plateBedForTarget(jobs, deref(b.MachineFamily))
}

// targetFamilyForProfile is the machine class a machine_profiles row names.
//
// Empty when the profile cannot be read, which plateBedForTarget treats as
// "no machine chosen" rather than guessing a class.
func (s *Server) targetFamilyForProfile(ctx context.Context, profileID uuid.UUID) string {
	profile, err := s.store.Q.GetMachineProfileFull(ctx, profileID)
	if err != nil {
		obs.FromContext(ctx).Info("could not read the machine profile's class for the plate",
			"profile", profileID, "error", err)
		return ""
	}
	return strings.TrimSpace(profile.Family)
}

func (s *Server) buildMergedPlate(
	ctx context.Context, jobs []gen.ProductionJob, batchNumber string, bed bedpack.Bed,
) (plateResult, *httpErr) {
	// The bed comes from the caller, which knows the batch and therefore its
	// class. It used to be bedpack.DefaultBed for every plate, under a comment
	// calling that "the smallest bed in the fleet" - it is the A2L's 330x320,
	// and the smallest is the P2S's 256x256. So a bed stamped P2S was laid out
	// on geometry a P2S does not have and sent there anyway, which is what
	// BATCH-1000598 answered with "G-code conflicts detected after slicing".
	//
	// It also meant the prime-tower band reserved in bedpack never reached a
	// P2S plate: the band is kept on the bed it is given, and it was always
	// given the A2L's.
	type resolved struct {
		job  gen.ProductionJob
		file gen.FileAsset
		box  bedpack.UnitFootprint
	}
	items := make([]resolved, 0, len(jobs))
	var units []bedpack.UnitFootprint
	for _, j := range jobs {
		if j.PrintFileID == nil {
			return plateResult{}, &httpErr{http.StatusConflict, fmt.Sprintf("Job %s has no print file selected.", j.JobNumber)}
		}
		file, err := s.store.Q.GetFileAsset(ctx, *j.PrintFileID)
		if err != nil {
			return plateResult{}, &httpErr{http.StatusConflict, fmt.Sprintf("Job %s references a missing print file.", j.JobNumber)}
		}
		bx, by, bz := db.NumFloatPtr(file.BboxXMm), db.NumFloatPtr(file.BboxYMm), db.NumFloatPtr(file.BboxZMm)
		if bx == nil || by == nil || bz == nil {
			return plateResult{}, &httpErr{http.StatusConflict, fmt.Sprintf("Job %s has no measurable model dimensions.", j.JobNumber)}
		}
		box := bedpack.UnitFootprint{RefID: j.ID.String(), XMM: *bx, YMM: *by, ZMM: *bz}
		items = append(items, resolved{job: j, file: file, box: box})
		for range jobQuantity(j.Quantity) {
			units = append(units, box)
		}
	}

	// Largest first. bedpack is a guillotine packer, and guillotine packing is
	// ORDER-SENSITIVE: placing a small part first splits the free space into
	// offcuts too narrow for a large one later, so the same set of units can
	// pack in one order and be rejected in another.
	//
	// This is not theoretical. The planner tries four orderings and keeps the
	// best (see production.packingStrategies), then this function re-packed the
	// same jobs in whatever order the database returned them - and rejected
	// beds the planner had just proved fit. A batch of 3x(88x200) plus
	// 4x(55x69) fits comfortably three-across with the hooks in the leftover
	// strip, but interleaved small-first it does not, and the batch silently
	// lost its preview plate with "The batch's jobs do not fit on a single bed".
	//
	// Sorting by descending area is the standard heuristic for this packer and
	// matches the planner's own strategyArea. Placements carry RefID, so
	// reordering here cannot mis-attach a mesh to the wrong job.
	// A bed of identical products goes into a single column, in the order it was
	// built - which for a colour batch is oldest order first.
	//
	// bedpack.Pack would turn some of them 90 degrees and grid them two-by-two,
	// because that wastes least area. On a bed of four planks that produces a
	// plate whose parts face different ways: harder to read, harder to lift off
	// in order, and not what the shop asked for. Area is not scarce here - four
	// planks cover 38% of the bed either way - so the tidier layout costs
	// nothing real.
	//
	// Only when the column actually fits. Anything else falls through to the
	// packer, so a mixed or oversized bed still gets the best arrangement
	// available rather than no plate at all.
	placements, rejected := columnOrPack(bed, units)
	if len(rejected) > 0 {
		return plateResult{}, &httpErr{http.StatusConflict, "The batch's jobs do not fit on a single bed."}
	}

	// Download and parse each distinct print file once, keeping each model's
	// coloured parts apart. A generated plank is two objects - a white base and
	// the customer's lettering - and flattening them here is what used to make
	// a whole bed print in one anonymous colour.
	partsByJob := map[string][]meshio.Part{}
	for _, it := range items {
		parts, herr := s.loadModelParts(ctx, it.job, it.file)
		if herr != nil {
			return plateResult{}, herr
		}
		// One colourless part used to cost the WHOLE bed its colours: a single
		// plate-wide flag, and every plank was written into one anonymous
		// binary STL - a plate carrying no project_settings.config, so
		// BambuBuddy saw no declared AMS slots and offered one filament for the
		// lot. Three customers' planks printed wrong because a fourth had no
		// swatch.
		//
		// Named and refused instead. A generated plank can no longer reach here
		// uncoloured - renderColouredPlank fails a job it cannot colour - so
		// this is an operator's own upload with nothing recorded to print it
		// in, and the bed holds until somebody says what colour it is.
		for _, p := range parts {
			if p.Colour == "" {
				return plateResult{}, &httpErr{http.StatusConflict, fmt.Sprintf(
					"%s has no colour recorded, so this bed cannot be built in colour.",
					it.job.JobNumber)}
			}
		}
		partsByJob[it.job.ID.String()] = parts
	}

	// One bed is one filament load, so the bed's material is every part's.
	//
	// Stamped from the job rows rather than read back out of the model files:
	// the job is what the shelf and the design catalogue agree on, and a 3MF
	// Tensor wrote is a copy of that fact, not a second source of it. Without
	// this every plate declared PLA whatever it was made of - harmless while
	// the shop prints only PLA, and a wrong spool request the day it does not.
	if filament := production.FilamentType(deref(batchMaterialFromRows(jobs))); filament != "" {
		for _, parts := range partsByJob {
			for i := range parts {
				parts[i].Material = filament
			}
		}
	}

	stem := plateFileStem(jobs, batchNumber)

	// Each plank is named for the order it belongs to, so the slicer's object
	// list reads as a list of customers rather than "Object 1..4".
	nameByJob := map[string]string{}
	for _, it := range items {
		if n := orderNumberFromJobNumber(it.job.JobNumber); n != "" {
			nameByJob[it.job.ID.String()] = n
		}
	}
	models := make([]meshio.PlacedModel, 0, len(placements))
	for _, p := range placements {
		models = append(models, meshio.PlacedModel{
			Name:  nameByJob[p.RefID],
			Parts: partsByJob[p.RefID], XOffsetMM: p.XOffsetMM, YOffsetMM: p.YOffsetMM, Rotated: p.Rotated,
		})
	}
	data, bbox, err := meshio.Merge3MF(models)
	if err != nil {
		// No silent downgrade to a colourless STL.
		//
		// It used to warn and fall through, on the reasoning that losing the
		// colour beats losing the bed. That trade was the wrong way round: a
		// plate with no declared slots is not a lesser plate, it is four planks
		// printed in whatever single filament the machine happens to hold, and
		// nobody finds out until they come off the bed.
		return plateResult{}, &httpErr{http.StatusConflict,
			"Could not build this bed's plate in colour: " + err.Error()}
	}
	return plateResult{
		data: data, unitsPerBed: len(units), utilisation: bedpack.UtilisationPercentOn(bed, units),
		bbox: bbox, name: stem, ext: plate3MFExt, contentType: plate3MFContentType,
	}, nil
}

// columnOrPack lays the units out, preferring a single tidy column.
//
// Falls back to bedpack.Pack, whose comment on ordering still applies there:
// guillotine packing is order-sensitive, so the units are sorted largest-first
// before it sees them. The column path needs no such sort - it never rotates and
// never splits free space, so the order it is given is the order it keeps.
func columnOrPack(bed bedpack.Bed, units []bedpack.UnitFootprint) ([]bedpack.Placement, []bedpack.UnitFootprint) {
	if uniformFootprints(units) {
		if placements, rejected := bedpack.PackColumnOn(bed, units); len(rejected) == 0 {
			return placements, nil
		}
	}

	// Largest first. bedpack is a guillotine packer, and guillotine packing is
	// ORDER-SENSITIVE: placing a small part first splits the free space into
	// offcuts too narrow for a large one later, so the same set of units can
	// pack in one order and be rejected in another.
	//
	// This is not theoretical. The planner tries four orderings and keeps the
	// best (see production.packingStrategies), then this function re-packed the
	// same jobs in whatever order the database returned them - and rejected beds
	// the planner had just proved fit. A batch of 3x(88x200) plus 4x(55x69) fits
	// comfortably three-across with the hooks in the leftover strip, but
	// interleaved small-first it does not, and the batch silently lost its
	// preview plate with "The batch's jobs do not fit on a single bed".
	//
	// Sorting by descending area is the standard heuristic for this packer and
	// matches the planner's own strategyArea. Placements carry RefID, so
	// reordering here cannot mis-attach a mesh to the wrong job.
	ordered := append([]bedpack.UnitFootprint(nil), units...)
	sort.SliceStable(ordered, func(a, b int) bool {
		return ordered[a].XMM*ordered[a].YMM > ordered[b].XMM*ordered[b].YMM
	})
	return bedpack.PackOn(bed, ordered)
}

// uniformFootprints reports whether every unit is the same size, which is what
// makes a single column sensible: a column of mixed sizes is a ragged strip that
// wastes the bed without reading any better.
func uniformFootprints(units []bedpack.UnitFootprint) bool {
	if len(units) == 0 {
		return false
	}
	first := units[0]
	for _, u := range units[1:] {
		if u.XMM != first.XMM || u.YMM != first.YMM || u.ZMM != first.ZMM {
			return false
		}
	}
	return true
}

// loadModelParts reads one job's print file as coloured parts.
//
// A 3MF this system generated comes back as its own objects with their own
// materials, which is what makes a merged bed keep the customer's colour. Any
// other file - an STL, or a 3MF from elsewhere - is one part, and its colour is
// taken from what the JOB records instead, resolved through the same filament
// shelf the renderer uses. A part still left with no colour is not an error
// here: buildMergedPlate falls back to a colourless STL plate for the bed.
func (s *Server) loadModelParts(ctx context.Context, job gen.ProductionJob, file gen.FileAsset) ([]meshio.Part, *httpErr) {
	data, herr := s.fetchModelBytes(ctx, file)
	if herr != nil {
		return nil, herr
	}

	if parts, err := meshio.Read3MF(data); err == nil {
		complete := true
		for _, p := range parts {
			if p.Colour == "" {
				complete = false
			}
		}
		if complete {
			return parts, nil
		}
	}

	mesh, herr := s.parseModel(file, data)
	if herr != nil {
		return nil, herr
	}
	return []meshio.Part{{
		Name:      job.JobNumber,
		Colour:    s.jobColourHex(ctx, job),
		Triangles: mesh.Triangles,
	}}, nil
}

// jobColourHex is the swatch for a job whose model file carries no colour of its
// own, or "" when the job records nothing usable.
//
// Best-effort by design: this only ever adds colour to a plate that would
// otherwise have none, and a failure costs the bed its colour rather than the
// bed itself.
func (s *Server) jobColourHex(ctx context.Context, job gen.ProductionJob) string {
	for _, name := range decodeColours(job.Colours) {
		if hex, err := s.resolveColourHex(ctx, name); err == nil {
			return hex
		}
	}
	if job.Colour != nil {
		if hex, err := s.resolveColourHex(ctx, *job.Colour); err == nil {
			return hex
		}
	}
	return ""
}

// fetchModelBytes reads a file asset's bytes.
//
// In memory rather than straight to a temp path, because the bytes are examined
// before they are parsed: a 3MF is read for its coloured objects first (see
// loadModelParts), and only falls through to the geometry loader if that finds
// no colour. These are single models of a few megabytes, so holding one is
// cheaper than downloading it twice.
func (s *Server) fetchModelBytes(ctx context.Context, file gen.FileAsset) ([]byte, *httpErr) {
	obj, err := s.storage.Get(ctx, file.StorageKey)
	if err != nil {
		return nil, &httpErr{http.StatusConflict, fmt.Sprintf("Could not read the model %q from storage.", file.Filename)}
	}
	defer func() { _ = obj.Body.Close() }()
	buf := &bytes.Buffer{}
	if _, err := buf.ReadFrom(obj.Body); err != nil {
		return nil, &httpErr{http.StatusConflict, fmt.Sprintf("Could not read the model %q from storage.", file.Filename)}
	}
	return buf.Bytes(), nil
}

// parseModel loads a model's geometry, flattened.
//
// orientation.LoadModel reads from a path, so the bytes go back to disk here.
// Keeping that boundary rather than teaching the loader to take a reader: it is
// the same loader the orientation recommender and the slicer path use, and this
// is not the change to alter what they all depend on.
func (s *Server) parseModel(file gen.FileAsset, data []byte) (orientation.Mesh, *httpErr) {
	ext := filepath.Ext(file.Filename)
	tmp, err := os.CreateTemp("", "tensor-merge-*"+ext)
	if err != nil {
		return orientation.Mesh{}, &httpErr{http.StatusInternalServerError, "Could not buffer a model file."}
	}
	tmpPath := tmp.Name()
	_, werr := tmp.Write(data)
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()
	if werr != nil {
		return orientation.Mesh{}, &httpErr{http.StatusInternalServerError, "Could not buffer a model file."}
	}

	mesh, err := orientation.LoadModel(tmpPath, ext)
	if err != nil {
		return orientation.Mesh{}, &httpErr{http.StatusConflict, fmt.Sprintf("The model %q could not be merged.", file.Filename)}
	}
	return mesh, nil
}

// storePlate is storePlateAs for a request-scoped caller: the plate is
// attributed to the signed-in user, and the two failure modes are written to
// the response here rather than returned.
func (s *Server) storePlate(ctx context.Context, batchID uuid.UUID, kind string, plate plateResult, c *gin.Context) (uuid.UUID, error) {
	fileID, err := s.storePlateAs(ctx, batchID, kind, plate, currentUserID(c))
	if err != nil {
		writeStatusError(c, err, "Could not store the merged plate.")
		return uuid.Nil, err
	}
	return fileID, nil
}

// storePlateAs uploads merged plate bytes and records a file asset (with the
// plate's overall bbox, so its dimensions can be displayed/downloaded
// alongside it), returning its id. uploadedBy is the signed-in user for a
// request-driven merge and "system" for one a background process builds,
// matching design_match.go's convention.
func (s *Server) storePlateAs(
	ctx context.Context, batchID uuid.UUID, kind string,
	plate plateResult, uploadedBy string,
) (uuid.UUID, error) {
	// Both taken from the plate rather than assumed. They were hard-coded to
	// STL in the key, the filename and the content type, so a coloured 3MF was
	// stored as "preview.stl" and served as model/stl - which every viewer and
	// slicer then tried to parse as an STL, and none could.
	key := fmt.Sprintf("batches/%s/%s%s", batchID, kind, plate.ext)
	if err := s.storage.Put(ctx, key, bytes.NewReader(plate.data), int64(len(plate.data)), plate.contentType); err != nil {
		return uuid.Nil, statusErrf(http.StatusInternalServerError, "Could not store the merged plate.", err)
	}
	fileID := uuid.New()
	if _, err := s.store.Q.InsertFileAsset(ctx, gen.InsertFileAssetParams{
		// The name an operator downloads: the orders on the bed and their
		// colour, e.g. "114556-114557-114558-BLUE.3mf". The kind (preview or
		// plate) is deliberately not in it - it is an internal distinction, and
		// the file is the same bed either way.
		ID: fileID, Filename: plate.name + plate.ext, ContentType: plate.contentType,
		SizeBytes: int64(len(plate.data)), StorageKey: key, UploadedBy: uploadedBy,
		BboxXMm: &plate.bbox.XMM, BboxYMm: &plate.bbox.YMM, BboxZMm: &plate.bbox.ZMM,
	}); err != nil {
		return uuid.Nil, statusErrf(http.StatusInternalServerError, "Could not record the merged plate.", err)
	}
	return fileID, nil
}

// fetchStored returns the bytes of a stored file asset, or ok=false if it or its
// object is gone (so the caller recomputes).
func (s *Server) fetchStored(ctx context.Context, fileID uuid.UUID) ([]byte, bool) {
	file, err := s.store.Q.GetFileAsset(ctx, fileID)
	if err != nil {
		return nil, false
	}
	obj, err := s.storage.Get(ctx, file.StorageKey)
	if err != nil {
		return nil, false
	}
	defer func() { _ = obj.Body.Close() }()
	buf := &bytes.Buffer{}
	if _, err := buf.ReadFrom(obj.Body); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// --- helpers ------------------------------------------------------------------

// decodeColours parses a job's colours jsonb into a plain slice for the
// planner. An empty/invalid value is an empty set, never an error - a job with
// no colours recorded simply groups with other colourless jobs.
func decodeColours(raw []byte) []string {
	var out []string
	if len(raw) == 0 {
		return []string{}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return []string{}
	}
	return out
}

// numAsString renders a nullable numeric snapshot (nozzle/quality) as a
// grouping-key string - "" when null, so two null values still group together
// rather than becoming distinct "0" buckets.
func numAsString(n pgtype.Numeric) string {
	f := db.NumFloatPtr(n)
	if f == nil {
		return ""
	}
	return strconv.FormatFloat(*f, 'f', -1, 64)
}

// planJobsFor builds planner inputs from jobs, reading each job's print-file
// bounding box (a job with no measurable file gets a zero footprint, which the
// planner reports as unbatchable).
func (s *Server) planJobsFor(ctx context.Context, jobs []gen.ProductionJob) ([]production.PlanJob, error) {
	out := make([]production.PlanJob, 0, len(jobs))
	for _, j := range jobs {
		var box bedpack.UnitFootprint
		if j.PrintFileID != nil {
			file, err := s.store.Q.GetFileAsset(ctx, *j.PrintFileID)
			if err != nil && !isNoRows(err) {
				return nil, err
			}
			if err == nil {
				bx, by, bz := db.NumFloatPtr(file.BboxXMm), db.NumFloatPtr(file.BboxYMm), db.NumFloatPtr(file.BboxZMm)
				if bx != nil && by != nil && bz != nil {
					box = bedpack.UnitFootprint{RefID: j.ID.String(), XMM: *bx, YMM: *by, ZMM: *bz}
				}
			}
		}
		out = append(out, production.PlanJob{
			ID: j.ID.String(), JobNumber: j.JobNumber, ShopifyCustomerID: j.ShopifyCustomerID,
			Material: deref(j.Material), Colours: decodeColours(j.Colours),
			// Which product may share this bed. The SKU answers it where there
			// is one; nine live plank variants carry none, so the name is the
			// fallback - the same pair IsGeneratedProduct reads.
			Family:     production.ProductFamily(deref(j.Sku), deref(j.ProductName)),
			NozzleLeft: numAsString(j.LeftNozzleMm), NozzleRight: numAsString(j.RightNozzleMm),
			QualityMM: numAsString(j.QualityMm), MachineFamily: deref(j.MachineFamily),
			SupportUsed: j.SupportUsed != nil && *j.SupportUsed,
			InfillPct:   db.NumFloat(j.InfillPct), Priority: int(j.Priority),
			Quantity: int(j.Quantity), EstimatedMinutes: int32PtrToIntPtr(j.EstimatedPrintTimeMinutes),
			DueDate: db.TimePtr(j.DueDate), CreatedAt: db.Time(j.CreatedAt),
			FilamentGrams: db.NumFloat(j.FilamentGramsRequired), Footprint: box,
			// Already on a Draft. ListReplannableJobs is the only source that
			// returns batched jobs at all, and everything it returns with a
			// batch_id is on a pending_approval batch by its own predicate - so
			// this is exactly "is in a Draft". The planning window keeps these
			// whatever they score, or the run could not reproduce that Draft's
			// job set and would dissolve it purely because the backlog grew.
			InDraft: j.BatchID != nil,
		})
	}
	return out, nil
}

// resolveOptionalMachine validates an optional machine id refers to a real machine.
func (s *Server) resolveOptionalMachine(c *gin.Context, raw *string) (*uuid.UUID, bool) {
	if raw == nil || *raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(*raw)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "The machine_id is not a valid identifier.")
		return nil, false
	}
	if _, err := s.store.Q.GetMachineOps(c.Request.Context(), id); err != nil {
		dbError(c, err, "That machine does not exist.", "Could not load the machine.")
		return nil, false
	}
	return &id, true
}

func batchMaterial(jobs []production.PlanJob) *string {
	for _, j := range jobs {
		if j.Material != "" {
			m := j.Material
			return &m
		}
	}
	return nil
}

// planColours unions every job's colours - what assignMachineForBatch's
// weighted scoring needs to judge a candidate machine's colour match.
func planColours(jobs []production.PlanJob) []string {
	seen := map[string]bool{}
	var out []string
	for _, j := range jobs {
		for _, c := range j.Colours {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// batchTimeFromJobs is the fast (Level 1) batch estimate: the summed per-unit
// print time of everything on the bed, discounted for the overhead parts share
// when printed together. It is what batch planning and machine scheduling run
// on until the merged plate is really sliced, at which point the measurement
// replaces it (callers check plate_sliced_at first).
//
// Sum, not max. Max was the previous model and wrong in the worst direction: a
// bed of eight 40-minute parts was scheduled as 40 minutes, so a machine could
// be handed a full day of work while looking nearly idle to the scheduler.
//
// A job with no estimate no longer voids the whole batch. It used to return
// (nil, nil) the moment one job lacked a time, which stripped the estimate from
// every job beside it and made the bed look free; jobs now carry a
// geometry-derived default (see applyMatch), and anything still missing is
// simply skipped rather than poisoning its neighbours.
func batchTimeFromJobs(jobs []gen.ProductionJob) (*int32, *float64) {
	units := 0
	unitMinutes := make([]int, 0, len(jobs))
	quantities := make([]int, 0, len(jobs))
	for _, j := range jobs {
		qty := int(jobQuantity(j.Quantity))
		units += qty
		if j.EstimatedPrintTimeMinutes == nil {
			continue
		}
		unitMinutes = append(unitMinutes, int(*j.EstimatedPrintTimeMinutes))
		quantities = append(quantities, qty)
	}
	if len(unitMinutes) == 0 {
		return nil, nil
	}
	total := int32(production.EstimateBatchMinutes(unitMinutes, quantities, production.DefaultBatchTimeCorrection))
	if units == 0 {
		return &total, nil
	}
	eff := float64(total) / float64(units)
	return &total, &eff
}

func sumFilament(jobs []gen.ProductionJob) float64 {
	var sum float64
	for _, j := range jobs {
		sum += db.NumFloat(j.FilamentGramsRequired)
	}
	return sum
}
