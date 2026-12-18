package httpapi

import (
	"context"
	"github.com/Optiminastic/tensor-core/internal/assistant"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/integrations/bambubuddy"
	"github.com/Optiminastic/tensor-core/internal/integrations/sarvam"
	"github.com/Optiminastic/tensor-core/internal/integrations/shopify"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/production"
	"github.com/Optiminastic/tensor-core/internal/secretbox"
	"github.com/Optiminastic/tensor-core/internal/slicing"
	"github.com/Optiminastic/tensor-core/internal/storage"
)

// Server holds the HTTP layer's dependencies and builds the router.
type Server struct {
	cfg config.Settings
	// assistantModel answers the Tensor Assistant. Nil without
	// ANTHROPIC_API_KEY; the chat then says it is not set up yet.
	assistantModel assistant.Model
	// assistantModelID is the model the assistant asks for.
	assistantModelID string

	store   *db.Store
	guards  *auth.Guards
	logger  *slog.Logger
	shopify *shopify.Client
	// secrets seals Shopify access tokens at rest. Nil when TOKEN_ENCRYPTION_KEY is
	// unset; the Shopify integration routes then fail closed (503).
	secrets *secretbox.Box

	// Design pipeline dependencies. Nil until EnablePipeline is called; the
	// design routes fail closed (503) when they are absent.
	storage  *storage.Client
	enqueuer *slicing.Enqueuer

	// Production pipeline dependencies. Nil until EnableProductionQueue is
	// called; webhook order import then just saves data without scheduling job
	// creation (Stage 2 never fires), matching how the design pipeline degrades.
	jobEnqueuer   *production.JobCreationEnqueuer
	batchEnqueuer *production.BatchPlanEnqueuer

	// personalisationEnqueuer schedules the customer's own check once a job's
	// model has been built. Nil until EnablePersonalisationCheck is called, in
	// which case models render exactly as they always did and nobody is asked
	// - the correct behaviour for a deployment that has not turned this on.
	personalisationEnqueuer *production.PersonalisationLinkEnqueuer

	// orderSyncEnqueuer schedules Shopify order pulls. Nil until
	// EnableOrderSync is called, in which case the sync endpoint says so rather
	// than running the pull on the request - see order_sync_worker.go for why
	// that mattered.
	orderSyncEnqueuer OrderSyncEnqueuer

	// dispatchEnqueuer walks freshly locked beds to a printer without waiting
	// for the periodic tick, which only fires on whichever process holds River
	// leadership. Nil until EnableBatchDispatchQueue is called.
	dispatchEnqueuer *production.DispatchEnqueuer

	// pinEnqueuer schedules the follow-up that ties a sent plate to the printer
	// an operator chose, once BambuBuddy has finished slicing it. Nil until
	// EnableQueuePinQueue is called, in which case a plate is queued but left
	// for BambuBuddy to place - the send still works, the choice is just not
	// honoured, and the response says so.
	pinEnqueuer *production.QueuePinEnqueuer
	// productBuilds schedules Product Creation's background builds (the
	// sized moon lamp), which the production worker renders.
	productBuilds *production.ProductBuildEnqueuer

	// sliceQueueEnqueuer schedules the job that waits for a slice to finish and
	// then queues the result on the printer an operator chose. Nil until
	// EnableSliceQueue is called, in which case a send reports that it could not
	// schedule the queueing rather than claiming success.
	sliceQueueEnqueuer *production.QueueSlicedPlateEnqueuer

	// lastEventRefresh debounces the fleet refresh a pushed BambuBuddy event
	// triggers, so a burst of events does not become a burst of full fleet
	// reads. See refreshFleetAfterEvent.
	eventRefreshMu   sync.Mutex
	lastEventRefresh time.Time

	// lastPlannedPool is the signature of the job pool the last completed
	// batch plan ran over, so an unchanged pool can be skipped. See
	// AutoCreateBatches. Guarded by its mutex because the periodic tick and an
	// event trigger can both reach the planner.
	// bambu is the client for the local BambuBuddy service that holds the MQTT
	// connection to each physical printer. Always non-nil; Configured() reports
	// whether it has anywhere to call, so an install with no printers simply
	// never syncs rather than erroring every cycle.
	bambu *bambubuddy.Client
	// sarvam places outbound voice calls. Nil when unconfigured, which is every
	// deployment that has not been given a Voice Agents key.
	sarvam *sarvam.Client
	// shipmentCache holds one brand's whole delivery picture for a couple of
	// minutes. Not an optimisation: without it the Deliveries page re-tracked
	// 703 parcels on every load and every filter chip, and Delhivery answered
	// 429. See shipment_cache.go.
	shipmentCache *shipmentCache
	// sources caches the outside reads the paged tables cut themselves,
	// for clicks within a table only - see source_cache.go.
	sources sourceCaches
	// renderer turns an order's personalisation text into a printable model.
	// Nil when OpenSCAD is not installed, in which case a personalised job
	// stays held with its reason rather than the service failing to start -
	// the same way the design pipeline degrades without object storage.
	renderer *personalise.Renderer
	// modelEnqueuer schedules those renders. Nil until EnableModelGeneration
	// is called; job creation then leaves personalised jobs at
	// issue_reason = 'stl_missing' for an operator to resolve by hand.
	modelEnqueuer *production.ModelGenEnqueuer
	// bambuCache collapses the BambuBuddy reads that the live-status poll would
	// otherwise multiply by the number of open tabs. Constructed here rather
	// than opted into per-process (as permission freshness is) because there is
	// no process for which caching these two reads is wrong.
	bambuCache *bambuCache
	// colourNames caches BambuBuddy's shipped catalogue of manufacturers'
	// colour names, which is what turns a bare AMS hex into "Latte Brown".
	// Separate from bambuCache because it is a reference table on an hourly
	// TTL, not live machine state on a five-second one.
	colourNames *colourCatalogue

	planMu          sync.Mutex
	lastPlannedPool string

	// whatsappQueue schedules the bot's replies to an inbound message. Nil
	// until EnableWhatsAppQueue is called; the webhook then still stores
	// messages for the inbox but nothing answers them.
	whatsappQueue *production.WhatsAppEnqueuer
}

// EnableWhatsAppQueue wires the WhatsApp bot's job queue.
func (s *Server) EnableWhatsAppQueue(e *production.WhatsAppEnqueuer) { s.whatsappQueue = e }

// NewServer wires the HTTP layer. logger may be nil, in which case the request
// middleware falls back to slog's default. The Shopify client is built once here
// and shared across publishes so connections are reused.
func NewServer(cfg config.Settings, store *db.Store, guards *auth.Guards, logger *slog.Logger) *Server {
	// A nil box is fine: the Shopify routes check shopifyReady and 503 without it.
	box, _ := secretbox.New(cfg.TokenEncryptionKey)
	assistantModel, assistantModelID := assistant.NewModel(assistant.Connection{
		AnthropicKey: cfg.AnthropicAPIKey, OpenRouterKey: cfg.OpenRouterAPIKey, Model: cfg.AssistantModel,
	})
	return &Server{
		assistantModel:   assistantModel,
		assistantModelID: assistantModelID,
		cfg:              cfg,
		store:            store,
		guards:           guards,
		logger:           logger,
		shopify:          shopify.New(cfg.ShopifyAPIVersion, cfg.ShopifyTimeout).WithBaseURL(cfg.ShopifyBaseURL),
		secrets:          box,
		bambu: bambubuddy.NewWithTimeout(cfg.BambuBuddyURL, cfg.BambuBuddyAPIKey,
			time.Duration(cfg.BambuBuddyTimeoutSeconds)*time.Second),
		bambuCache: newBambuCache(
			cfg.BambuPrinterIndexTTL, cfg.BambuStatusTTL, cfg.BambuErrorTTL,
		),
		colourNames: newColourCatalogue(time.Hour),
		sarvam: sarvam.New(sarvam.Config{
			BaseURL:          cfg.SarvamBaseURL,
			APIKey:           cfg.SarvamAPIKey,
			OrgID:            cfg.SarvamOrgID,
			WorkspaceID:      cfg.SarvamWorkspaceID,
			AgentID:          cfg.SarvamAgentID,
			AgentVersion:     cfg.SarvamAgentVersion,
			ConnectionID:     cfg.SarvamConnectionID,
			AgentPhoneNumber: cfg.SarvamAgentPhoneNumber,
		}),
		shipmentCache: newShipmentCache(shipmentCacheTTL, shipmentErrorTTL),
		sources:       newSourceCaches(sourceCacheTTL),
	}
}

// BambuConfigured reports whether this deployment has a BambuBuddy to talk to.
//
// Exported for the fleet-sync worker, which lives in this package but must not
// reach into s.bambu directly - and which treats "not configured" as a reason
// to do nothing rather than a failure.
func (s *Server) BambuConfigured() bool { return s.bambu.Configured() }

// EnablePipeline attaches the object store and River slice enqueuer so the design
// routes can accept uploads and enqueue slices transactionally.
func (s *Server) EnablePipeline(objects *storage.Client, enqueuer *slicing.Enqueuer) {
	s.storage = objects
	s.enqueuer = enqueuer
}

// EnableProductionQueue attaches the River job-creation and batch-plan
// enqueuers so order webhooks can transactionally schedule Stage 2 (and, once
// jobs land, a debounced Stage 5 replan). Both wrap the same insert-only River
// client EnablePipeline's enqueuer uses - one client enqueues any Kind.
func (s *Server) EnableProductionQueue(jobs *production.JobCreationEnqueuer, batches *production.BatchPlanEnqueuer) {
	s.jobEnqueuer = jobs
	s.batchEnqueuer = batches
}

// EnablePersonalisationCheck attaches the enqueuer that asks a customer to
// check an arriving order.
func (s *Server) EnablePersonalisationCheck(e *production.PersonalisationLinkEnqueuer) {
	s.personalisationEnqueuer = e
}

// EnableBatchDispatchQueue attaches the dispatch enqueuer, so creating a full
// bed also schedules the pass that takes it to a printer.
func (s *Server) EnableBatchDispatchQueue(e *production.DispatchEnqueuer) {
	s.dispatchEnqueuer = e
}

// EnableQueuePinQueue attaches the enqueuer that pins a sent plate to the
// printer an operator picked, once it has been sliced.
func (s *Server) EnableQueuePinQueue(e *production.QueuePinEnqueuer) {
	s.pinEnqueuer = e
}

// EnableProductBuilds attaches the enqueuer for Product Creation's background
// builds.
func (s *Server) EnableProductBuilds(e *production.ProductBuildEnqueuer) {
	s.productBuilds = e
}

// EnableSliceQueue attaches the enqueuer that queues a plate once BambuBuddy
// has finished slicing it for the chosen printer.
func (s *Server) EnableSliceQueue(e *production.QueueSlicedPlateEnqueuer) {
	s.sliceQueueEnqueuer = e
}

// EnableModelGeneration turns on rendering personalised models from an order's
// own text. Without it, a Dual Name Plank job is created and held as
// 'stl_missing' - visible and fixable by hand, rather than silently absent.
func (s *Server) EnableModelGeneration(r *personalise.Renderer, e *production.ModelGenEnqueuer) {
	// Attached here rather than at either call site so cmd/api and
	// cmd/productionworker cannot disagree about whether uploaded templates are
	// honoured - a worker rendering the embedded shape while the API reports the
	// uploaded one would be a very quiet kind of wrong.
	s.renderer = r.WithTemplateLoader(s.templateLoader()).WithFontLoader(s.fontLoader())
	s.modelEnqueuer = e
}

// Router builds the Gin engine with CORS, health, and every router mounted at
// the same prefixes as the FastAPI app.
func (s *Server) Router() *gin.Engine {
	r := gin.New()
	// Gin's default is 32 MiB, which is how much of a multipart upload it
	// keeps in the heap before spilling to disk. That was invisible while
	// every upload route was behind a login and a handful of staff used
	// them; /public/damage is open to anyone holding a link, and several
	// concurrent 25 MB videos resident at once is how a modest process dies.
	// Small enough that parts go to disk almost immediately.
	r.MaxMultipartMemory = 8 << 20
	r.Use(s.recoverPanic())
	r.Use(s.requestContext())
	r.Use(s.cors())

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "environment": s.cfg.Environment})
	})
	r.GET("/ready", s.readiness)

	s.registerPricing(r)
	s.registerConfig(r)
	s.registerAdmin(r)
	s.registerProjects(r)
	s.registerBrands(r)
	s.registerConnections(r)
	s.registerShopifyProducts(r)
	s.registerDesigns(r)
	s.registerDesignJobRoutes(r)
	s.registerFiles(r)
	s.registerOrders(r)
	s.registerProductionJobs(r)
	s.registerBatches(r)
	s.registerFilament(r)
	s.registerInventoryItems(r)
	s.registerInventoryColumns(r)
	s.registerProductCreation(r)
	s.registerPhotoConvert(r)
	s.registerRegistry(r)
	s.registerRegistryAuthoring(r)
	s.registerDesignTemplates(r)
	s.registerDesignFonts(r)
	s.registerMachineOps(r)
	s.registerFleetMachines(r)
	s.registerDispatch(r)
	s.registerAbandonedCheckouts(r)
	s.registerAssistant(r)
	s.registerVoiceCalls(r)
	s.registerCallLogs(r)
	s.registerMessageLogs(r)
	// UNAUTHENTICATED, and the only group here that is. A customer confirming
	// their own order has no account; the random token in the path is the
	// whole authority. See personalisation_public.go.
	s.registerPersonalisationPublic(r)
	// Also unauthenticated, and the only route in Tensor that accepts a file
	// from a stranger. See damage_public.go.
	s.registerDamagePublic(r)
	// Also unauthenticated, because the caller is Meta: a WhatsApp image
	// message is sent as a link Meta fetches for itself. See pay_qr_public.go.
	s.registerPayQRPublic(r)
	s.registerShipments(r)
	s.registerShipmentExceptions(r)
	s.registerAccountsReport(r)
	s.registerProductionCatchUp(r)
	s.registerProductionAdvance(r)
	s.registerStationIssues(r)
	s.registerIntegrations(r)
	s.registerJobEvents(r)
	s.registerJobIssues(r)
	s.registerShopify(r)
	s.registerBulkOrders(r)
	s.registerBambuBuddyEvents(r)
	s.registerWhatsAppWebhook(r)
	s.registerWhatsAppMedia(r)
	s.registerDamageReports(r)
	s.registerWhatsAppBotContent(r)
	s.registerWhatsAppBotNotices(r)
	s.registerInternal(r)

	return r
}

// readiness is a real readiness probe (distinct from the always-ok /health
// liveness check): it pings the database so an orchestrator only routes traffic
// once the pool can actually serve queries. It returns 503 with the standard
// {"detail"} shape when the database is unreachable.
func (s *Server) readiness(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Pool.Ping(ctx); err != nil {
		obs.FromContext(c.Request.Context()).Error("readiness: database unreachable", "error", err)
		detail(c, http.StatusServiceUnavailable, "The service is not ready.")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

// cors mirrors the FastAPI CORSMiddleware: the configured origins, credentials
// allowed, all methods and headers.
func (s *Server) cors() gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(s.cfg.CORSOrigins))
	for _, o := range s.cfg.CORSOrigins {
		allowed[o] = struct{}{}
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if _, ok := allowed[origin]; ok {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "*")
			c.Header("Access-Control-Allow-Headers", "*")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// EnableSliceEnqueuer attaches the slice-job enqueuer on its own, for a
// process that builds its River client after EnablePipeline has already run.
//
// cmd/productionworker is exactly that case: it needs object storage wired
// early (EnablePipeline) but cannot pass an enqueuer until its client exists,
// and it is the process that creates batches - so without this the plate-slice
// job is never queued and every batch keeps its estimated time.
func (s *Server) EnableSliceEnqueuer(enqueuer *slicing.Enqueuer) {
	s.enqueuer = enqueuer
}
