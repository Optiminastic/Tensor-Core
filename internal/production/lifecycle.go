// Package production holds the pure rules of the print-queue lifecycle, ported
// from print-queue-be. It has no database or HTTP dependencies: it defines the
// job state machine's values, the role-gated PATCH field set, the Shopify line
// item shape, and the personalisation auto-validation. The httpapi handlers own
// the I/O and call into here for the decisions.
package production

import (
	"strings"
	"time"
)

// Primary job status: the print lifecycle. A job is created queued, moved to
// in_production, then completed - or failed (only through the dedicated /fail
// action, never a direct PATCH).
const (
	StatusQueued       = "queued"
	StatusInProduction = "in_production"
	StatusCompleted    = "completed"
	StatusFailed       = "failed"
)

// Assembly sub-status.
const (
	AssemblyPending     = "pending"
	AssemblyCompleted   = "completed"
	AssemblyNotRequired = "not_required"
)

// Finishing sub-status. The finishing station between assembly and QC -
// sanding, seam cleanup, coating. Same three values as assembly, and the same
// meaning: not_required is an explicit human decision that this part needs no
// finishing, not an absence of one.
const (
	FinishingPending     = "pending"
	FinishingCompleted   = "completed"
	FinishingNotRequired = "not_required"
)

// QC sub-status.
const (
	QcPending = "pending"
	QcPassed  = "passed"
	QcFailed  = "failed"
)

// Packaging sub-status.
const (
	PackagingPending  = "pending"
	PackagingPackaged = "packaged"
)

// Personalisation sub-status. Only validated or not_required jobs are batchable.
//
// AwaitingCustomer is the customer's own check: a public link has gone out and
// the window has not closed. It is a separate value from Pending because the
// two wait on different people and need different answers - Pending is blocked
// on somebody in the shop and sits there until they act, while
// AwaitingCustomer clears itself when the window expires. Collapsing them
// would mean the floor could not tell a job nobody has looked at from one the
// customer is looking at right now.
const (
	PersonalisationPending          = "pending"
	PersonalisationAwaitingCustomer = "awaiting_customer"
	PersonalisationValidated        = "validated"
	PersonalisationNotRequired      = "not_required"
)

// PersonalisationBatchable reports whether a job's personalisation lets it be
// planned onto a bed.
//
// THE RULE IS AN ALLOW-LIST, and this function exists so it stays one. The SQL
// says `personalisation_status IN ('validated','not_required')` in five
// places, so a new value is excluded from batching automatically; the Go side
// was written as `== PersonalisationPending` in four places, which is the same
// rule inverted and silently admits anything new. Those now call this.
func PersonalisationBatchable(status string) bool {
	return status == PersonalisationValidated || status == PersonalisationNotRequired
}

// Failure stages and reasons recorded by /fail (and later QC failures).
const (
	FailureStagePrint = "print"
	FailureStageQc    = "qc"
)

// Batch status: pending_approval (auto-created) -> open (approved) -> in_progress
// -> completed. A PATCH may set open/in_progress/completed but not pending_approval.
const (
	BatchPendingApproval = "pending_approval"
	BatchOpen            = "open"
	BatchInProgress      = "in_progress"
	BatchCompleted       = "completed"
)

// Operational machine status. Only online machines are batch-eligible.
// These belong to machine_profiles - the printer model and its slicing config.
const (
	MachineOnline      = "online"
	MachineBusy        = "busy"
	MachineOffline     = "offline"
	MachineMaintenance = "maintenance"
)

// Live state of a physical unit in the fleet (table: machines). A different
// axis from the four above and a different table: a profile can be "online"
// (eligible for batching) while every physical unit running it is "running"
// (busy with a plate right now). Matches the machines.status CHECK.
const (
	FleetMachineIdle    = "idle"
	FleetMachineRunning = "running"
	// FleetMachineOff covers both powered-down and unreachable - the fleet
	// table records what the shop floor can see, not why.
	FleetMachineOff = "off"
	// FleetMachineError is a printer the host can reach but that is reporting a
	// fault serious enough to need a person - a jam, a filament runout, a
	// hardware error.
	//
	// Distinct from "off" on purpose: an off printer is a scheduling fact, and
	// an errored one is a request for attention. Collapsing them would let a
	// machine sit broken behind a grey pill that reads like a deliberate
	// shutdown.
	FleetMachineError = "error"
)

// ValidFleetMachineState reports whether s is a fleet machine's live state.
func ValidFleetMachineState(s string) bool { return fleetMachineStates[s] }

var fleetMachineStates = set(FleetMachineIdle, FleetMachineRunning, FleetMachineOff)

// Issue reasons (production_jobs.issue_reason): the Validation stage's fixed
// taxonomy. A job with any of these set is excluded from batching until fixed,
// but is never dropped - it stays visible with a reason. This is a separate
// axis from `status` (the print lifecycle) and `personalisation_status`; the
// three job-list display states (issue / pending / ready-for-batching) are
// derived by the API layer, not stored as a third status column.
const (
	IssueSKUMissing         = "sku_missing"
	IssueNoApprovedDesign   = "no_approved_design"
	IssueSTLMissing         = "stl_missing"
	IssueColourMissing      = "colour_missing"
	IssueMaterialMissing    = "material_missing"
	IssueProfileMissing     = "profile_missing"
	IssueFilamentOutOfStock = "filament_out_of_stock"
	// IssueDesignFileStale means the customer changed this item after its
	// design file was made, so the file on it describes the old order.
	//
	// Only ever set on a job that HAS a file - a job without one is already
	// saying so through stl_missing or no_approved_design, and three words for
	// "there is no model" is two too many. Cleared by the upload that replaces
	// the file, the same way those three are.
	IssueDesignFileStale = "design_file_stale"
)

var batchStatusTargets = set(BatchOpen, BatchInProgress, BatchCompleted)
var machineStatuses = set(MachineOnline, MachineBusy, MachineOffline, MachineMaintenance)

// TargetBedUtilisationPercent (planner.go) is the same "batch is full" cutoff
// reused here for manually adding a job to an existing Draft batch - see
// CompatibilityKey's doc comment for the narrower compatibility definition
// this pairs with.

// CompatibilityKey is a job's physical/slicing-profile signature - the "same
// machine configuration" check used when manually adding a job to an
// existing batch. Deliberately a narrower subset of planner.go's groupKey
// (which also folds in supportUsed/infillBucket/priorityTier for batching
// efficiency): those three are packing/scheduling heuristics, not machine
// configuration, so a job is offered as compatible here even if it differs
// on them. A plain comparable struct - build one from a job's already-loaded
// fields and compare with ==.
type CompatibilityKey struct {
	// Colour, and nothing else.
	//
	// NormalisedColourKey of the job's colour set, so "SKY BLUE" and "BLUE"
	// are one key and a RED plank is still refused onto a BLUE bed. A plate is
	// one filament load; that is the rule, and it is the only one left here.
	//
	// Material, MachineFamily, NozzleLeft, NozzleRight, QualityMM and
	// SlicingKey have all been removed, in that order of discovery, for one
	// reason: each made something OTHER than the colour decide what may share
	// a bed, and each of them split work the shop considers one job. The SKU
	// sent two gold Dual Name Planks to separate beds that both stalled under
	// the three-unit floor. The machine family is the design's printer
	// profile, which BedFamilyForUnits overrides from the unit count anyway.
	//
	// None of the constraints is gone. They are enforced where the plate is
	// actually made, and each resolves a mixed bed by units rather than
	// refusing it or silently picking - see mappedPipelineFor,
	// batchMachineFamily and batchMaterialFromRows. Enforcing them HERE meant
	// refusing a bed before anyone could see it; enforcing them there means
	// one plate is sliced one way and the log says which.
	Colour string
	// Family is the product family, from ProductFamily, added after the
	// removals above and not one of them: those each split ONE product against
	// itself, while this keeps two different products off one plate. A bed
	// carrying planks carries only planks. Empty does not force its own
	// bucket - unset means unknown, not different.
	Family string
}

// ValidBatchStatusTarget reports whether s is a PATCH-settable batch status.
func ValidBatchStatusTarget(s string) bool { return batchStatusTargets[s] }

// ValidMachineStatus validates an operational machine status.
func ValidMachineStatus(s string) bool { return machineStatuses[s] }

// statusPatchTargets is the set of primary statuses a PATCH may set. "failed" is
// deliberately absent: a job can only fail through /fail, which records the
// reason and queues a reprint.
var statusPatchTargets = set(StatusQueued, StatusInProduction, StatusCompleted)

var assemblyStatuses = set(AssemblyPending, AssemblyCompleted, AssemblyNotRequired)
var finishingStatuses = set(FinishingPending, FinishingCompleted, FinishingNotRequired)
var qcStatuses = set(QcPending, QcPassed, QcFailed)
var packagingStatuses = set(PackagingPending, PackagingPackaged)

// issueReasons is the Validation-stage taxonomy above, as a set. It exists so a
// supervisor can PATCH the flag - most often clear it once the underlying
// problem is fixed. Until this, issue_reason was write-once at creation and
// absent from the PATCH allow-list, so a job flagged stl_missing stayed
// excluded from batching forever even after its STL was uploaded.
var issueReasons = set(
	IssueSKUMissing, IssueNoApprovedDesign, IssueSTLMissing, IssueColourMissing,
	IssueMaterialMissing, IssueProfileMissing, IssueFilamentOutOfStock,
	// PATCH-settable so a lead can overrule it - "that rename does not touch
	// the geometry" is a judgement only a person can make - and set it by hand
	// for the other half of the same thought, "this file is wrong, redo it".
	IssueDesignFileStale,
)

var failureStages = set(FailureStagePrint, FailureStageQc)
var failureReasons = set(
	"bed_adhesion", "warping", "layer_shift", "filament_issue", "colour_issue",
	"support_failure", "power_issue", "machine_error", "wrong_personalisation",
	"design_issue", "operator_error", "other",
)

// ValidStatusTarget reports whether s is a PATCH-settable primary status.
func ValidStatusTarget(s string) bool { return statusPatchTargets[s] }

// ValidAssemblyStatus / ValidFinishingStatus / ValidQcStatus /
// ValidPackagingStatus validate a PATCH sub-status value.
func ValidAssemblyStatus(s string) bool  { return assemblyStatuses[s] }
func ValidFinishingStatus(s string) bool { return finishingStatuses[s] }
func ValidQcStatus(s string) bool        { return qcStatuses[s] }
func ValidPackagingStatus(s string) bool { return packagingStatuses[s] }

// ScaleForQuantity rescales a per-run weight when only part of a run is being
// reprinted: a job of 5 that reserved 250 g reprints 1 unit at 50 g. Returns
// nil for a nil input (the field is genuinely unknown), and leaves the value
// untouched when either quantity is non-positive or the quantities match, so
// the common full-quantity case is exact rather than round-tripped through
// floating point.
func ScaleForQuantity(v *float64, from, to int32) *float64 {
	if v == nil || from <= 0 || to <= 0 || from == to {
		return v
	}
	scaled := *v * float64(to) / float64(from)
	return &scaled
}

// ValidIssueReason validates a PATCH-settable issue reason, mirroring
// ValidFailureReason. Clearing is expressed as JSON null by the caller, not as
// an empty string here - an empty reason is not a valid one.
func ValidIssueReason(s string) bool { return issueReasons[s] }

// ValidFailureStage / ValidFailureReason validate a /fail request.
func ValidFailureStage(s string) bool  { return failureStages[s] }
func ValidFailureReason(s string) bool { return failureReasons[s] }

// Role names as they appear in the JWT `roles` claim. Kept as strings so this
// package stays free of the auth package.
const (
	roleAdmin       = "ADMIN"
	roleProjectLead = "PROJECT_LEAD"
	roleOperator    = "OPERATOR"
	rolePackagingQc = "PACKAGING_QC"
)

// allPatchFields is what a lead/admin may change on a job. An operator may only
// move the primary status; the QC/packaging role uses the dedicated endpoints
// and gets no PATCH fields at all.
var allPatchFields = set(
	"status", "assembly_status", "finishing_status", "qc_status", "packaging_status",
	"batch_id", "priority", "held", "issue_reason",
)

var patchFieldsByRole = map[string]map[string]bool{
	roleAdmin:       allPatchFields,
	roleProjectLead: allPatchFields,
	roleOperator:    set("status"),
	rolePackagingQc: {},
}

// AllowedPatchFields returns the union of PATCH-able job fields across the
// caller's roles. A field absent from the result must be rejected with 403.
func AllowedPatchFields(roles []string) map[string]bool {
	out := map[string]bool{}
	for _, r := range roles {
		for f := range patchFieldsByRole[r] {
			out[f] = true
		}
	}
	return out
}

// LineItem is one element of an order's line_items jsonb: the per-line snapshot a
// production job is built from. Optional fields are pointers so "absent" is
// distinguishable from an empty value.
type LineItem struct {
	ProductID                    string     `json:"product_id"`
	SKU                          *string    `json:"sku"`
	ProductName                  string     `json:"product_name"`
	Category                     *string    `json:"category"`
	Quantity                     int        `json:"quantity"`
	Unit                         string     `json:"unit"`
	Material                     *string    `json:"material"`
	Colour                       *string    `json:"colour"`
	NozzleProfile                *string    `json:"nozzle_profile"`
	FilamentGrams                *float64   `json:"filament_grams"`
	ImageURL                     *string    `json:"image_url"`
	ModelFileURL                 *string    `json:"model_file_url"`
	EstimatedPrintTimeMinutes    *int       `json:"estimated_print_time_minutes"`
	DueDate                      *time.Time `json:"due_date"`
	Priority                     int        `json:"priority"`
	PersonalisationRequired      bool       `json:"personalisation_required"`
	PersonalisationName          *string    `json:"personalisation_name"`
	PersonalisationFont          *string    `json:"personalisation_font"`
	PersonalisationColour        *string    `json:"personalisation_colour"`
	PersonalisationVariant       *string    `json:"personalisation_variant"`
	PersonalisationPhotoRequired bool       `json:"personalisation_photo_required"`
	PersonalisationPhotoURL      *string    `json:"personalisation_photo_url"`
	CustomerApprovalRequired     bool       `json:"customer_approval_required"`
	CustomerApprovalReceived     bool       `json:"customer_approval_received"`
	// VariantTitle is the option string Shopify shows under the product name,
	// e.g. "BABY PINK / NO LIGHT". Empty on a product with no variants.
	//
	// Kept separate from ProductName rather than concatenated: the operator
	// reads the variant to know which colour to load, and burying it inside the
	// product name would make it unfindable.
	VariantTitle *string `json:"variant_title,omitempty"`
	// UnitPrice is what the line cost before any discount - the struck-through
	// figure on Shopify's page - DiscountedUnitPrice what was actually charged
	// per unit, and LineTotal the row's total. Strings, in the store's own
	// decimal form: these are displayed, never summed, and parsing them to
	// floats only invites a rounding difference against Shopify's own page.
	UnitPrice           *string `json:"unit_price,omitempty"`
	DiscountedUnitPrice *string `json:"discounted_unit_price,omitempty"`
	LineTotal           *string `json:"line_total,omitempty"`
	// Properties is every custom attribute Shopify sent for this line, kept
	// verbatim and in order.
	//
	// The typed fields above are a mapping, and a mapping only knows the keys
	// it was told about. A real store names them however its personaliser
	// happens to - "STEP 4-First Name-:", "_gpo_addon_price" - and anything
	// unrecognised used to be read from Shopify and then silently dropped,
	// which is the worst outcome: the operator sees a blank where the customer
	// typed their child's name, and nothing anywhere says it was discarded.
	//
	// So everything is kept. The typed fields stay the machine-readable path;
	// this is the record of what was actually sent.
	Properties []LineProp `json:"properties,omitempty"`

	// Bundle names the Shopify bundle this line was sold in - "Soulmate
	// COMBO" for its plank, rose and keychain lines - and is empty for a line
	// sold on its own. A bundle line's job is named for the item it prints
	// (JOB-116755-ROSE) rather than numbered -2, -3.
	Bundle string `json:"bundle,omitempty"`

	// Container marks a line that is sold and priced but not printed: a pack
	// whose contents arrive as their own lines (the Christmas Cake Toppers
	// pack and its Globo add-on toppers). It stays on the order as the record
	// of what was bought and typed; it makes no job.
	Container bool `json:"container,omitempty"`
}

// LineProp is one Shopify line-item custom attribute, verbatim.
//
// A slice rather than a map: Shopify sends these in a deliberate order (the
// "STEP 3 / STEP 4 / STEP 5" sequence a customer filled in), and a map would
// throw that away along with any duplicate keys.
type LineProp struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Hidden reports whether a property is Shopify plumbing rather than something
// a person entered.
//
// Shopify's convention is a leading underscore for attributes hidden from the
// storefront - "_has_gpo", "_gpo_product_group". They are worth storing, since
// they explain how an order was built, but showing them beside a customer's
// name treats bookkeeping as if it were the order.
func (p LineProp) Hidden() bool { return strings.HasPrefix(p.Name, "_") }

// Confirms is the set of personalisation confirmation booleans. A job is
// validated only when every one is true (matching the source's six check fields).
type Confirms struct {
	Name     bool
	Photo    bool
	Font     bool
	Colour   bool
	Variant  bool
	Approval bool
}

// AllTrue reports whether every confirmation is satisfied.
func (c Confirms) AllTrue() bool {
	return c.Name && c.Photo && c.Font && c.Colour && c.Variant && c.Approval
}

// StatusFor maps a set of confirmations to the personalisation status.
func StatusFor(c Confirms) string {
	if c.AllTrue() {
		return PersonalisationValidated
	}
	return PersonalisationPending
}

// AutoValidatePersonalisation derives the initial personalisation status and
// confirmations for a line item at job-creation time. A line with no
// personalisation is not_required; otherwise each value field is confirmed when
// present, the photo when not required or supplied, and approval when not
// required or already received. All-true means validated, else pending.
func AutoValidatePersonalisation(li LineItem) (string, Confirms) {
	if !li.PersonalisationRequired {
		return PersonalisationNotRequired, Confirms{}
	}
	c := Confirms{
		Name:     nonEmpty(li.PersonalisationName),
		Font:     nonEmpty(li.PersonalisationFont),
		Colour:   nonEmpty(li.PersonalisationColour),
		Variant:  nonEmpty(li.PersonalisationVariant),
		Photo:    !li.PersonalisationPhotoRequired || nonEmpty(li.PersonalisationPhotoURL),
		Approval: !li.CustomerApprovalRequired || li.CustomerApprovalReceived,
	}
	return StatusFor(c), c
}

// PersonalisationLog explains what's still pending for a personalisation-
// required job, one line per unmet confirmation - the order/job detail
// pages render this as the "what's ready / what's pending and why" log. Nil
// when personalisation isn't required for this job at all.
func PersonalisationLog(c Confirms, required bool) []string {
	if !required {
		return nil
	}
	var out []string
	if !c.Name {
		out = append(out, "Name not confirmed")
	}
	if !c.Font {
		out = append(out, "Font not confirmed")
	}
	if !c.Colour {
		out = append(out, "Colour not confirmed")
	}
	if !c.Variant {
		out = append(out, "Variant not confirmed")
	}
	if !c.Photo {
		out = append(out, "Photo not uploaded")
	}
	if !c.Approval {
		out = append(out, "Customer approval not received")
	}
	return out
}

// Pipeline stage: a coarse, computed-on-read display/filter label derived
// from the 5 stored status columns plus held/issue_reason/batch state -
// never stored (see PipelineStage). Ten values, not the "NEW..COMPLETED"
// eleven originally proposed: COMPLETED is dropped since dispatch_orders
// only tracks pending->dispatched with nothing further, so it and DISPATCHED
// would be the same condition. FAILED is added - a job whose print or QC
// failed needs a real bucket rather than silently misrepresenting it.
const (
	StageNew        = "NEW"
	StageValidating = "VALIDATING"
	// StageAwaitingCustomer is its own bucket rather than part of NEW: the
	// floor can do nothing about these and should not be asked to, and a
	// window that is open right now is worth seeing separately from a job
	// that has been sitting unlooked-at.
	StageAwaitingCustomer = "AWAITING_CUSTOMER"
	StageReady            = "READY"
	StageWaitingBatch     = "WAITING_BATCH"
	StageReserved         = "RESERVED"
	StageBatched          = "BATCHED"
	StagePrinting         = "PRINTING"
	StageQC               = "QC"
	StagePacked           = "PACKED"
	StageDispatched       = "DISPATCHED"
	StageFailed           = "FAILED"
)

// PipelineStageInput is everything PipelineStage needs about one job and
// (when batched) its batch - resolved by the caller (httpapi), since this
// package stays DB-free by design.
type PipelineStageInput struct {
	Status, AssemblyStatus, FinishingStatus, QcStatus, PackagingStatus, PersonalisationStatus string
	Held                                                                                      bool
	IssueReason                                                                               *string
	// BatchStatus is nil when the job is unbatched, else one of
	// BatchPendingApproval/BatchOpen/BatchInProgress/BatchCompleted.
	BatchStatus *string
	// Dispatched is true when the job's order has a dispatched (not merely
	// created) dispatch_orders row - best-effort, resolved by the caller.
	Dispatched bool
}

// PipelineStage derives a single display/filter label for a job's position
// in the pipeline, first-match-wins:
//
//  1. Failed: status == failed (the print itself failed - a separate
//     reprint job, not this row, continues the pipeline) or
//     qc_status == failed (same: a reprint was already queued).
//  2. Batched (BatchStatus != nil and not yet completed): pending_approval
//     -> RESERVED (a bed slot is tentatively held, not yet approved),
//     open -> BATCHED (approved, filament reserved, queued),
//     in_progress -> PRINTING. A completed batch falls through to the
//     post-print rules below, as if unbatched - by the time a batch reaches
//     'completed', Phase A guarantees every one of its jobs' own status is
//     already 'completed' too.
//  3. status == completed - NOTE this means the print finished, not that
//     the whole job is done; assembly/QC/packaging/dispatch all happen
//     after this value, gated on the sub-status fields below:
//     qc_status != passed, or packaging_status != packaged -> QC
//     (packaging isn't a distinct bucket in this 10-value list - a job
//     that passed QC but isn't packaged yet still reads as QC);
//     packaging_status == packaged -> PACKED, or DISPATCHED if the order
//     has actually shipped.
//  4. Unbatched, not yet printed: issue_reason set -> VALIDATING (blocked
//     on a design/SKU/file problem), personalisation_status == pending ->
//     NEW (blocked on a human), held -> READY (cleared, but paused),
//     otherwise -> WAITING_BATCH (eligible, just hasn't been picked up
//     yet).
func PipelineStage(in PipelineStageInput) string {
	if in.Status == StatusFailed || in.QcStatus == QcFailed {
		return StageFailed
	}
	if in.BatchStatus != nil && *in.BatchStatus != BatchCompleted {
		switch *in.BatchStatus {
		case BatchPendingApproval:
			return StageReserved
		case BatchOpen:
			return StageBatched
		case BatchInProgress:
			return StagePrinting
		}
	}
	if in.Status == StatusCompleted {
		if in.QcStatus != QcPassed || in.PackagingStatus != PackagingPackaged {
			return StageQC
		}
		if in.Dispatched {
			return StageDispatched
		}
		return StagePacked
	}
	if in.IssueReason != nil {
		return StageValidating
	}
	if in.PersonalisationStatus == PersonalisationAwaitingCustomer {
		return StageAwaitingCustomer
	}
	if in.PersonalisationStatus == PersonalisationPending {
		return StageNew
	}
	if in.Held {
		return StageReady
	}
	return StageWaitingBatch
}

// Job and batch numbers are minted by a Postgres sequence, not here - see
// NextJobNumber / NextBatchNumber in internal/db/queries and migration 0033.
// They used to be 5 random digits generated in this package, which made this a
// pure function pretending to a uniqueness guarantee it structurally could not
// provide: a 100k space, no unique index, and a collision probability that grew
// with the table. Uniqueness belongs where it can actually be enforced.

func nonEmpty(s *string) bool { return s != nil && strings.TrimSpace(*s) != "" }

func set(vals ...string) map[string]bool {
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}
