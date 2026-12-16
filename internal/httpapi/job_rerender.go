package httpapi

// Rebuilding one job's model, from the job page.
//
// Re-rendering existed only as cmd/rerender - a binary in the container - so
// from the floor there was no way to rebuild a model at all. That was tolerable
// while the only reason to re-render was a template fix, which is a deploy-time
// event somebody with a shell was doing anyway. It stopped being tolerable when
// a job could be individually wrong: five planks printed with the first line's
// names, and the operator looking at JOB-115059-2 - reading NAVYA & KRISHNA
// against an order for APRAJITA & AJAY - had no button to press.
//
// Status is deliberately not checked. A queued job's plank has not printed, so
// a better model reaches the floor; a completed job's plank HAS printed and the
// model is instead the record a reprint is built from and the thing that job
// page shows. Both are worth correcting, and refusing the second would leave
// exactly the case this exists for unreachable.
//
// The bed's merged plate is not touched: cmd/replate owns that, and it skips
// completed beds because their plate is the record of what actually printed.

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
)

// rerenderProductionJob queues a fresh render of one job's model.
//
// Returns 202 rather than 200: OpenSCAD is 20-45 seconds of CPU and the render
// runs on the production worker, so the model is not new by the time this
// answers. The response carries the job as it stands, which is what the caller
// re-renders its page from.
func (s *Server) rerenderProductionJob(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()

	job, err := s.store.Q.GetProductionJobByID(ctx, id)
	if err != nil {
		dbError(c, err, "That production job does not exist.", "Could not load the production job.")
		return
	}
	// ?from_order=1 first re-reads the fields from the order line, for a job
	// whose line was stored wrong and has since been corrected. See
	// job_refresh_fields.go.
	if c.Query("from_order") == "1" {
		refreshed, _, err := s.refreshJobFieldsFromOrder(ctx, job)
		if errors.Is(err, errFieldsAmbiguous) {
			detail(c, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			detail(c, http.StatusInternalServerError, "Could not read this job's details from its order.")
			return
		}
		job = refreshed
	}
	// A job made from a SKU-less line before its product was in the registry
	// has no SKU to rebuild from; give it the product's stand-in first. See
	// adoptRegistrySKU. Every other job is untouched by this.
	if adopted, ok := s.adoptRegistrySKU(ctx, job); ok {
		job = adopted
	}
	// A product printing a registry .3mf has nothing to render: Rebuild gives
	// the job that file, which it never got if it was created first.
	if facts, ok := s.readyModelForSKU(ctx, deref(job.Sku)); ok {
		s.attachReadyModel(c, job, facts)
		return
	}
	// An uploaded design has no template to rebuild from, and saying so is more
	// use than queueing work that would fail with errNotPersonalisable.
	if !s.rendersProduct(ctx, deref(job.Sku), deref(job.ProductName)) {
		detail(c, http.StatusUnprocessableEntity,
			"This product's model is uploaded rather than rendered, so there is nothing to rebuild. Upload a new file instead.")
		return
	}
	// Nil on a service started without OpenSCAD - the API degrades to holding
	// personalised jobs rather than refusing to start, so the button has to
	// degrade the same way instead of returning a 500 nobody can act on.
	if s.modelEnqueuer == nil {
		detail(c, http.StatusConflict,
			"Model generation is not configured on this service.")
		return
	}
	// Before re-rendering, put the job on the part its product prints TODAY.
	// A job created before its product was set up sits on the default part,
	// and rebuilding it there re-renders the same wrong part - which is how a
	// desk plate kept coming back as "a plank needs both names".
	s.adoptCurrentPart(ctx, job)
	// And a multi-part product's single job - a combo that arrived before its
	// parts were set up - becomes its parts: this job the first one, the
	// rest created beside it. See job_split_parts.go.
	job, parts, err := s.splitIntoParts(ctx, job)
	if errors.Is(err, errCannotSplit) {
		detail(c, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not make this job's parts.")
		return
	}
	for _, p := range parts {
		if err := s.modelEnqueuer.Enqueue(ctx, p.ID); err != nil {
			detail(c, http.StatusInternalServerError, "Could not queue the render.")
			return
		}
	}
	// And lift the creation-time verdict "Tensor does not make this", so the
	// queue shows the render as in progress rather than the job as failed for
	// the half-minute OpenSCAD takes. A failed render writes its own reason.
	if judgedBeforeSetup(job) {
		_ = s.store.Q.ReopenProductionJobForRender(ctx, id)
	}
	if err := s.modelEnqueuer.Enqueue(ctx, id); err != nil {
		detail(c, http.StatusInternalServerError, "Could not queue the render.")
		return
	}
	c.JSON(http.StatusAccepted, s.singleJobDTO(ctx, job))
}
