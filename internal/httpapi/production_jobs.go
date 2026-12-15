package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// productionJobResponse is the API shape of a production job. machine_* are resolved via the
// job's batch and stay null until the batching phase.
type productionJobResponse struct {
	// PersonalisationWindowEndsAt is when this job's customer stops being able
	// to change it, sent only by the design queue. Null once the window has
	// closed, which is the designer's signal that the values are settled and
	// the piece can be drawn.
	PersonalisationWindowEndsAt *string `json:"personalisation_window_ends_at,omitempty"`
	// PersonalisationChanges is what the customer altered after the order was
	// placed, sent only by the design queue - the one screen whose whole
	// purpose is answering it. Omitted everywhere else, where the boolean
	// personalisation_changed is enough and the values are heavy.
	PersonalisationChanges []personalisationChange `json:"personalisation_changes,omitempty"`
	// UnmappedColours is set only on an upload response, and only when the
	// file asked for a colour the shop has never recorded. Omitted otherwise,
	// so every other response keeps the shape it had.
	UnmappedColours []string `json:"unmapped_colours,omitempty"`
	ID              string   `json:"id"`
	JobNumber       string   `json:"job_number"`
	OrderID         *string  `json:"order_id"`
	// OrderNumber is the store's own number for that order, e.g. T3DPS-115251.
	// Sent so a list does not have to read it out of the job number, which
	// holds only for jobs numbered after their order.
	OrderNumber *string `json:"order_number"`
	// BatchNumber is the bed's own number, e.g. B-0412, or null when the job
	// is on no bed. Two readers wanted it: a paged table labels a row without
	// fetching every batch to look it up, and a designer whose stale design
	// file sits on a locked bed cannot withdraw it - only go and look at it.
	BatchNumber           *string  `json:"batch_number"`
	BatchID               *string  `json:"batch_id"`
	Description           string   `json:"description"`
	Quantity              int32    `json:"quantity"`
	Status                string   `json:"status"`
	AssemblyStatus        string   `json:"assembly_status"`
	FinishingStatus       string   `json:"finishing_status"`
	QcStatus              string   `json:"qc_status"`
	PackagingStatus       string   `json:"packaging_status"`
	ShopifyOrderID        *int64   `json:"shopify_order_id"`
	ShopifyCustomerID     *int64   `json:"shopify_customer_id"`
	CustomerName          *string  `json:"customer_name"`
	Sku                   *string  `json:"sku"`
	ProductName           *string  `json:"product_name"`
	Material              *string  `json:"material"`
	Colour                *string  `json:"colour"`
	NozzleProfile         *string  `json:"nozzle_profile"`
	FilamentGramsRequired *float64 `json:"filament_grams_required"`
	PrintFileID           *string  `json:"print_file_id"`
	// ModelStatus says where this job's geometry comes from and whether it has
	// arrived: "ready", "generating", "failed" or "approval_required".
	//
	// Derived here rather than in the browser because it turns on
	// IsGeneratedProduct, and a second copy of that rule in TypeScript would
	// drift - a product the two disagreed about would either wait for an
	// approval that never comes or a render that never runs.
	ModelStatus string `json:"model_status"`
	// IsGenerated is true for a product Tensor renders itself - a Dual Name
	// Plank and its siblings. Computed here for the same reason ModelStatus is:
	// IsGeneratedProduct matches SKU segments and product-name substrings, and
	// a second copy of that rule in TypeScript would drift from this one.
	IsGenerated bool `json:"is_generated"`
	// ModelError is why a generated model could not be built, in the
	// renderer's own words. Null unless ModelStatus is "failed".
	ModelError *string `json:"model_error"`
	// What the customer asked for, snapshotted when the job was created.
	//
	// VariantTitle is the storefront's own option string - "BABY PINK / NO
	// LIGHT" - the colour and the light choice together, because that is how
	// the store sells it. PersonalisationProperties is every custom attribute
	// for this line, verbatim and in the order the customer answered them,
	// which is where the two names and the heart count actually live: the
	// typed personalisation_name joins them into "A & B" and loses the split.
	VariantTitle *string `json:"variant_title"`
	// PartRole is which of its product's design files this job prints.
	//
	// 'body' for everything that prints one thing, which is almost every job.
	// A combo's three jobs share a SKU, a customer and a colour, so without
	// this they are three identical rows and the operator holding one cannot
	// tell which.
	PartRole                   string          `json:"part_role"`
	PersonalisationProperties  json.RawMessage `json:"personalisation_properties"`
	EstimatedPrintTimeMinutes  *int32          `json:"estimated_print_time_minutes"`
	DueDate                    *time.Time      `json:"due_date"`
	Priority                   int32           `json:"priority"`
	PersonalisationName        *string         `json:"personalisation_name"`
	PersonalisationFont        *string         `json:"personalisation_font"`
	PersonalisationColour      *string         `json:"personalisation_colour"`
	PersonalisationVariant     *string         `json:"personalisation_variant"`
	PersonalisationStatus      string          `json:"personalisation_status"`
	NameConfirmed              bool            `json:"name_confirmed"`
	PhotoConfirmed             bool            `json:"photo_confirmed"`
	FontConfirmed              bool            `json:"font_confirmed"`
	ColourConfirmed            bool            `json:"colour_confirmed"`
	VariantConfirmed           bool            `json:"variant_confirmed"`
	CustomerApprovalReceived   bool            `json:"customer_approval_received"`
	PersonalisationNotes       *string         `json:"personalisation_notes"`
	PersonalisationPhotoFileID *string         `json:"personalisation_photo_file_id"`
	PersonalisationValidatedBy *string         `json:"personalisation_validated_by"`
	PersonalisationValidatedAt *time.Time      `json:"personalisation_validated_at"`
	// PersonalisationChanged says the customer altered something on their own
	// link. A bare bool, not the values: the list carries hundreds of these
	// and the values belong to the one row somebody opens. See
	// GET /production-jobs/:id/personalisation-changes.
	PersonalisationChanged bool     `json:"personalisation_changed"`
	ReprintOfJobID         *string  `json:"reprint_of_job_id"`
	SplitOfJobID           *string  `json:"split_of_job_id"`
	Held                   bool     `json:"held"`
	Colours                []string `json:"colours"`
	SupportUsed            *bool    `json:"support_used"`
	InfillPct              *float64 `json:"infill_pct"`
	LeftNozzleMm           *float64 `json:"left_nozzle_mm"`
	RightNozzleMm          *float64 `json:"right_nozzle_mm"`
	FlowPct                *float64 `json:"flow_pct"`
	QualityMm              *float64 `json:"quality_mm"`
	MachineFamily          *string  `json:"machine_family"`
	IssueReason            *string  `json:"issue_reason"`
	// Geometry/slice snapshot taken from the matched design at creation time
	// (see 0030_job_geometry_snapshot.sql). BboxXMm/YMm/ZMm and ColourCount
	// are per-unit facts; SupportWeightG/PurgeWeightG are already scaled to
	// this job's quantity, matching FilamentGramsRequired's convention.
	BboxXMm        *float64 `json:"bbox_x_mm"`
	BboxYMm        *float64 `json:"bbox_y_mm"`
	BboxZMm        *float64 `json:"bbox_z_mm"`
	SupportWeightG *float64 `json:"support_weight_g"`
	PurgeWeightG   *float64 `json:"purge_weight_g"`
	ColourCount    *int32   `json:"colour_count"`
	// PipelineStage is a coarse, computed (never stored) label for where this
	// job sits end to end - see production.PipelineStage's doc comment for
	// exactly how it's derived and its two documented simplifications.
	PipelineStage string `json:"pipeline_stage"`
	// BatchingBlockedReason says, in a sentence an operator can act on, why
	// this job is not eligible for a bed. Null when nothing is blocking it.
	//
	// The pipeline already computed this and threw it away: exclusionReason
	// produced exactly this text inside AutoCreateBatches and logged it at
	// Debug. A job could sit unbatched indefinitely with the explanation
	// sitting in a log line nobody reads.
	//
	// Deliberately NOT issue_reason. That column's presence excludes a job from
	// ListBatchableJobs, so writing to it to mark a display concern would
	// silently strand the job - see production_issues.go, which makes the same
	// point about station issues.
	BatchingBlockedReason *string `json:"batching_blocked_reason"`
	// PersonalisationLog explains what's ready/still pending and why - a
	// checklist derived from the six confirm booleans above, nil when
	// personalisation isn't required for this job at all.
	PersonalisationLog []string  `json:"personalisation_log"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
	// SplitProgress is "150 total / 72 printed / 78 remaining" for a job
	// whose quantity was split across multiple batches (see
	// AutoCreateBatches/splitJobIDsFor) - only populated by the single-job
	// GET, and only when this job is actually part of a split group larger
	// than itself, to keep list endpoints free of the extra lookup.
	SplitProgress *splitProgressResponse `json:"split_progress,omitempty"`
}

// splitProgressResponse is production.GetSplitJobProgressRow's totals in
// API terms.
type splitProgressResponse struct {
	TotalQuantity     int64 `json:"total_quantity"`
	CompletedQuantity int64 `json:"completed_quantity"`
	RemainingQuantity int64 `json:"remaining_quantity"`
}

// productionJobDTO builds the API shape for one job. batchStatus/dispatched
// colourGatesTheBed reports whether a job with no filament colour can be
// batched at all.
//
// Only under the colour strategy, which is the default and what the shop runs:
// GroupByColour keys a bed on the colour set, so a job carrying none has no bed
// to join. The optimiser groups on a CompatibilityKey where an empty colour is
// simply one more group, so the same job batches perfectly well there - and
// telling an operator it cannot would be a lie under that configuration.
func (s *Server) colourGatesTheBed() bool {
	return s.batchStrategy() == production.StrategyColour
}

// batchingBlockedReason explains why a queued job cannot be batched, or nil
// when nothing is stopping it.
//
// Only meaningful for a job that is actually waiting for a bed: one already on
// a batch, printing, or past printing is not "blocked" in any sense worth
// showing, and saying so would put a red row against work that is going fine.
//
// The conditions mirror ListExcludedQueuedJobs exactly - that query is the
// complement of ListBatchableJobs - so this reads as the same answer the
// planner would give. Wording comes from production's Reason* constants so the
// two never drift into saying the same thing differently.
func batchingBlockedReason(j gen.ProductionJob, colourGatesTheBed, generated bool) *string {
	if j.Status != production.StatusQueued || j.BatchID != nil {
		return nil
	}
	// A product Tensor is still rendering is making progress, not blocked. It
	// carries stl_missing because it genuinely has no file yet, but saying so
	// puts every plank in the queue under a red warning for the twenty seconds
	// its own render takes - which teaches an operator that red means nothing.
	// The "Creating" pill already says where it is.
	if modelStatusOf(j, generated) == ModelGenerating {
		return nil
	}

	blocked := j.Held ||
		!production.PersonalisationBatchable(j.PersonalisationStatus) ||
		j.IssueReason != nil
	if !blocked {
		// Nothing the pre-planning queries know about is wrong with this job,
		// but the planner may still refuse it - and one refusal is invisible
		// everywhere else. GroupByColour keys a bed on the colours jsonb, and
		// a job with none is rejected as ReasonNoColour into a slice that is
		// counted and dropped. Nothing writes issue_reason for it, so it is
		// eligible again next run, and the run after that, for ever, while the
		// queue screen shows an ordinary unblocked job.
		//
		// Said here rather than by writing colour_missing to the job, because
		// this is a read-only explanation: issue_reason's presence EXCLUDES a
		// job from batching, so writing one to mark a display concern would
		// stop the planner ever reconsidering a job whose colour arrives later
		// - see production_issues.go, which makes the same point.
		if colourGatesTheBed && isEmptyColours(j.Colours) {
			reason := NoColourWording
			return &reason
		}
		return nil
	}
	// A product Tensor does not build says the same thing three ways -
	// stl_missing, no_approved_design, sku_missing all mean "there is no model
	// here". The operator's move is identical in every case and does not
	// depend on which of the three the importer happened to write, so the
	// queue asks for the file instead of reporting on the design tables.
	if modelStatusOf(j, generated) == ModelApprovalRequired && j.IssueReason != nil && !j.Held &&
		noModelIssues[*j.IssueReason] {
		reason := UploadDesignFileWording
		return &reason
	}
	reason := humanReason(exclusionReason(j.Held, j.PersonalisationStatus, j.IssueReason))
	return &reason
}

// UploadDesignFileWording is what the queue says about a product Tensor cannot
// build and nobody has supplied a model for yet. It names the action, not the
// diagnosis: the row's own control is an upload button.
const UploadDesignFileWording = "Design file required - upload the 3MF for this job."

// NoColourWording is what the queue says about a job the planner cannot place
// because nothing records what filament it prints in.
//
// A bed is grouped by colour, so a colourless job has no bed it could join.
// Naming the missing fact rather than the symptom: an operator can set the
// colour on the job, and the next planning run will place it.
const NoColourWording = "No filament colour recorded, so this job cannot be put on a bed."

// noModelIssues are the issue reasons that all mean "Tensor has no model for
// this product", and which an uploaded file therefore all clear. Kept beside
// the wording so the two cannot drift, and matched by
// SetProductionJobPrintFile, which clears exactly this set.
var noModelIssues = map[string]bool{
	production.IssueSTLMissing:       true,
	production.IssueNoApprovedDesign: true,
	production.IssueSKUMissing:       true,
}

// issueWording turns an issue_reason enum into something an operator can read.
//
// exclusionReason falls through to the raw value for issues the planner has no
// sentence for, and those leaked to the queue as "stl_missing" - a column name
// shown to somebody who has never seen the schema.
var issueWording = map[string]string{
	production.IssueDesignFileStale: "The customer changed this item after its " +
		"design file was made. Upload a replacement 3MF.",
	production.IssueSTLMissing:         "No model file yet. Upload one to release this job.",
	production.IssueSKUMissing:         "This line has no SKU, so nothing can be matched to it.",
	production.IssueNoApprovedDesign:   "No approved design for this SKU.",
	production.IssueColourMissing:      "The design does not say which colour to print.",
	production.IssueMaterialMissing:    "The design does not say which material to print in.",
	production.IssueFilamentOutOfStock: "Not enough filament in stock for this job.",
}

// humanReason maps an enum to its wording, passing anything already written as
// a sentence straight through - exclusionReason returns both kinds.
func humanReason(reason string) string {
	if worded, ok := issueWording[reason]; ok {
		return worded
	}
	return reason
}

// are the two bits of cross-table state PipelineStage needs beyond the job
// row itself - resolved by the caller (singleJobDTO for one job,
// productionJobsDTO's bulk lookups for a list), never re-queried here.
// jobFacts is the cross-table state productionJobDTO cannot work out from the
// job row, resolved by the caller: singleJobDTO for one job, productionJobsDTO's
// bulk lookups for a list.
//
// A STRUCT RATHER THAN THREE MORE BOOLEANS. Dispatched, ColourGatesTheBed and
// Generated are all bare bools of the same type sitting next to each other, and
// two call sites passing them positionally is how one silently ends up in
// another's place - a job reported as generated because an order was dispatched.
type jobFacts struct {
	BatchStatus       *string
	Dispatched        bool
	ColourGatesTheBed bool
	// Generated is whether Tensor builds this product's model itself, RESOLVED
	// BY THE CALLER through rendersProduct - which reads the registry.
	//
	// It used to be re-derived here from the hardcoded IsGeneratedProduct list,
	// which has no database and so cannot know about a product configured in
	// the registry. A PWDH job mid-render therefore reported "approval
	// required", and the queue offered an Upload button for a model Tensor was
	// in the middle of building.
	Generated bool
}

func productionJobDTO(j gen.ProductionJob, view jobFacts) productionJobResponse {
	batchStatus, dispatched, colourGatesTheBed := view.BatchStatus, view.Dispatched, view.ColourGatesTheBed
	confirms := production.Confirms{
		Name: j.NameConfirmed, Photo: j.PhotoConfirmed, Font: j.FontConfirmed,
		Colour: j.ColourConfirmed, Variant: j.VariantConfirmed, Approval: j.CustomerApprovalReceived,
	}
	required := j.PersonalisationStatus != production.PersonalisationNotRequired
	// Null means nothing was ever edited. The light list queries preserve
	// exactly that distinction while emptying the value itself.
	changed := len(j.PersonalisationOriginal) > 0
	stage := production.PipelineStage(production.PipelineStageInput{
		Status: j.Status, AssemblyStatus: j.AssemblyStatus, FinishingStatus: j.FinishingStatus,
		QcStatus:        j.QcStatus,
		PackagingStatus: j.PackagingStatus, PersonalisationStatus: j.PersonalisationStatus,
		Held: j.Held, IssueReason: j.IssueReason, BatchStatus: batchStatus, Dispatched: dispatched,
	})
	return productionJobResponse{
		BatchingBlockedReason:  batchingBlockedReason(j, colourGatesTheBed, view.Generated),
		PersonalisationChanged: changed,
		ID:                     j.ID.String(), JobNumber: j.JobNumber, OrderID: uuidPtrStr(j.OrderID),
		BatchID: uuidPtrStr(j.BatchID), Description: j.Description, Quantity: j.Quantity,
		Status: j.Status, AssemblyStatus: j.AssemblyStatus, FinishingStatus: j.FinishingStatus,
		QcStatus:        j.QcStatus,
		PackagingStatus: j.PackagingStatus, ShopifyOrderID: j.ShopifyOrderID,
		ShopifyCustomerID: j.ShopifyCustomerID, CustomerName: j.CustomerName, Sku: j.Sku,
		ProductName: j.ProductName, Material: j.Material, Colour: j.Colour, NozzleProfile: j.NozzleProfile,
		FilamentGramsRequired: db.NumFloatPtr(j.FilamentGramsRequired), PrintFileID: uuidPtrStr(j.PrintFileID),
		ModelStatus:               modelStatusOf(j, view.Generated),
		IsGenerated:               view.Generated,
		ModelError:                reportableModelError(j, view.Generated),
		VariantTitle:              j.VariantTitle,
		PartRole:                  j.PartRole,
		PersonalisationProperties: rawJSON(j.PersonalisationProperties, "[]"),
		EstimatedPrintTimeMinutes: j.EstimatedPrintTimeMinutes, DueDate: db.TimePtr(j.DueDate),
		Priority: j.Priority, PersonalisationName: j.PersonalisationName, PersonalisationFont: j.PersonalisationFont,
		PersonalisationColour: j.PersonalisationColour, PersonalisationVariant: j.PersonalisationVariant,
		PersonalisationStatus: j.PersonalisationStatus, NameConfirmed: j.NameConfirmed,
		PhotoConfirmed: j.PhotoConfirmed, FontConfirmed: j.FontConfirmed, ColourConfirmed: j.ColourConfirmed,
		VariantConfirmed: j.VariantConfirmed, CustomerApprovalReceived: j.CustomerApprovalReceived,
		PersonalisationNotes: j.PersonalisationNotes, PersonalisationPhotoFileID: uuidPtrStr(j.PersonalisationPhotoFileID),
		PersonalisationValidatedBy: j.PersonalisationValidatedBy, PersonalisationValidatedAt: db.TimePtr(j.PersonalisationValidatedAt),
		ReprintOfJobID: uuidPtrStr(j.ReprintOfJobID), SplitOfJobID: uuidPtrStr(j.SplitOfJobID), Held: j.Held,
		Colours: decodeColours(j.Colours), SupportUsed: j.SupportUsed, InfillPct: db.NumFloatPtr(j.InfillPct),
		LeftNozzleMm: db.NumFloatPtr(j.LeftNozzleMm), RightNozzleMm: db.NumFloatPtr(j.RightNozzleMm),
		FlowPct: db.NumFloatPtr(j.FlowPct), QualityMm: db.NumFloatPtr(j.QualityMm),
		MachineFamily: j.MachineFamily, IssueReason: j.IssueReason,
		BboxXMm: db.NumFloatPtr(j.BboxXMm), BboxYMm: db.NumFloatPtr(j.BboxYMm), BboxZMm: db.NumFloatPtr(j.BboxZMm),
		SupportWeightG: db.NumFloatPtr(j.SupportWeightG), PurgeWeightG: db.NumFloatPtr(j.PurgeWeightG),
		ColourCount:        j.ColourCount,
		PipelineStage:      stage,
		PersonalisationLog: production.PersonalisationLog(confirms, required),
		CreatedAt:          db.Time(j.CreatedAt), UpdatedAt: db.Time(j.UpdatedAt),
	}
}

// generatedByProduct answers "does Tensor build this?" once per DISTINCT
// product across a list of jobs.
//
// rendersProduct reads the registry - two to four queries - and the production
// queue runs to hundreds of jobs over a handful of products, so asking per row
// is the N+1 its own note warns about. An order's items repeat the same SKU,
// so the distinct set is small. Keyed exactly as nonGeneratedKeys keys it, so
// the queue and the jobs table cannot disagree about one job.
func (s *Server) generatedByProduct(
	ctx context.Context, rows []gen.ProductionJob,
) map[string]bool {
	out := make(map[string]bool, len(rows))
	for _, j := range rows {
		key := generatedKey(deref(j.Sku), deref(j.ProductName))
		if _, known := out[key]; known {
			continue
		}
		out[key] = s.rendersProduct(ctx, deref(j.Sku), deref(j.ProductName))
	}
	return out
}

// singleJobDTO is productionJobDTO for the single-job endpoints: it resolves
// the job's batch status and order dispatch state itself, best-effort - a
// lookup failure degrades to the unbatched/not-dispatched branch rather than
// failing the response, matching attachPlateBbox's convention elsewhere in
// this package.
func (s *Server) singleJobDTO(ctx context.Context, j gen.ProductionJob) productionJobResponse {
	var batchStatus *string
	if j.BatchID != nil {
		if b, err := s.store.Q.GetBatchByID(ctx, *j.BatchID); err == nil {
			batchStatus = &b.Status
		}
	}
	var dispatched bool
	if j.OrderID != nil {
		if ids, err := s.store.Q.ListDispatchedOrderIDs(ctx, []uuid.UUID{*j.OrderID}); err == nil && len(ids) > 0 {
			dispatched = true
		}
	}
	return productionJobDTO(j, jobFacts{
		BatchStatus: batchStatus, Dispatched: dispatched,
		ColourGatesTheBed: s.colourGatesTheBed(),
		Generated:         s.rendersProduct(ctx, deref(j.Sku), deref(j.ProductName)),
	})
}

// productionJobsDTO is productionJobDTO for a list of jobs: two bulk lookups
// (not one per row) resolve every job's batch status and order dispatch
// state at once, keyed by the distinct batch/order ids actually present in
// rows - a lookup failure degrades the same way as singleJobDTO, per job.
func (s *Server) productionJobsDTO(ctx context.Context, rows []gen.ProductionJob) []productionJobResponse {
	batchIDs := dedupeIDs(rows, func(j gen.ProductionJob) *uuid.UUID { return j.BatchID })
	orderIDs := dedupeIDs(rows, func(j gen.ProductionJob) *uuid.UUID { return j.OrderID })

	batchStatusByID := map[uuid.UUID]string{}
	batchNumberByID := map[uuid.UUID]string{}
	if len(batchIDs) > 0 {
		if statuses, err := s.store.Q.ListBatchStatusesForIDs(ctx, batchIDs); err == nil {
			for _, b := range statuses {
				batchStatusByID[b.ID] = b.Status
				batchNumberByID[b.ID] = b.BatchNumber
			}
		}
	}
	dispatchedOrderIDs := map[uuid.UUID]bool{}
	orderNumberByID := map[uuid.UUID]string{}
	if len(orderIDs) > 0 {
		if ids, err := s.store.Q.ListDispatchedOrderIDs(ctx, orderIDs); err == nil {
			for _, id := range ids {
				dispatchedOrderIDs[id] = true
			}
		}
		if numbers, err := s.store.Q.ListOrderNumbersForIDs(ctx, orderIDs); err == nil {
			for _, o := range numbers {
				orderNumberByID[o.ID] = o.OrderNumber
			}
		}
	}

	colourGates := s.colourGatesTheBed()
	// ONE RESOLUTION PER DISTINCT PRODUCT, not per row. rendersProduct is two
	// to four queries and this list runs to hundreds of jobs over a handful of
	// products - the same memo design_jobs.go uses for the same reason.
	generated := s.generatedByProduct(ctx, rows)
	out := make([]productionJobResponse, 0, len(rows))
	for _, j := range rows {
		var batchStatus *string
		if j.BatchID != nil {
			if status, ok := batchStatusByID[*j.BatchID]; ok {
				batchStatus = &status
			}
		}
		dispatched := j.OrderID != nil && dispatchedOrderIDs[*j.OrderID]
		dto := productionJobDTO(j, jobFacts{
			BatchStatus: batchStatus, Dispatched: dispatched, ColourGatesTheBed: colourGates,
			Generated: generated[generatedKey(deref(j.Sku), deref(j.ProductName))],
		})
		if j.BatchID != nil {
			// Non-empty as well as present: an empty number would draw an
			// empty chip on the row, which reads as a bed with no name
			// rather than as a job with no bed.
			if number, ok := batchNumberByID[*j.BatchID]; ok && number != "" {
				dto.BatchNumber = &number
			}
		}
		if j.OrderID != nil {
			if number, ok := orderNumberByID[*j.OrderID]; ok {
				dto.OrderNumber = &number
			}
		}
		out = append(out, dto)
	}
	return out
}

// dedupeIDs collects the distinct non-nil ids get extracts from rows - turns
// a job list's scattered batch_id/order_id pointers into the small
// deduplicated slices ListBatchStatusesForIDs/ListDispatchedOrderIDs need.
func dedupeIDs(rows []gen.ProductionJob, get func(gen.ProductionJob) *uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, j := range rows {
		id := get(j)
		if id == nil || seen[*id] {
			continue
		}
		seen[*id] = true
		out = append(out, *id)
	}
	return out
}

func (s *Server) registerProductionJobs(r *gin.Engine) {
	g := r.Group("/production-jobs")
	g.Use(s.guards.RequireUser())
	g.GET("", s.guards.RequirePermission(auth.ProductionRead.Key()), s.listProductionJobs)
	g.GET("/:id", s.guards.RequirePermission(auth.ProductionRead.Key()), s.getProductionJob)
	g.POST("", s.guards.RequirePermission(auth.ProductionCreate.Key()), s.createProductionJob)
	g.PATCH("/:id", s.guards.RequirePermission(auth.ProductionUpdate.Key()), s.patchProductionJob)
	g.POST("/from-order/:order_id", s.guards.RequirePermission(auth.ProductionCreate.Key()), s.createJobsFromOrder)
	g.POST("/from-order/:order_id/missing", s.guards.RequirePermission(auth.ProductionCreate.Key()), s.addMissingJobs)
	g.POST("/:id/personalisation", s.guards.RequirePermission(auth.ProductionUpdate.Key()), s.validatePersonalisation)
	// What the customer changed on their own link. production:read, not
	// update: this is something to look at before making the thing, and
	// everyone on the floor needs it.
	g.GET("/:id/personalisation-changes", s.guards.RequirePermission(auth.ProductionRead.Key()), s.personalisationChanges)
	// The customer's own link, while their window is open, so the person
	// taking the phone call can send them back to the page they are
	// describing.
	g.GET("/:id/personalisation-link", s.guards.RequirePermission(auth.ProductionRead.Key()), s.personalisationLink)
	g.POST("/:id/print-file", s.guards.RequirePermission(auth.ProductionUpdate.Key()), s.setPrintFile)
	g.POST("/:id/rerender", s.guards.RequirePermission(auth.ProductionUpdate.Key()), s.rerenderProductionJob)
	s.registerJobModelUpload(g)
	g.POST("/:id/fail", s.guards.RequirePermission(auth.ProductionFail.Key()), s.failProductionJob)
	g.POST("/:id/assembly", s.guards.RequirePermission(auth.AssemblySubmit.Key()), s.submitAssembly)
	g.POST("/:id/assembly/skip", s.guards.RequirePermission(auth.AssemblySubmit.Key()), s.skipAssembly)
	g.POST("/:id/finishing", s.guards.RequirePermission(auth.FinishingSubmit.Key()), s.submitFinishing)
	g.POST("/:id/finishing/skip", s.guards.RequirePermission(auth.FinishingSubmit.Key()), s.skipFinishing)
	g.POST("/:id/qc", s.guards.RequirePermission(auth.QcSubmit.Key()), s.submitQc)
	g.POST("/:id/packaging", s.guards.RequirePermission(auth.PackagingSubmit.Key()), s.submitPackaging)
}

// --- list / get ---------------------------------------------------------------

// filterByPipelineStage keeps only the responses matching stage, in place -
// a Go-side filter (not a SQL WHERE) since pipeline_stage is computed, not a
// column: a SQL CASE would have to duplicate PipelineStage's branching logic
// across two languages, which drifts. On the paginated endpoint this means a
// page can come back short (even empty) with more matching rows past the
// cursor, since the DB's LIMIT is applied before this filter runs - callers
// polling this filter must keep following next_cursor, not stop on a short page.
func filterByPipelineStage(jobs []productionJobResponse, stage string) []productionJobResponse {
	if stage == "" {
		return jobs
	}
	out := make([]productionJobResponse, 0, len(jobs))
	for _, j := range jobs {
		if j.PipelineStage == stage {
			out = append(out, j)
		}
	}
	return out
}

func (s *Server) listProductionJobs(c *gin.Context) {
	// ?page=N is a job table's numbered page (jobs_table.go): the Production
	// Jobs page or a packaging-station queue, filtered and cut in Postgres.
	// Without it, everything below answers exactly as before.
	if numbered, paged, ok := parseOffsetPage(c); !ok {
		return
	} else if paged {
		s.listJobsTable(c, numbered)
		return
	}
	page, ok := parsePageParams(c)
	if !ok {
		return
	}
	statusFilter := nilIfEmpty(c.Query("status"))
	assemblyFilter := nilIfEmpty(c.Query("assembly_status"))
	finishingFilter := nilIfEmpty(c.Query("finishing_status"))
	qcFilter := nilIfEmpty(c.Query("qc_status"))
	packagingFilter := nilIfEmpty(c.Query("packaging_status"))
	stageFilter := c.Query("pipeline_stage")
	ctx := c.Request.Context()

	orderFilter, ok := queryUUID(c, "order_id")
	if !ok {
		return
	}
	batchFilter, ok := queryUUID(c, "batch_id")
	if !ok {
		return
	}

	if !page.paginate {
		rows, err := s.store.Q.ListProductionJobs(ctx, gen.ListProductionJobsParams{
			Status: statusFilter, AssemblyStatus: assemblyFilter, FinishingStatus: finishingFilter,
			QcStatus:        qcFilter,
			PackagingStatus: packagingFilter, OrderID: orderFilter, BatchID: batchFilter,
			Search: searchParam(c),
		})
		if err != nil {
			detail(c, http.StatusInternalServerError, "Could not list production jobs.")
			return
		}
		c.JSON(http.StatusOK,
			filterByPipelineStage(s.productionJobsDTO(ctx, asProductionJobs(rows)), stageFilter))
		return
	}

	rows, err := s.store.Q.ListProductionJobsPage(ctx, gen.ListProductionJobsPageParams{
		Status: statusFilter, AssemblyStatus: assemblyFilter, FinishingStatus: finishingFilter,
		QcStatus:        qcFilter,
		PackagingStatus: packagingFilter, OrderID: orderFilter, BatchID: batchFilter,
		CursorCreatedAt: page.cursorTS, CursorID: page.cursorID, PageLimit: page.limit,
		Search: searchParam(c),
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not list production jobs.")
		return
	}
	if n := len(rows); n > 0 {
		setNextCursor(c, n, page.limit, db.Time(rows[n-1].CreatedAt), rows[n-1].ID)
	}
	c.JSON(http.StatusOK,
		filterByPipelineStage(s.productionJobsDTO(ctx, asPagedProductionJobs(rows)), stageFilter))
}

// asProductionJobs and asPagedProductionJobs convert the list queries' rows to
// the shared job type.
//
// sqlc gives each of those queries its own Row struct, because their
// projections select personalisation_properties as a constant rather than
// reading the column - see the note on ListProductionJobs. The structs are
// otherwise field-for-field identical to gen.ProductionJob, which is what makes
// the conversion legal and free: Go converts between struct types with the same
// fields, types and tags.
//
// The alternative was to keep shipping 139 kB of JSON the list never reads.
func asProductionJobs(rows []gen.ListProductionJobsRow) []gen.ProductionJob {
	out := make([]gen.ProductionJob, len(rows))
	for i, r := range rows {
		out[i] = gen.ProductionJob(r)
	}
	return out
}

func asPagedProductionJobs(rows []gen.ListProductionJobsPageRow) []gen.ProductionJob {
	out := make([]gen.ProductionJob, len(rows))
	for i, r := range rows {
		out[i] = gen.ProductionJob(r)
	}
	return out
}

func (s *Server) getProductionJob(c *gin.Context) {
	ctx := c.Request.Context()
	j, err := s.findProductionJob(ctx, c.Param("id"))
	if err != nil {
		dbError(c, err, "That production job does not exist.", "Could not load the production job.")
		return
	}
	dto := s.singleJobDTO(ctx, j)
	// One cheap indexed lookup on a single-resource detail page (not a list
	// endpoint, so no N+1 risk) - only surfaced when the group is actually
	// bigger than this job alone, which is a no-op for the overwhelming
	// majority of jobs that were never split.
	if progress, err := s.store.Q.GetSplitJobProgress(ctx, j.ID); err == nil && progress.TotalQuantity > int64(j.Quantity) {
		dto.SplitProgress = &splitProgressResponse{
			TotalQuantity: progress.TotalQuantity, CompletedQuantity: progress.CompletedQuantity,
			RemainingQuantity: progress.TotalQuantity - progress.CompletedQuantity,
		}
	}
	c.JSON(http.StatusOK, dto)
}

// --- create -------------------------------------------------------------------

type createJobRequest struct {
	OrderID     *string `json:"order_id"`
	Description string  `json:"description" binding:"required,min=1,max=255"`
	Quantity    int32   `json:"quantity"`
}

func (s *Server) createProductionJob(c *gin.Context) {
	var req createJobRequest
	if !bindJSON(c, &req) {
		return
	}
	quantity := req.Quantity
	if quantity < 1 {
		quantity = 1
	}
	ctx := c.Request.Context()

	var orderID *uuid.UUID
	var shopifyOrderID, shopifyCustomerID *int64
	var customerName *string
	if req.OrderID != nil && *req.OrderID != "" {
		oid, err := uuid.Parse(*req.OrderID)
		if err != nil {
			detail(c, http.StatusUnprocessableEntity, "The order_id is not a valid identifier.")
			return
		}
		order, err := s.store.Q.GetOrderByID(ctx, oid)
		if err != nil {
			dbError(c, err, "That order does not exist.", "Could not load the order.")
			return
		}
		orderID = &oid
		v := order.ShopifyOrderID
		shopifyOrderID = &v
		shopifyCustomerID = order.ShopifyCustomerID
		customerName = order.CustomerName
	}

	jobNumber, err := s.store.Q.NextJobNumber(ctx)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not generate a job number.")
		return
	}
	job, err := s.store.Q.InsertProductionJob(ctx, gen.InsertProductionJobParams{
		ID: uuid.New(), JobNumber: jobNumber, OrderID: orderID, ShopifyOrderID: shopifyOrderID,
		ShopifyCustomerID: shopifyCustomerID, CustomerName: customerName,
		Description: req.Description, Quantity: quantity,
		Status: production.StatusQueued, AssemblyStatus: production.AssemblyPending,
		QcStatus: production.QcPending, PackagingStatus: production.PackagingPending,
		PersonalisationStatus: production.PersonalisationPending,
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not create the production job.")
		return
	}
	c.JSON(http.StatusCreated, s.singleJobDTO(ctx, job))
}

// --- from-order ---------------------------------------------------------------

// errJobsAlreadyCreated is CreateJobsForOrder's idempotency-guard outcome -
// distinct from a real failure so the HTTP handler can answer 409 and the
// River worker (job_creation_worker.go) can ack without retrying.
var errJobsAlreadyCreated = errors.New("production jobs already exist for this order")

// ErrOrderOutsideRun says the order is not work for the print floor.
//
// A normal outcome, not a failure, and distinguished from "built nothing"
// because the two read identically to a caller and do not mean remotely the
// same thing. Returning (nil, nil) for both made every skipped order look like
// an order that should have produced jobs and did not: the worker logged a
// WARN for each, and with ~1,450 historical orders re-examined on every
// ten-minute sync that was 5,798 of the last 7,236 lines in the production
// log. Real errors were invisible underneath it.
var ErrOrderOutsideRun = errors.New("this order is outside the current production run")

func (s *Server) createJobsFromOrder(c *gin.Context) {
	orderID, ok := parseUUIDParam(c, "order_id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	jobs, err := s.CreateJobsForOrder(ctx, orderID)
	if err != nil {
		switch {
		case errors.Is(err, errJobsAlreadyCreated):
			detail(c, http.StatusConflict, "Production jobs have already been created for this order.")
		case errors.Is(err, ErrOrderOutsideRun):
			// Used to answer 201 with an empty list, which reads as "created
			// nothing, successfully" and tells nobody why. It is not a server
			// fault either, so it must not fall through to the 500 below.
			detail(c, http.StatusUnprocessableEntity,
				"This order is outside the current production run, so there is nothing to build from it.")
		case isNoRows(err):
			detail(c, http.StatusNotFound, "That order does not exist.")
		default:
			detail(c, http.StatusInternalServerError, "Could not create the production jobs.")
		}
		return
	}
	c.JSON(http.StatusCreated, s.productionJobsDTO(ctx, jobs))
}

// CreateJobsForOrder is the Job Creation Worker's core (Stage 2 + Stage 3
// combined: SKU-match and validate in the same pass). Shared by the kept
// manual backfill endpoint above and the River worker
// (job_creation_worker.go) - not a second, divergent implementation of
// either. Idempotent: a second call for an order that already has jobs
// returns errJobsAlreadyCreated rather than duplicating them.
func (s *Server) CreateJobsForOrder(ctx context.Context, orderID uuid.UUID) ([]gen.ProductionJob, error) {
	order, err := s.store.Q.GetOrderByID(ctx, orderID)
	if err != nil {
		return nil, fmt.Errorf("load order: %w", err)
	}
	// Not every imported order is work for the print floor - see
	// ShouldCreateJobs. Returning no jobs and no error, because an order this
	// run does not cover is a normal outcome, not a failure to retry: River
	// would otherwise back off and retry it five times before giving up.
	if !ShouldCreateJobs(order) {
		// Sentinel rather than a log line here: the caller knows whether this
		// is worth saying out loud, and the worker short-circuits on it the
		// same way it does for errJobsAlreadyCreated.
		return nil, fmt.Errorf("%s: %w", order.OrderNumber, ErrOrderOutsideRun)
	}

	// A fast path only: it skips buildJobsForOrder's per-line design lookups on
	// a replay. The authoritative check is the locked one inside the
	// transaction below - this one races by construction.
	existing, err := s.store.Q.CountJobsForOrder(ctx, &orderID)
	if err != nil {
		return nil, fmt.Errorf("check existing jobs: %w", err)
	}
	if existing > 0 {
		return nil, errJobsAlreadyCreated
	}

	var items []production.LineItem
	if err := json.Unmarshal(order.LineItems, &items); err != nil {
		return nil, fmt.Errorf("order line items are corrupt: %w", err)
	}
	params, err := s.buildJobsForOrder(ctx, order, items)
	if err != nil {
		return nil, fmt.Errorf("prepare jobs: %w", err)
	}

	var created []gen.ProductionJob
	err = s.store.InTx(ctx, func(q *gen.Queries) error {
		// Lock, then re-count. Both are needed: the lock serialises concurrent
		// runs for this order (a re-sync enqueues a second job, and the manual
		// backfill endpoint can race either), and the re-count is what the
		// loser of that race sees. Under READ COMMITTED an unlocked count
		// cannot see the winner's uncommitted inserts.
		if err := q.LockOrderForJobCreation(ctx, orderID.String()); err != nil {
			return err
		}
		locked, err := q.CountJobsForOrder(ctx, &orderID)
		if err != nil {
			return err
		}
		if locked > 0 {
			return errJobsAlreadyCreated
		}
		for _, p := range params {
			job, err := q.InsertProductionJob(ctx, p)
			if err != nil {
				return err
			}
			if err := recordJobEvent(ctx, q, jobEvent{
				JobID: job.ID, EventType: production.EventJobCreated, ActorID: systemActor,
				Metadata: map[string]any{"order_id": orderID.String()},
			}); err != nil {
				return err
			}
			created = append(created, job)
		}
		// Clearing here is what makes POST /production-jobs/from-order/:id the
		// retry mechanism for a discarded import - no separate retry route.
		// A no-op on an order that never failed.
		return q.ClearOrderJobCreationFailure(ctx, orderID)
	})
	// Returned unwrapped: the 409 mapping in createJobsFromOrder and the
	// worker's success-ack both match on this sentinel, and it is not an
	// insert failure.
	if errors.Is(err, errJobsAlreadyCreated) {
		return nil, errJobsAlreadyCreated
	}
	if err != nil {
		return nil, fmt.Errorf("insert jobs: %w", err)
	}

	// THE CUSTOMER'S WINDOW OPENS HERE, for every order rather than only the
	// ones Tensor renders. Outside the transaction deliberately: it touches
	// the link queue and re-reads the order, and holding the insert open
	// across that would make job creation wait on it.
	s.openPersonalisationWindow(ctx, order)
	return created, nil
}

// buildJobsForOrder decomposes an order's line items into job insert params:
// the Job Creation Worker (Stage 2) and Validation (Stage 3) combined into one
// pass. Each line's SKU is matched against the design catalog
// (matchDesignForSKU); a match's print facts override the Shopify-
// property-sourced fallback (which is a best guess, per mapShopifyLineItems'
// own comment). No match still creates the job - flagged with issue_reason,
// never dropped, matching the "never allow bad jobs into batching" rule (a
// flagged job is simply excluded from ListBatchableJobs until fixed).
//
// One job per line, EXCEPT where the registry says the product prints from
// several design files - then one job per file. A Soulmate Combo is a plank, a
// rose and a keychain sold as one line, and as one job it rendered only the
// plank: JOB-115257 carried "Name On 3D Rose" and "Name On Heart Keychain" and
// printed neither. Three jobs is also what is physically true, since a job is
// what carries a colour, takes a place on a bed and gets its own QC - and the
// rose is not the plank's colour.
// maxPerUnitSplit bounds how far a line is broken up for the customer.
//
// Each unit costs its own 20-45 second render at import, so fifty personalised
// keychains would be half an hour of OpenSCAD before anybody is messaged - and
// nobody is editing fifty names on a phone inside a thirty-minute window
// anyway. Past this the line stays one job and the customer's correction
// applies to every unit of it, which is what happened before any of this
// existed.
const maxPerUnitSplit = 10

// splitsPerUnit reports whether this line becomes one job per unit.
//
// Gated on the feature switch, so a deployment with the check turned off
// creates jobs exactly as it always did. That matters more than it looks: this
// is the one change here that alters the shape of the production queue for
// every order, not just the ones a customer is asked about.
func (s *Server) splitsPerUnit(li production.LineItem, quantity int32) bool {
	return s.cfg.PersonalisationCheckEnabled &&
		li.PersonalisationRequired &&
		quantity > 1 && quantity <= maxPerUnitSplit
}

func (s *Server) buildJobsForOrder(
	ctx context.Context, order gen.Order, items []production.LineItem,
) ([]gen.InsertProductionJobParams, error) {
	// A Soulmate COMBO sold as one line (SC-RED, SCWL-RED) is made as its three
	// items, exactly like the bundle it is now - see legacy_combo.go.
	items = s.expandLegacyCombos(ctx, items)
	shopifyID := order.ShopifyOrderID
	out := make([]gen.InsertProductionJobParams, 0, len(items))
	// Runs across PARTS, not lines, so a line that prints one thing numbers
	// the way it always did: JOB-115257, -2, -3 across the order.
	//
	// A line that prints SEVERAL is named for its parts instead - see
	// jobNumberForPart. Both forms are read by orderNumberFromJobNumber
	// unchanged, which is the only thing downstream that reads a job number
	// rather than storing it.
	jobIndex := 0
	// Numbers minted in THIS call. JobNumberExists cannot see them: every
	// param is built here and inserted by the caller afterwards, so two parts
	// of one order would both find their name free and collide on the unique
	// index - which aborts the transaction and leaves the order with no jobs
	// at all.
	minted := map[string]bool{}
	for _, li := range items {
		// A pack whose contents are their own lines prints nothing itself.
		if li.Container {
			continue
		}
		// A line with no SKU takes its registry product's stand-in SKU, so
		// everything below - and every SKU lookup after it - finds the
		// product. See resolveLineSKU.
		li = s.resolveLineSKU(ctx, li)
		quantity := int32(li.Quantity)
		if quantity < 1 {
			quantity = 1
		}
		status, confirms := production.AutoValidatePersonalisation(li)

		// A product Tensor renders itself has no design and never will, so
		// looking one up would stamp 'no_approved_design' - a job waiting on a
		// designer who is never coming. It waits on its own render instead,
		// which is 'stl_missing', and the generator clears that when the model
		// lands. See dnp_generate.go.
		var match production.MatchResult
		generated := s.rendersProduct(ctx, deref(li.SKU), li.ProductName)
		if !generated {
			match = s.matchDesignForSKU(ctx, li.SKU)
		}

		// Resolved once per line, not once per part: three parts would
		// otherwise be three identical registry lookups.
		roles := s.jobPartRoles(ctx, li, generated)

		// ONE JOB PER UNIT when the customer will be asked about them.
		//
		// Three planks ordered together are three things to name, and the
		// customer wants different names on each - which is impossible while
		// quantity is an integer on one row carrying one set of
		// personalisation values. Each unit needs its own values, its own
		// render and its own model to look at, which is exactly what a job
		// already is.
		//
		// Siblings, not splits: split_of_job_id is for a bed peeling units off
		// a job it could not fit whole, and those fragments share one set of
		// values. These do not share values, and grouping them as one order of
		// three would be claiming they do.
		perUnit := s.splitsPerUnit(li, quantity)
		units, jobQuantity := int32(1), quantity
		if perUnit {
			units, jobQuantity = quantity, 1
		}

		for _, role := range roles {
			for range units {
				// Named for the Shopify order, so the job, the order and the
				// customer's own paperwork all carry the same number. Falls
				// back to the sequence when the order number has no digits to
				// borrow.
				//
				// And named for the PART when the line prints more than one,
				// so three jobs off one combo say which is the plank and
				// which the keychain instead of reading -2 and -3.
				//
				// And named for the ITEM when the line is one of a Shopify
				// bundle's products - the combo's rose arrives as its own line,
				// and its job should say ROSE, not -2. See bundleJobBase.
				base := ""
				if len(roles) > 1 {
					base = jobNumberForPart(order.OrderNumber, role)
				} else if strings.TrimSpace(li.Bundle) != "" {
					base = s.bundleJobBase(ctx, order.OrderNumber, li, role)
				}
				jobNumber, err := s.numberForJob(ctx, order.OrderNumber, base, jobIndex, minted)
				if err != nil {
					return nil, err
				}
				minted[jobNumber] = true
				jobIndex++

				p := s.jobParamsFor(jobParamsInput{
					order: order, shopifyID: shopifyID, li: li, jobNumber: jobNumber,
					role: role, quantity: jobQuantity, status: status, confirms: confirms,
					generated: generated, match: match,
				})
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// jobPartRoles is the design files one line becomes jobs for.
//
// Always at least one entry. "" means the job carries the default part_role,
// which is every job that existed before combos and every product that prints
// one thing - so the single-job path is untouched rather than re-expressed.
func (s *Server) jobPartRoles(
	ctx context.Context, li production.LineItem, generated bool,
) []string {
	if !generated {
		// An uploaded design is one file by definition.
		return []string{""}
	}
	return singleJobRoles(s.partRolesForSKU(ctx, deref(li.SKU)))
}

// singleJobRoles turns the registry's parts for a line into the roles its jobs
// carry.
//
// THE ONE-PART CASE WAS COLLAPSED TO "", meaning the default part, body. That
// was right while every single-part product's part was called body - FCF and
// TSM both are - and wrong the moment a part could be named anything, which
// the registry's Add part dialog now allows ("plank, rose, keychain").
//
// Measured on the Desk Name Plank: one part, named "desk plank". Its job was
// created as body, the render looked for a design and a mapping under body,
// found neither, and fell through to the Dual Name Plank template:
//
//	a plank needs both names; got first="" second=""
//
// A desk plate rendered as a two-name plank, on every order, with nothing
// pointing at the part name as the cause.
//
// So a single part is passed through UNLESS it is body. That keeps every
// existing product byte-identical - their one part is body, and they still
// get "" - which is the property the old comment was protecting: not writing
// 'body' where nothing wrote it before. Job numbering is unaffected, because
// a line only takes per-part job numbers when it has more than one part.
func singleJobRoles(roles []string) []string {
	if len(roles) == 0 {
		// A product the registry does not describe: the single job it has
		// always been.
		return []string{""}
	}
	if len(roles) == 1 && strings.EqualFold(strings.TrimSpace(roles[0]), designRoleBody) {
		return []string{""}
	}
	return roles
}

// jobParamsInput is what building one job needs. A struct because it is nine
// values and a nine-parameter function is not one anybody can call correctly.
type jobParamsInput struct {
	order     gen.Order
	shopifyID int64
	li        production.LineItem
	jobNumber string
	// role is the design file this job prints, or "" for a product that
	// prints one thing.
	role      string
	quantity  int32
	status    string
	confirms  production.Confirms
	generated bool
	match     production.MatchResult
}

// jobParamsFor builds one job's insert parameters.
//
// Split out of buildJobsForOrder when a line stopped being one job: the body
// is the same work it always did, called once per part instead of once per
// line.
func (s *Server) jobParamsFor(in jobParamsInput) gen.InsertProductionJobParams {
	order, li, quantity := in.order, in.li, in.quantity
	status, confirms, match := in.status, in.confirms, in.match
	shopifyID := in.shopifyID
	jobNumber := in.jobNumber
	generated := in.generated

	p := gen.InsertProductionJobParams{
		ID: uuid.New(), JobNumber: jobNumber,
		OrderID: ptr(order.ID), ShopifyOrderID: &shopifyID,
		ShopifyCustomerID: order.ShopifyCustomerID, CustomerName: order.CustomerName,
		Description: descriptionOf(li), Quantity: quantity,
		Status: production.StatusQueued, AssemblyStatus: production.AssemblyPending,
		QcStatus: production.QcPending, PackagingStatus: production.PackagingPending,
		Sku: li.SKU, ProductName: nonEmptyPtr(li.ProductName),
		Material: li.Material, Colour: li.Colour, NozzleProfile: li.NozzleProfile,
		FilamentGramsRequired:     filamentForQty(li.FilamentGrams, quantity),
		EstimatedPrintTimeMinutes: intPtrToInt32(li.EstimatedPrintTimeMinutes),
		DueDate:                   db.Timestamptz(li.DueDate),
		Priority:                  jobPriorityRank(order, li),
		PersonalisationName:       li.PersonalisationName, PersonalisationFont: li.PersonalisationFont,
		PersonalisationColour: li.PersonalisationColour, PersonalisationVariant: li.PersonalisationVariant,
		PersonalisationStatus: status,
		NameConfirmed:         confirms.Name, PhotoConfirmed: confirms.Photo, FontConfirmed: confirms.Font,
		ColourConfirmed: confirms.Colour, VariantConfirmed: confirms.Variant,
		CustomerApprovalReceived: confirms.Approval,
		Colours:                  []byte("[]"),
		// Snapshotted, not looked up: the job must show what it was made
		// from even after the order is re-synced and its line items are
		// rewritten - the same reason material and bbox are copied here.
		VariantTitle:              li.VariantTitle,
		PersonalisationProperties: propertiesJSON(li.Properties),
	}
	if generated {
		reason := production.IssueSTLMissing
		p.IssueReason = &reason

		// There is nothing for a person to confirm about a generated
		// product's personalisation. The two names and the heart count are
		// not preferences somebody checks against a proof - they are the
		// INPUTS the model is built from, consumed directly by OpenSCAD.
		// The font is the template's, and the colour is the SKU.
		//
		// Left as 'pending' these jobs sat behind "Waiting for
		// personalisation details to be confirmed" for ever, waiting on a
		// check with nothing to check: no order carries a font, colour or
		// variant property, so font_confirmed and its two siblings could
		// never become true.
		p.PersonalisationStatus = production.PersonalisationNotRequired
		p.NameConfirmed = true
		p.PhotoConfirmed = true
		p.FontConfirmed = true
		p.ColourConfirmed = true
		p.VariantConfirmed = true
		p.CustomerApprovalReceived = true

		// The colour the customer chose, which for a generated product
		// arrives only in the variant - "SKY BLUE / NO LIGHT". Without
		// this a plank reaches the planner with no colour at all, and
		// colour is what decides which planks can share a bed and which
		// filament has to be loaded.
		if colour := colourFromVariant(li.VariantTitle); colour != "" {
			p.Colour = &colour
			if raw, err := json.Marshal([]string{colour}); err == nil {
				p.Colours = raw
			}
		}
	} else {
		applyMatch(&p, match, quantity)
	}

	// Last resort: the colour the ORDER itself states.
	//
	// A generated product takes its colour from the variant just above, and
	// a matched design supplies its own - but a line that matched no design
	// still names a colour on the order, and that was simply dropped. Colour
	// now decides which jobs may share a bed (see production.GroupByColour),
	// so a colourless job cannot be batched at all. Reading what the customer
	// actually ordered is better than leaving it queued for ever.
	if isEmptyColours(p.Colours) && li.Colour != nil {
		if c := strings.TrimSpace(*li.Colour); c != "" {
			if raw, err := json.Marshal([]string{c}); err == nil {
				p.Colours = raw
			}
			if p.Colour == nil {
				p.Colour = &c
			}
		}
	}

	// Which of the product's design files this job prints. Left unset for
	// a product that prints one thing, so the column's own default stands
	// and every job that existed before parts reads identically.
	if role := strings.TrimSpace(in.role); role != "" {
		p.PartRole = &role
		// Named in the description too, because three rows on a bed list
		// reading "Soulmate COMBO with LIGHT - RED" tell an operator
		// nothing about which one is in front of them.
		p.Description = fmt.Sprintf("%s - %s", p.Description, role)
	}
	return p
}

// isEmptyColours reports whether a job's colours snapshot carries nothing -
// unset, or the empty array the insert defaults to.
func isEmptyColours(raw []byte) bool {
	return len(decodeColours(raw)) == 0
}

// Model states a job can be in, from the point of view of "can this be
// printed yet".
const (
	// ModelReady - the job has geometry and needs nothing from anyone.
	ModelReady = "ready"
	// ModelGenerating - a product Tensor builds itself, whose render has not
	// landed yet. No human step; it clears on its own.
	ModelGenerating = "generating"
	// ModelFailed - a render that will not succeed on its own. Distinct from
	// generating because the two look identical on the job otherwise (no print
	// file either way) and the difference is whether anyone needs to act.
	ModelFailed = "failed"
	// ModelApprovalRequired - a product Tensor cannot build. Somebody has to
	// supply the model, and supplying it IS the approval: attaching a file is
	// what releases the job into batching.
	ModelApprovalRequired = "approval_required"
	// ModelAwaitingCustomer - Tensor builds this and is deliberately NOT
	// building it yet, because the customer still has a say.
	//
	// It read as "Creating" before, which is a claim that work is happening:
	// an operator watched a job say it was being built for the whole
	// thirty-minute window and reasonably concluded something had jammed. The
	// Personalisation column said awaiting_customer beside it, so the screen
	// contradicted itself and the louder half was wrong.
	ModelAwaitingCustomer = "awaiting_customer"
)

// findProductionJob resolves a job by either identifier.
//
// The uuid is what the database joins on; the job number - "JOB-114556" - is
// what a person reads off a plank, quotes to a customer and types into a
// browser. Both are unique, so accepting both costs one branch and means the
// URL can carry the number that means something instead of a uuid nobody can
// read back over the phone.
//
// Uuid is tried first because it is the exact form every internal link uses;
// only something that is not a uuid is looked up as a number, so a job whose
// number somehow looked like a uuid could still be reached by id.
func (s *Server) findProductionJob(ctx context.Context, ref string) (gen.ProductionJob, error) {
	if id, err := uuid.Parse(ref); err == nil {
		return s.store.Q.GetProductionJobByID(ctx, id)
	}
	return s.store.Q.GetProductionJobByNumber(ctx, ref)
}

// modelStatusOf reports whether a job can be printed, and if not, who is
// waiting on whom.
func modelStatusOf(j gen.ProductionJob, generated bool) string {
	// A REBUILD IN FLIGHT OUTRANKS HAVING A FILE, and this has to be the first
	// branch. A job being re-rendered does have a model; it is the wrong one,
	// and until this said so nothing could tell a settled model from one about
	// to be replaced.
	//
	// Three things follow from the order. The queue pill reads "Creating"
	// during a rebuild instead of "Ready". batchingBlockedReason's existing
	// ModelGenerating early return then treats a render-pending job as making
	// progress rather than blocked, so excluding it from planning puts no red
	// row on the screen. And replateWhenRendersSettle's sibling guard starts
	// working: it asks whether a sibling is ModelGenerating, which was false
	// for any sibling still holding its OLD file - so a four-plank bed
	// re-plated on the first render to land and baked in three models that
	// were about to change, the exact failure its own comment says it prevents.
	// A render in flight still outranks this: the branch below is about a job
	// nobody is rendering, and ModelRenderQueuedAt means somebody is.
	if j.ModelRenderQueuedAt.Valid {
		return ModelGenerating
	}
	if j.PrintFileID != nil {
		return ModelReady
	}
	// HELD FOR ITS CUSTOMER, which is not the same as being built.
	//
	// Third, so a render actually running and an attached model both still
	// outrank it - a job mid-rebuild is being worked on whatever its
	// personalisation status says.
	if generated && j.PersonalisationStatus == production.PersonalisationAwaitingCustomer {
		return ModelAwaitingCustomer
	}

	if generated {
		// Checked before "generating": a failed render is still a render that
		// has not landed, and reporting it as in-progress would leave the job
		// looking busy for ever.
		if j.ModelError != nil {
			return ModelFailed
		}
		// Judged before the product was set up, so no render was ever queued.
		// Reporting it as Generating left the job looking busy for ever - see
		// job_set_up_after.go. Failed, with its own sentence and the Rebuild
		// control, is the truth and a state the dashboard already draws.
		if judgedBeforeSetup(j) {
			return ModelFailed
		}
		return ModelGenerating
	}
	return ModelApprovalRequired
}

// reportableModelError is the renderer's complaint, but only for a job the
// renderer was ever meant to touch.
//
// A product Tensor does not generate has no render of its own, so a model_error
// on it is debris - left by a misclassification, or by a SKU that once looked
// generated and no longer does. Showing it puts a red renderer message
// ("a plank needs both names") against a photo frame, which is both wrong and
// unactionable: the remedy is to upload a model, and the queue already offers
// that. This is the contract ModelError's own doc comment states - null unless
// the status is "failed" - which the DTO previously did not keep.
func reportableModelError(j gen.ProductionJob, generated bool) *string {
	if modelStatusOf(j, generated) != ModelFailed {
		return nil
	}
	// A job failed by judgedBeforeSetup has no renderer complaint - nothing
	// ever ran - so it says why, rather than drawing "Oops" with no reason.
	if j.ModelError == nil && judgedBeforeSetup(j) {
		wording := setUpAfterOrderWording
		return &wording
	}
	return j.ModelError
}

// numberForJob picks this job's number: its part's name where it has one, the
// order-and-index form otherwise.
//
// A base already taken takes a counted suffix - JOB-116456-ROSE-2 - which is
// what two of the same combo on one order need. Taken is asked of the
// database AND of what this call has already minted, because the inserts have
// not happened yet.
func (s *Server) numberForJob(
	ctx context.Context, orderNumber, base string, index int, minted map[string]bool,
) (string, error) {
	if base == "" {
		return s.jobNumberFor(ctx, orderNumber, index)
	}
	for attempt := range maxPartNumberAttempts {
		candidate := base
		if attempt > 0 {
			candidate = fmt.Sprintf("%s-%d", base, attempt+1)
		}
		if minted[candidate] {
			continue
		}
		taken, err := s.store.Q.JobNumberExists(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	// Past that something is wrong with the assumption, not with this order.
	// The sequence always works, and a job numbered oddly beats no job.
	obs.FromContext(ctx).Warn("could not name a job after its part; using the sequence",
		"order", orderNumber, "base", base)
	return s.store.Q.NextJobNumber(ctx)
}

// maxPartNumberAttempts bounds the search for a free part-named number.
//
// Ten of the same combo on one order is already past maxPerUnitSplit, so this
// is a guard against a loop rather than a limit anybody reaches.
const maxPartNumberAttempts = 12

// jobNumberFor names the index-th job on an order after the order itself,
// falling back to the sequence.
//
// The fallback covers two cases. An order number with no digits to borrow has
// nothing to derive from; and a number already taken would violate the unique
// index, which aborts the transaction and leaves the order with NO jobs - a
// far worse outcome than a job numbered from the sequence. Order numbers are
// unique, so the second should never happen; it is guarded because the cost of
// the check is one indexed lookup and the cost of being wrong is a lost order.
func (s *Server) jobNumberFor(ctx context.Context, orderNumber string, index int) (string, error) {
	if candidate := jobNumberForOrder(orderNumber, index); candidate != "" {
		taken, err := s.store.Q.JobNumberExists(ctx, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
		obs.FromContext(ctx).Warn("job number already taken; falling back to the sequence",
			"order", orderNumber, "candidate", candidate)
	}
	return s.store.Q.NextJobNumber(ctx)
}

// colourFromVariant reads the filament colour out of a storefront variant.
//
// The store sells colour and the light option as one string - "SKY BLUE / NO
// LIGHT", "RED / I NEED LIGHT + Rs390" - so the colour is everything before
// the first slash. Only the colour is taken: the light option is a fulfilment
// extra, not something that changes which filament goes in the printer.
func colourFromVariant(variant *string) string {
	if variant == nil {
		return ""
	}
	colour, _, _ := strings.Cut(*variant, "/")
	return strings.TrimSpace(colour)
}

// propertiesJSON encodes a line's custom attributes for the job snapshot.
//
// Always valid JSON: the column is NOT NULL, and a line with nothing on it is
// an empty list rather than a null the reader has to guard.
func propertiesJSON(props []production.LineProp) []byte {
	if len(props) == 0 {
		return []byte("[]")
	}
	raw, err := json.Marshal(props)
	if err != nil {
		return []byte("[]")
	}
	return raw
}

// defaultUnitPrintMinutes derives a per-unit print time from the bounding box
// already snapshotted onto the job. Zero when there is no usable box, which the
// caller treats as "still no estimate" rather than "zero minutes".
func defaultUnitPrintMinutes(p *gen.InsertProductionJobParams) int32 {
	if p.BboxXMm == nil || p.BboxYMm == nil || p.BboxZMm == nil {
		return 0
	}
	return int32(production.DefaultPrintTimeMinutes(*p.BboxXMm, *p.BboxYMm, *p.BboxZMm))
}

// applyMatch overlays a matched design's print facts onto a job's insert
// params, or records why nothing was matched.
func applyMatch(p *gen.InsertProductionJobParams, match production.MatchResult, quantity int32) {
	if !match.Matched() {
		p.IssueReason = &match.Reason
		return
	}
	d := match.Design
	p.Material = nonEmptyPtr(d.Material)
	if len(d.Colours) > 0 {
		if raw, err := json.Marshal(d.Colours); err == nil {
			p.Colours = raw
		}
	}
	p.PrintFileID = d.PrintFileID
	p.LeftNozzleMm, p.RightNozzleMm, p.FlowPct, p.QualityMm = d.LeftNozzleMM, d.RightNozzleMM, d.FlowPct, d.QualityMM
	if d.MachineFamily != "" {
		p.MachineFamily = &d.MachineFamily
	}
	if d.PrintTimeMin != nil {
		v := int32(*d.PrintTimeMin)
		p.EstimatedPrintTimeMinutes = &v
	}
	if d.FilamentGrams != nil {
		v := *d.FilamentGrams * float64(quantity)
		p.FilamentGramsRequired = &v
	}
	// Geometry/slice snapshot (see 0030_job_geometry_snapshot.sql). Bbox and
	// colour count are per-unit facts, not scaled. Support/purge weight scale
	// by quantity, matching FilamentGramsRequired's whole-job-total
	// convention above - same source metric, same reasoning.
	p.BboxXMm, p.BboxYMm, p.BboxZMm = d.BboxXMM, d.BboxYMM, d.BboxZMM
	p.ColourCount = intPtrToInt32(d.ColourCount)
	if d.SupportWeightG != nil {
		v := *d.SupportWeightG * float64(quantity)
		p.SupportWeightG = &v
	}
	if d.PurgeWeightG != nil {
		v := *d.PurgeWeightG * float64(quantity)
		p.PurgeWeightG = &v
	}
	// Fix: these two columns already existed and are already read by the
	// planner's compatibility grouping (groupKey), but were never populated
	// here - every job had the same false/0 value on both axes.
	p.SupportUsed, p.InfillPct = d.SupportUsed, d.InfillPct
	// Every job leaves here with a per-unit print time, even when its design
	// has never been sliced.
	//
	// The design catalogue is the proper source (GetLatestMetricsForDesign
	// above), but most designs carry no metrics yet, and a job with no estimate
	// is not merely imprecise - it is invisible to scheduling. batchTimeFromJobs
	// returns nothing for a whole batch if a single job on it lacks a time, so
	// one unmeasured job strips the estimate from every job beside it and the
	// machine scheduler then ranks that bed as free work.
	//
	// Derived from the bounding box rather than a flat constant so parts at
	// least order correctly against each other; a constant reproduces the
	// FAKE_SLICE failure where every design took the same 25 minutes. Replaced
	// by the real plate slice once the batch is committed.
	if p.EstimatedPrintTimeMinutes == nil {
		if minutes := defaultUnitPrintMinutes(p); minutes > 0 {
			p.EstimatedPrintTimeMinutes = &minutes
		}
	}
	if p.PrintFileID == nil {
		reason := production.IssueSTLMissing
		p.IssueReason = &reason
	}
	// A job with no machine family is no longer flagged unprintable.
	//
	// It was, and the reasoning held at the time: batchMachineFamily refuses to
	// guess a family, so a bed of familyless jobs was created with machine_id
	// null and no machine could ever pick it up - 68 queued jobs sat across five
	// Drafts while the printers stood idle.
	//
	// What changed is the meaning of "unset". assignMachineForBatch now reads an
	// empty family as ANY online machine rather than none, matching how
	// batchFamilyFromRows and pipelinesFor already widen rather than refuse.
	// Nothing about a plate is class-specific - every plate is packed onto one
	// 330mm bed - and which printer runs it is BambuBuddy's decision, made
	// against real AMS trays when it slices.
	//
	// IssueProfileMissing stays in the taxonomy and stays settable by hand: an
	// operator may still say a job is waiting on a printer profile. Nothing
	// writes it automatically any more.
}

// --- PATCH --------------------------------------------------------------------

func (s *Server) patchProductionJob(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	body, ok := readBody(c)
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		detail(c, http.StatusUnprocessableEntity, "The request body is invalid.")
		return
	}

	user, _ := auth.UserFrom(c)
	allowed := production.AllowedPatchFields(roleStrings(user.Roles))
	for field := range raw {
		if !allowed[field] {
			detail(c, http.StatusForbidden, "You cannot change '"+field+"'.")
			return
		}
	}

	params := gen.UpdateProductionJobFieldsParams{ID: id}
	if !applyJobPatch(c, raw, &params) {
		return
	}
	if !s.applyBatchAssignment(c, raw, &params) {
		return
	}

	// 404 if the job does not exist (the update would otherwise report no rows).
	if _, err := s.store.Q.GetProductionJobByID(c.Request.Context(), id); err != nil {
		dbError(c, err, "That production job does not exist.", "Could not load the production job.")
		return
	}
	job, err := s.store.Q.UpdateProductionJobFields(c.Request.Context(), params)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not update the production job.")
		return
	}
	c.JSON(http.StatusOK, s.singleJobDTO(c.Request.Context(), job))
}

// applyJobPatch validates and copies the provided PATCH fields into params.
func applyJobPatch(c *gin.Context, raw map[string]json.RawMessage, params *gen.UpdateProductionJobFieldsParams) bool {
	if v, ok := raw["status"]; ok {
		var status string
		if !decodeField(c, v, &status) {
			return false
		}
		if status == production.StatusFailed {
			detail(c, http.StatusUnprocessableEntity, "A job can only be failed through the fail action.")
			return false
		}
		if !production.ValidStatusTarget(status) {
			detail(c, http.StatusUnprocessableEntity, "That status is not valid.")
			return false
		}
		params.Status = &status
	}
	if !patchEnum(c, raw, "finishing_status", production.ValidFinishingStatus, func(v string) { params.FinishingStatus = &v }) {
		return false
	}
	if !patchEnum(c, raw, "assembly_status", production.ValidAssemblyStatus, func(v string) { params.AssemblyStatus = &v }) {
		return false
	}
	if !patchEnum(c, raw, "qc_status", production.ValidQcStatus, func(v string) { params.QcStatus = &v }) {
		return false
	}
	if !patchEnum(c, raw, "packaging_status", production.ValidPackagingStatus, func(v string) { params.PackagingStatus = &v }) {
		return false
	}
	// issue_reason takes patchField[*string] rather than patchEnum because the
	// point of exposing it is clearing it: only a *string decodes JSON null,
	// and patchEnum is string-only. Empty string clears too, matching
	// UpdateDesignSku's existing frontend contract.
	if !patchField(c, raw, "issue_reason",
		func(v *string) string {
			if v == nil || *v == "" || production.ValidIssueReason(*v) {
				return ""
			}
			return "That issue_reason is not valid."
		},
		func(v *string) {
			params.SetIssueReason = true
			if v != nil && *v == "" {
				v = nil
			}
			params.IssueReason = v
		},
	) {
		return false
	}
	if v, ok := raw["priority"]; ok {
		var p int32
		if !decodeField(c, v, &p) {
			return false
		}
		params.Priority = &p
	}
	if v, ok := raw["held"]; ok {
		var h bool
		if !decodeField(c, v, &h) {
			return false
		}
		params.Held = &h
	}
	// batch_id is handled by the caller (patchProductionJob), which has store access
	// to validate the target batch exists.
	return true
}

// applyBatchAssignment validates and applies a batch_id change: a null clears the
// assignment, a non-null id must refer to an existing batch.
func (s *Server) applyBatchAssignment(c *gin.Context, raw map[string]json.RawMessage, params *gen.UpdateProductionJobFieldsParams) bool {
	v, ok := raw["batch_id"]
	if !ok {
		return true
	}
	var idStr *string
	if !decodeField(c, v, &idStr) {
		return false
	}
	params.SetBatchID = true
	if idStr == nil || *idStr == "" {
		params.BatchID = nil
		return true
	}
	batchID, err := uuid.Parse(*idStr)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "The batch_id is not a valid identifier.")
		return false
	}
	if _, err := s.store.Q.GetBatchByID(c.Request.Context(), batchID); err != nil {
		dbError(c, err, "That batch does not exist.", "Could not load the batch.")
		return false
	}
	params.BatchID = &batchID
	return true
}

// patchEnum decodes an optional string field, validates it, and applies it.
func patchEnum(c *gin.Context, raw map[string]json.RawMessage, field string, valid func(string) bool, set func(string)) bool {
	v, ok := raw[field]
	if !ok {
		return true
	}
	var value string
	if !decodeField(c, v, &value) {
		return false
	}
	if !valid(value) {
		detail(c, http.StatusUnprocessableEntity, "That "+field+" is not valid.")
		return false
	}
	set(value)
	return true
}

// --- personalisation ----------------------------------------------------------

type personalisationRequest struct {
	NameConfirmed            bool    `json:"name_confirmed"`
	PhotoConfirmed           bool    `json:"photo_confirmed"`
	FontConfirmed            bool    `json:"font_confirmed"`
	ColourConfirmed          bool    `json:"colour_confirmed"`
	VariantConfirmed         bool    `json:"variant_confirmed"`
	CustomerApprovalReceived bool    `json:"customer_approval_received"`
	Notes                    *string `json:"notes"`
	PhotoFileID              *string `json:"photo_file_id"`
}

func (s *Server) validatePersonalisation(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req personalisationRequest
	if !bindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()

	if _, err := s.store.Q.GetProductionJobByID(ctx, id); err != nil {
		dbError(c, err, "That production job does not exist.", "Could not load the production job.")
		return
	}
	photoFileID, ok := s.resolveOptionalFile(c, req.PhotoFileID)
	if !ok {
		return
	}

	confirms := production.Confirms{
		Name: req.NameConfirmed, Photo: req.PhotoConfirmed, Font: req.FontConfirmed,
		Colour: req.ColourConfirmed, Variant: req.VariantConfirmed, Approval: req.CustomerApprovalReceived,
	}
	status := production.StatusFor(confirms)
	var validatedAt pgtype.Timestamptz
	var validatedBy *string
	if status == production.PersonalisationValidated {
		validatedAt = db.Timestamptz(nowPtr())
		uid := currentUserID(c)
		validatedBy = &uid
	}

	job, err := s.store.Q.ValidateProductionJobPersonalisation(ctx, gen.ValidateProductionJobPersonalisationParams{
		ID: id, NameConfirmed: req.NameConfirmed, PhotoConfirmed: req.PhotoConfirmed,
		FontConfirmed: req.FontConfirmed, ColourConfirmed: req.ColourConfirmed,
		VariantConfirmed: req.VariantConfirmed, CustomerApprovalReceived: req.CustomerApprovalReceived,
		PersonalisationNotes: req.Notes, PersonalisationPhotoFileID: photoFileID,
		PersonalisationStatus: status, PersonalisationValidatedBy: validatedBy,
		PersonalisationValidatedAt: validatedAt,
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not record the personalisation.")
		return
	}
	if status == production.PersonalisationValidated {
		s.triggerBatchPlanIfThresholdMet(ctx)
	}
	c.JSON(http.StatusOK, s.singleJobDTO(ctx, job))
}

// --- print file ---------------------------------------------------------------

type printFileRequest struct {
	FileID string `json:"file_id" binding:"required"`
}

func (s *Server) setPrintFile(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req printFileRequest
	if !bindJSON(c, &req) {
		return
	}
	fileID, err := uuid.Parse(req.FileID)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "The file_id is not a valid identifier.")
		return
	}
	ctx := c.Request.Context()

	if _, err := s.store.Q.GetProductionJobByID(ctx, id); err != nil {
		dbError(c, err, "That production job does not exist.", "Could not load the production job.")
		return
	}
	if _, err := s.store.Q.GetFileAsset(ctx, fileID); err != nil {
		dbError(c, err, "That file does not exist.", "Could not load the file.")
		return
	}
	job, err := s.store.Q.SetProductionJobPrintFile(ctx, gen.SetProductionJobPrintFileParams{
		ID: id, PrintFileID: &fileID,
	})
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not set the print file.")
		return
	}
	// The upload may have cleared an stl_missing flag, which is precisely the
	// event that makes a job batchable - without this it would wait for the
	// periodic tick.
	if job.IssueReason == nil {
		s.triggerBatchPlanIfThresholdMet(ctx)
	}
	c.JSON(http.StatusOK, s.singleJobDTO(ctx, job))
}

// --- fail ---------------------------------------------------------------------

type failJobRequest struct {
	Reason              string   `json:"reason" binding:"required"`
	Notes               *string  `json:"notes"`
	FilamentWastedGrams *float64 `json:"filament_wasted_grams"`
	TimeWastedMinutes   *int32   `json:"time_wasted_minutes"`
}

type failJobResponse struct {
	FailedJob  productionJobResponse `json:"failed_job"`
	ReprintJob productionJobResponse `json:"reprint_job"`
}

func (s *Server) failProductionJob(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req failJobRequest
	if !bindJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()

	failed, reprint, err := s.FailProductionJob(ctx, id, FailJobInput{
		Reason: req.Reason, Notes: req.Notes,
		FilamentWastedGrams: req.FilamentWastedGrams, TimeWastedMinutes: req.TimeWastedMinutes,
	}, currentUserID(c))
	if err != nil {
		writeStatusError(c, err, "Could not fail the production job.")
		return
	}
	c.JSON(http.StatusOK, failJobResponse{
		FailedJob: s.singleJobDTO(ctx, failed), ReprintJob: s.singleJobDTO(ctx, reprint),
	})
}

// splitProductionJob builds a fragment of src carrying `quantity` units. The
// job number is passed in rather than minted here: it now comes from a database
// sequence (NextJobNumber), so it needs the caller's queries handle - and the
// caller is already inside the transaction the fragment is inserted in.
func splitProductionJob(src gen.ProductionJob, quantity int32, jobNumber string) gen.InsertProductionJobParams {
	return gen.InsertProductionJobParams{
		ID: uuid.New(), JobNumber: jobNumber,
		OrderID: src.OrderID, ShopifyOrderID: src.ShopifyOrderID,
		ShopifyCustomerID: src.ShopifyCustomerID, CustomerName: src.CustomerName,
		Description: src.Description, Quantity: quantity,
		Status: production.StatusQueued, AssemblyStatus: production.AssemblyPending,
		QcStatus: production.QcPending, PackagingStatus: production.PackagingPending,
		Sku: src.Sku, ProductName: src.ProductName, Material: src.Material, Colour: src.Colour,
		NozzleProfile: src.NozzleProfile, FilamentGramsRequired: db.NumFloatPtr(src.FilamentGramsRequired),
		PrintFileID: src.PrintFileID, EstimatedPrintTimeMinutes: src.EstimatedPrintTimeMinutes,
		DueDate: src.DueDate, Priority: src.Priority,
		PersonalisationName: src.PersonalisationName, PersonalisationFont: src.PersonalisationFont,
		PersonalisationColour: src.PersonalisationColour, PersonalisationVariant: src.PersonalisationVariant,
		PersonalisationStatus: src.PersonalisationStatus,
		NameConfirmed:         src.NameConfirmed, PhotoConfirmed: src.PhotoConfirmed, FontConfirmed: src.FontConfirmed,
		ColourConfirmed: src.ColourConfirmed, VariantConfirmed: src.VariantConfirmed,
		CustomerApprovalReceived:   src.CustomerApprovalReceived,
		PersonalisationPhotoFileID: src.PersonalisationPhotoFileID,
		SplitOfJobID:               ptr(src.ID),
		Colours:                    src.Colours,
		SupportUsed:                src.SupportUsed,
		InfillPct:                  db.NumFloatPtr(src.InfillPct),
		LeftNozzleMm:               db.NumFloatPtr(src.LeftNozzleMm),
		RightNozzleMm:              db.NumFloatPtr(src.RightNozzleMm),
		FlowPct:                    db.NumFloatPtr(src.FlowPct),
		QualityMm:                  db.NumFloatPtr(src.QualityMm),
		MachineFamily:              src.MachineFamily,
		// A fragment is the same physical product, just fewer units - copied
		// as-is, same convention as FilamentGramsRequired above (not
		// re-scaled to the fragment's smaller quantity).
		BboxXMm:        db.NumFloatPtr(src.BboxXMm),
		BboxYMm:        db.NumFloatPtr(src.BboxYMm),
		BboxZMm:        db.NumFloatPtr(src.BboxZMm),
		SupportWeightG: db.NumFloatPtr(src.SupportWeightG),
		PurgeWeightG:   db.NumFloatPtr(src.PurgeWeightG),
		ColourCount:    src.ColourCount,
	}
}

// resolveOptionalFile validates that an optional file id refers to an existing
// file asset, returning the parsed id (or nil when absent).
func (s *Server) resolveOptionalFile(c *gin.Context, raw *string) (*uuid.UUID, bool) {
	if raw == nil || *raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(*raw)
	if err != nil {
		detail(c, http.StatusUnprocessableEntity, "The photo_file_id is not a valid identifier.")
		return nil, false
	}
	if _, err := s.store.Q.GetFileAsset(c.Request.Context(), id); err != nil {
		dbError(c, err, "That file does not exist.", "Could not load the file.")
		return nil, false
	}
	return &id, true
}
