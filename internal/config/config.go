// Package config loads the backend's settings from the environment, mirroring
// app/core/config.py. Defaults match the Python Settings so behaviour is
// identical when a variable is unset.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// s3DevSecret is the built-in development object-storage secret. Running with
// it in production is a misconfiguration, so Validate rejects it there.
const s3DevSecret = "tensor_local_dev"

// Settings holds every environment-driven value the backend needs.
type Settings struct {
	Environment       string
	Port              string
	LogLevel          string
	DatabaseURL       string
	AuthJWKSURL       string
	AuthIssuer        string
	AuthAudience      string
	InternalAPISecret string
	JWKSCacheSeconds  int
	CORSOrigins       []string

	// PermissionFreshnessTTL bounds how long a revoked/changed permission can
	// linger in an already-minted token before the guard layer rejects it. Zero
	// disables the per-request freshness check (tokens then remain valid until
	// they expire, the previous behaviour).
	PermissionFreshnessTTL time.Duration

	// HTTP server timeouts. ReadTimeout is deliberately omitted: the design
	// upload path streams large multipart bodies and a short read timeout would
	// truncate it. Query latency is bounded by the DB statement timeout instead.
	HTTPReadHeaderTimeout time.Duration
	HTTPWriteTimeout      time.Duration
	HTTPIdleTimeout       time.Duration
	ShutdownTimeout       time.Duration

	// Connection pool tuning and a per-statement timeout applied to every query
	// on the pool. Zero values fall back to pgx defaults / no statement timeout.
	DBMaxConns         int32
	DBMinConns         int32
	DBMaxConnLifetime  time.Duration
	DBMaxConnIdleTime  time.Duration
	DBHealthCheck      time.Duration
	DBConnectTimeout   time.Duration
	DBStatementTimeout time.Duration

	// Design pipeline: object storage for STL/G-code, any S3-compatible store
	// (real AWS S3 in production, MinIO in dev - internal/storage talks the S3
	// API via minio-go, which works against both identically). S3KeyPrefix
	// namespaces every object key - required when S3Bucket is shared with other
	// apps. S3AssumeBucketExists skips the bucket-existence/creation check, for
	// when the credentials are scoped to the prefix and can't HeadBucket.
	S3Endpoint           string
	S3AccessKey          string
	S3SecretKey          string
	S3Bucket             string
	S3KeyPrefix          string
	S3Secure             bool
	S3AssumeBucketExists bool

	// Slice worker (cmd/sliceworker): the Bambu Studio install, per-slice timeout,
	// the calibratable average printer draw used to estimate energy, and how many
	// slices run at once.
	BambuRoot           string
	SliceTimeoutSeconds int
	PrinterAvgPowerKW   float64
	SliceConcurrency    int

	// FakeSlice fabricates plausible slice metrics instead of running Bambu
	// Studio (internal/slicing/fake.go) - dev-only, for testing the downstream
	// pipeline (pricing, batching, scheduling) on a machine that can't run the
	// real slicer. Never set true against a production deployment.
	FakeSlice bool

	// TensorSliceFamilies are the machine classes (H2C, A2L, P2S) whose beds
	// Tensor slices itself, with its own slicing profiles, instead of asking
	// BambuBuddy to. Empty, the default, keeps every class on BambuBuddy.
	// A class listed here needs its pipelines imported as profiles first;
	// a bed whose pipeline has no profile is refused, never sliced on BambuBuddy
	// behind the operator's back.
	TensorSliceFamilies []string

	// Production worker (cmd/productionworker): how many order's-worth of jobs
	// the Job Creation Worker builds at once.
	ProductionConcurrency int

	// Batch gate overrides (production.BatchGate, see planner.go): a batch
	// under the utilisation target is still created once any of its jobs has
	// been queued this long, or is due within this window of now - otherwise
	// it's held for more compatible volume to arrive. See also the
	// hard-coded urgent-priority override, which needs no config.
	BatchMaxWaitHours float64
	BatchDueSoonHours float64

	// Batch aging (production.BatchGate, see planner.go): rather than a hard
	// binary switch at BatchMaxWaitHours, the acceptable utilisation bar
	// relaxes linearly from the 80% target down to BatchAgingFloorPercent as
	// a partition's oldest job approaches BatchAgingWindowMinutes of age,
	// then holds flat at the floor until BatchMaxWaitHours' unconditional
	// override eventually fires regardless of utilisation.
	BatchAgingWindowMinutes float64
	BatchAgingFloorPercent  float64

	// Batch replan cadence (see batch_orchestrate.go/cmd/productionworker):
	// a replan runs periodically every BatchPlanIntervalMinutes regardless of
	// activity, on the two high-frequency per-job trigger sites only once at
	// least BatchPlanJobThreshold jobs have actually accumulated (instead of
	// once per single order/personalisation event), and unconditionally on
	// the two low-frequency, high-signal events (a batch completing, a
	// reprint being created) - all still collapsed within
	// BatchPlanDebounceSeconds of each other into one run.
	BatchPlanIntervalMinutes int
	BatchPlanJobThreshold    int
	BatchPlanDebounceSeconds int

	// BatchReplanMinImprovementPercent is how much better a new plan must be,
	// as a percentage of the current Drafts' combined score, before those
	// Drafts are dissolved and rebuilt.
	//
	// Without a floor here the planner churns: it re-plans every couple of
	// minutes, and any reshuffle scoring even 0.01 better destroys every Draft
	// and mints new ones. Batch numbers change under the operator, cached
	// preview plates are rebuilt, and the board rewrites itself for no
	// production benefit.
	//
	// The threshold applies only when the new plan batches no more work than
	// the current one. A plan that places a job nothing was placing before is
	// real progress and always applies, however small its score delta.
	BatchReplanMinImprovementPercent float64

	// BatchStrategy selects how queued jobs are grouped onto beds.
	//
	//   "colour"  - one colour per bed, at most BatchMaxUnitsPerBed products on
	//               it, oldest order first (production.GroupByColour).
	//   "planner" - the multi-strategy optimiser (production.PlanWithReasons).
	//
	// Empty means the default, which is "colour" - that is the shop's stated
	// rule today. The optimiser is kept rather than deleted: this catalogue is
	// one product on a bed it fills to 38%, so an optimiser has nothing to
	// optimise, but a mixed catalogue would want it back and it is not worth
	// re-deriving.
	//
	// The default is resolved where it is used (httpapi.batchStrategy) rather
	// than here, so this package keeps its stdlib-only imports and the value
	// cannot drift from production.StrategyColour.
	BatchStrategy string

	// BambuBuddyWebhookSecret authenticates BambuBuddy's pushed events.
	//
	// BambuBuddy holds no Better Auth token, so POST
	// /integrations/bambubuddy/events proves the caller with this instead -
	// sent as an X-Tensor-Token header or a ?token= query parameter, whichever
	// the notification provider's config allows. Empty means the endpoint is
	// off: an unauthenticated endpoint that accepts fleet state is worse than
	// one that does not exist.
	BambuBuddyWebhookSecret string

	// BatchMaxUnitsPerBed caps how many products share one bed under the colour
	// strategy. Zero uses production.MaxBedUnits, which is five.
	//
	// A policy number, not a geometric one - an H2C would hold seven. It exists
	// so a bed is a manageable unit of work, and so that the smaller classes
	// can take a bed at all.
	BatchMaxUnitsPerBed int

	// BatchMinUnitsPerBed is how empty a bed may be and still lock.
	//
	// A plate with one plank costs the same machine-hour as a plate with five,
	// so a bed under this waits for company - except one carrying a priority
	// job, which locks alone.
	BatchMinUnitsPerBed int

	// BatchAgeOutHours is how long an under-filled bed waits for company
	// before it is locked and printed short. Zero uses the built-in 24 hours.
	//
	// The floor without this is a bed that waits forever: a colourway selling
	// two a week never reaches three, and the order behind it is late for a
	// reason nobody can see on any screen.
	BatchAgeOutHours int

	// ModelGenConcurrency is how many personalised models render at once.
	// Zero uses the worker's default. Each render is a single-threaded OpenSCAD
	// process, so this is effectively "how many cores may renders use".
	ModelGenConcurrency int

	// BatchAutoDispatch lets the production worker walk batches toward a
	// printer on its own: approving a Draft (which reserves filament, stamps a
	// machine and queues the plate slice) and sending a sliced plate to
	// BambuBuddy, oldest order first.
	//
	// On means an order placed overnight can be printing before anyone arrives,
	// which is the point. It also means filament is committed with no human in
	// the loop, so it stays a switch rather than a hard-coded behaviour.
	//
	// It defaults to ON, which it did not used to. The Queue button was the
	// other way a bed reached a printer, and with the button gone this flag is
	// the ONLY one: a floor with BATCH_AUTO_DISPATCH unset would plan beds,
	// lock them and never print a single one, with nothing on screen saying
	// why. Opting out is still a line in the environment; opting in no longer
	// is, because forgetting it now costs the whole pipeline.
	BatchAutoDispatch bool

	// BatchAutoDispatchMax caps how many batches one pass advances. Zero uses
	// httpapi's default. Each approval starts a plate slice and each send is a
	// multi-megabyte upload, so a backlog should drain over several passes
	// rather than arrive as one stampede.
	BatchAutoDispatchMax int

	// BatchAutoComplete lets a bed close itself when BambuBuddy reports its
	// print finished, releasing its planks to Assembly with nobody pressing
	// anything.
	//
	// A switch rather than a hard-coded behaviour because it decides whether
	// finished goods enter the shop unattended: beds are correlated to prints by
	// plate name, and if BambuBuddy ever archived an aborted plate as completed
	// Tensor would pass a bad part on. With it off the reconciliation still runs
	// and still RECORDS what it found, so the matching can be read out of the
	// log before it is trusted - and turning it on later completes the beds it
	// already recorded rather than losing them.
	BatchAutoComplete bool

	// ArchiveReconcileLimit is how much of BambuBuddy's history one
	// reconciliation pass reads. Zero uses httpapi's default. The archive grows
	// without end, and a pass only needs to reach back as far as the oldest bed
	// still in flight.
	ArchiveReconcileLimit int

	// BatchHorizonJobs caps how many jobs of one compatibility group a single
	// planning run considers (production.BatchGate.HorizonJobs). The packing
	// search is superlinear in group size, so an unbounded group is what turns
	// a growing backlog into a planner that never finishes. Zero uses
	// production.DefaultHorizonJobs.
	BatchHorizonJobs int

	// BambuBuddy is the local service holding the MQTT connection to each
	// physical printer. With BambuBuddyURL unset, Tensor's fleet is whatever
	// is in the machines table and nothing syncs - which is the correct
	// behaviour for an environment with no printers attached.
	//
	// The API key is a credential: it belongs in the environment, never in the
	// repository, and it is never logged or returned on any response.
	BambuBuddyURL    string
	BambuBuddyAPIKey string

	// WinbackWhatsAppEnabled is the messaging half's consent, and it is a
	// SEPARATE switch from WinbackCallsEnabled on purpose. The two channels
	// cost different things and intrude differently - a call interrupts
	// somebody, a message waits for them - so a shop that wants one must not
	// get the other because they shared a flag. Defaults to false, like
	// calling: with it off the sweep still runs every rule and logs who it
	// WOULD have messaged.
	WinbackWhatsAppEnabled bool
	// WinbackWhatsAppMaxPerRun bounds one sweep's messages, separately from
	// its calls. A shared counter would let a full voice pass silently starve
	// the messages, with the only evidence a "reached the cap" line
	// attributed to the wrong channel.
	//
	// Higher than the call cap because a message is cheaper and quieter. The
	// cost of that choice is that a rules bug sends more of them.
	WinbackWhatsAppMaxPerRun int
	// WinbackShopPath is the SECOND URL button's value - the "Shop more
	// gifts" one, which is the same for every customer.
	//
	// A PATH, not a URL, because the approved template bakes in the host and
	// only the tail is variable. It also cannot be empty: the button is
	// dynamic, Meta refuses an empty parameter, and a missing one refuses the
	// WHOLE message - so the bare homepage has to be spelled as "#", which
	// resolves to the same page. Set it to "" only for a template whose
	// second button is static or absent.
	WinbackShopPath string

	// WinbackLinkHost is the host baked into the approved WhatsApp template's
	// URL button. Shopify's recovery link must be on it, or the button would
	// point at a different site; see internal/httpapi/winback_link.go.
	WinbackLinkHost string

	// --- the personalisation check -----------------------------------------

	// PersonalisationCheckEnabled is CONSENT, not configuration, and it
	// defaults to false like every other switch that reaches a customer.
	//
	// With it off, an arriving order still works out whether it would have
	// asked and logs who it would have asked, and nothing is sent and no job
	// is held. That is how the rules get checked against a real store before
	// a stranger's phone buzzes.
	PersonalisationCheckEnabled bool
	// PersonalisationLinkMinutes is how long the customer has, counted from
	// the moment the link is ISSUED rather than from when they open it.
	//
	// One instant decides both the expiry sweep and the countdown drawn on
	// the page, so the two cannot disagree - a page promising four minutes
	// while the window has already closed is worse than a shorter window.
	PersonalisationLinkMinutes int
	// PersonalisationOnly is the testing gate: while it names any order,
	// NOTHING else is contacted whatever the rules allow.
	//
	// The same shape as WINBACK_CALL_ONLY and for the same reason - it is
	// what makes it safe to point this at the live store with one real order.
	PersonalisationOnly []string
	// PersonalisationTestRecipient REDIRECTS EVERY MESSAGE to one number.
	//
	// While it is set, no customer can be messaged at all - whatever the
	// rules allow, whatever the switch says, whoever placed the order. The
	// message is still built from that customer's real order, so what arrives
	// is exactly what they would have received; it simply arrives on the
	// tester's phone.
	//
	// This is a different safety from PERSONALISATION_ONLY, which narrows
	// WHICH ORDERS are considered and still messages whoever placed them.
	// That is the wrong gate for testing against a live shop, because the
	// orders are real people's. This one is the right gate: the blast radius
	// is one phone, and it is the tester's own.
	PersonalisationTestRecipient string
	// PersonalisationSendEnabled false MINTS THE LINK AND MESSAGES NOBODY.
	//
	// The strictest rung of the same ladder: ONLY narrows which orders are
	// considered, TEST_RECIPIENT narrows who is reached to one phone, and this
	// narrows it to none. The order is still held for its window and the link
	// still appears on the orders page for somebody to open, so the page
	// itself - the preview, the colours, the fields - can be checked without a
	// phone buzzing for every seeded order.
	//
	// NOT the same as switching the check off. PERSONALISATION_CHECK_ENABLED
	// false releases the order to the floor unasked, which is the opposite of
	// what somebody testing the page wants; every other refusal does the same,
	// because an order held for a link that is not coming would never be
	// released. This one keeps the hold precisely because the link IS coming -
	// by hand, from the orders page.
	PersonalisationSendEnabled bool
	// RetentionEnabled turns on DELETING finished work older than
	// RetentionDays. Off by default, and deliberately so: every other switch
	// in this file changes what Tensor does, and this one changes what Tensor
	// still has.
	RetentionEnabled bool
	// RetentionDays is how much finished history is kept. Orders are removed
	// only once DELIVERED - a parcel in transit can still come back as a
	// damage claim, and damage_reports point at the order.
	RetentionDays int
	// RetentionDryRun reports what would be deleted and deletes nothing.
	//
	// DEFAULTS TO TRUE, so switching retention on gives you a count before it
	// gives you a loss. Turning both on at once is a deliberate act of two
	// variables, which is the point.
	RetentionDryRun bool
	// PersonalisationTemplate is the approved WhatsApp template carrying the
	// link. SEPARATE from the win-back template: this one is a utility
	// message about an order the customer has already paid for, and
	// categorising it as marketing would subject it to India's per-recipient
	// cap, which drops accepted messages silently.
	PersonalisationTemplate string
	// PersonalisationColours is what the customer may choose from, in the
	// order the picker draws them.
	//
	// THE SHOP'S LIST, not the renderer's. The built-in table knows sixteen
	// colours because that is what has been seen on a spool; offering all of
	// them invites somebody to pick one the shop does not sell, and a colour
	// that cannot be resolved holds the job. Every name here must exist in
	// that table or it is dropped.
	PersonalisationColours []string

	// OpenSCADBin is the OpenSCAD executable used to render personalised
	// models. A bare name is looked up on PATH; an absolute path is used as
	// given, which is the normal case on Windows where the installer never
	// adds itself to PATH. Empty disables model generation, and personalised
	// jobs are then held for an operator instead.
	OpenSCADBin string
	// OpenSCADAssetDir holds the STL parts a template imports (hearts and
	// other pieces). Empty means a template that asks for one draws nothing
	// rather than failing.
	OpenSCADAssetDir string

	// Caching for the two BambuBuddy reads on hot paths, now that live status
	// is polled rather than fetched once per page load. Without these, upstream
	// load scales with the number of open tabs (see internal/httpapi/bambu_cache.go).
	//
	// Freshness the operator sees is the poll interval PLUS the status TTL, so
	// 5s against a 10s poll is at worst 15s behind the printer. The printer
	// index is far more stable - it only changes when a printer is added or
	// removed in BambuBuddy, and a manual Sync writes through it anyway.
	//
	// Either set to 0 disables that cache, which is what makes a before/after
	// measurement a config flip rather than a code change.
	BambuStatusTTL       time.Duration
	BambuPrinterIndexTTL time.Duration
	// BambuErrorTTL bounds how long an upstream failure is remembered. An
	// unreachable printer costs a full client timeout, and without negative
	// caching every poll from every viewer pays it again.
	BambuErrorTTL time.Duration

	// FleetSyncIntervalSeconds drives the periodic refresh that keeps the
	// machines table honest without anyone pressing Sync. It is deliberately
	// slower than the UI poll: this exists for durable scheduling state (the
	// planner reads these rows), while display freshness comes from the live
	// endpoint. 0 disables the schedule.
	FleetSyncIntervalSeconds int
	// BambuBuddyTimeoutSeconds bounds a single call to BambuBuddy. Zero uses
	// bambubuddy.DefaultRequestTimeout. Raise it when reaching the printer host
	// across a Tailscale relay, where the same call can take 11s or 58s.
	BambuBuddyTimeoutSeconds int

	// RunMigrations decides whether cmd/api applies pending migrations before
	// it serves anything.
	//
	// True by default, because the alternative silently breaks production. The
	// image ships /app/migrate, but ENTRYPOINT runs /app/api alone and the base
	// is distroless - no shell, so the deploy cannot chain them. Every deploy
	// therefore shipped a binary built from current code against whatever
	// schema the database last had.
	//
	// That is not a slow drift, it is an outage: sqlc scans a fixed list of
	// destinations, so a single missing or extra column makes every `SELECT *`
	// fail instantly. GET /batches answered 500 in about a millisecond, with no
	// log line, because migration 0068's five new columns were in the binary
	// and not in the database.
	//
	// Set RUN_MIGRATIONS=false where a separate step owns the schema - a
	// migration job in the deploy pipeline, or several API replicas that must
	// not race each other to migrate.
	RunMigrations bool

	// RunSeed decides whether cmd/api projects the permission catalog into the
	// database at startup, the way RunMigrations applies the schema.
	//
	// On by default, for the same reason and with the same failure behind it.
	// ResolveUserAuthz reads role_permissions and never the Go slice, so a
	// deploy that ships a changed catalog without running the seed changes
	// NOTHING: a new permission does not exist, and every guard behind it
	// rejects. That is invisible - no error, no log, just a page missing from
	// the nav for everybody including ADMIN, whose "all permissions" is itself
	// only rows the seed writes.
	//
	// It used to be a manual step, and the image still ships /app/seed for it.
	// But the base is distroless: there is no shell, so Coolify's terminal
	// cannot open and there is no hand for the by-hand step. A step nobody can
	// perform is not a step.
	RunSeed bool

	// RunProductionWorkers decides whether cmd/api consumes the production
	// queues itself as well as serving HTTP.
	//
	// True by default: "the backend is running" should mean the pipeline is
	// running. When the workers lived only in cmd/productionworker, starting the
	// API alone produced a system that imported orders and created jobs that
	// nothing ever picked up - and nothing on screen said so, because enqueuing
	// had succeeded.
	//
	// Set RUN_PRODUCTION_WORKERS=false where a dedicated worker host consumes
	// the queues instead.
	RunProductionWorkers bool

	// RunPersonalisationWorkers decides whether the production pipeline also
	// consumes the CUSTOMER'S queues - the link send, the preview render and
	// the window sweep - or leaves them to cmd/personalisationworker.
	//
	// TRUE BY DEFAULT, and that default is the safe cutover. Removing these
	// queues from the pipeline before the dedicated worker is deployed would
	// stop links being sent AND stop them expiring, which is precisely the
	// outage this separation is meant to prevent: orders held for a customer
	// who was never asked, invisible on every screen. So the pipeline keeps
	// consuming them until somebody says otherwise, both processes may run at
	// once - River locks each job to one worker - and the flip to false is a
	// single env var on the pipeline, reversible without a code change.
	RunPersonalisationWorkers bool

	// RunBatchWorkers decides whether the production pipeline also runs the
	// BED's lifecycle - planning same-product same-colour jobs into Drafts,
	// locking them, sending them to printers, and noticing a print finished -
	// or leaves all of it to cmd/batchworker.
	//
	// TRUE BY DEFAULT, for the reason RunPersonalisationWorkers is: turning it
	// off before the batch worker is up would stop every bed from forming and
	// every print from completing, silently. Deploy cmd/batchworker first,
	// then set RUN_BATCH_WORKERS=false on the pipeline. Both may run at once
	// in between - River locks each job to one worker.
	RunBatchWorkers bool

	// SMTP is the mailbox the daily sales register goes out from.
	//
	// ENVIRONMENT, NOT THE SETTINGS SCREEN, and deliberately: this is one
	// shared company mailbox used by several services on this host, not a
	// per-brand integration somebody connects. The recipients ARE per brand
	// and live in the database where the page can edit them.
	//
	// Gmail needs an APP PASSWORD here, not the account password - an ordinary
	// one is refused with "Username and Password not accepted", which reads
	// like a typo rather than a policy.
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	SMTPFromName string

	// OrderSyncIntervalMinutes drives the periodic pull of every connected
	// store's Shopify orders. Until this existed the only path an order took
	// into Tensor was somebody pressing "Sync from Shopify", so an order placed
	// overnight was not in the system until an operator arrived.
	//
	// Ten minutes because orders are what the whole print floor works from and
	// Shopify's cost-based rate limit is nowhere near troubled by six pulls an
	// hour. 0 disables the schedule.
	OrderSyncIntervalMinutes int
	// OrderSyncTimeoutMinutes overrides River's 1-minute default: a pull is up
	// to eight paged GraphQL calls followed by a database write per order, and
	// the run that started this - importing a backlog of hundreds - takes
	// minutes. Timing out mid-import is precisely the failure this replaced.
	OrderSyncTimeoutMinutes int
	// OrderSyncRecentSeconds drives the quick pull of NEW orders - those placed
	// in the last two days - between full pulls. The full pull re-reads the
	// whole window (1,600-odd orders) and takes minutes, so a new order could
	// wait up to twenty before it reached the floor; the quick pull reads a
	// few dozen and brings it in within a minute or two. 0 disables it.
	OrderSyncRecentSeconds int

	// FleetSyncTimeoutMinutes overrides River's 1-minute default: a refresh is
	// 1 + N SEQUENTIAL calls, each with its own 10s client timeout, so an
	// unreachable fleet of six exceeds the default before it finishes.
	FleetSyncTimeoutMinutes int

	// BatchIdleWaitMinutes is how long a thin bed may be held back while a
	// printer is free, hoping a short wait produces a fuller plate
	// (production.BatchGate.IdleWaitWindow). Zero disables the wait: an idle
	// machine then takes the best available bed immediately.
	BatchIdleWaitMinutes float64
	// River cancels a job's context at its own JobTimeoutDefault (1 minute)
	// unless the worker overrides Timeout(). Neither of these has a natural
	// inner deadline to derive one from, the way the slice worker derives its
	// from SLICE_TIMEOUT_SECONDS, so they are configured directly.
	//
	// A replan's cost scales with the backlog: it lists every batchable job,
	// runs the multi-strategy pack search, then for each created batch
	// downloads its jobs' print files, merges the meshes and uploads the plate.
	// Twenty batches of sixteen jobs is minutes, not seconds.
	BatchPlanTimeoutMinutes   int
	JobCreationTimeoutMinutes int

	// BatchDispatchTimeoutMinutes bounds one automatic dispatch pass.
	//
	// Scales with BATCH_AUTO_DISPATCH_MAX rather than with any single input:
	// each bed in a pass reads a plate of up to 256 MB, uploads it, and waits
	// for BambuBuddy to accept a slice. River's one-minute default would fire
	// mid-pass and roll back the marker that says a bed is already slicing -
	// so the next pass would slice it again.
	BatchDispatchTimeoutMinutes int

	// Machine selection weighted scoring (production.MachineScoreWeights, see
	// machine_scheduler.go/scheduler.go): minutes-equivalent adjustments to a
	// candidate machine's raw free time - already-loaded material/colour
	// match make it look more free, a material change (different, KNOWN
	// material loaded) makes it look less free, likewise queue depth and
	// health. The change penalty deliberately exceeds the match bonus: an
	// actual changeover costs more operator time than a match saves.
	MachineMaterialMatchBonusMinutes    float64
	MachineColourMatchBonusMinutes      float64
	MachineMaterialChangePenaltyMinutes float64
	MachineQueueLengthPenaltyMinutes    float64
	// MachineDraftLoadFraction is how much of a machine's Draft minutes count
	// towards its apparent load when choosing where a batch goes. Below 1
	// because Draft work is not owed yet; above 0 because a machine already
	// holding eight hours of proposals is a worse home for a ninth.
	MachineDraftLoadFraction float64
	// Idle recency only ever separates otherwise-equal candidates, so a tie
	// does not always resolve to the same machine.
	MachineIdleRecencyBonusMinutes  float64
	MachineIdleRecencyWindowMinutes float64
	MachineHealthBonusMinutes       float64

	// Orientation analysis (advisory least-support recommendation): the
	// self-support overhang limit in degrees, and a cap on mesh triangles scored
	// so very large models stay fast.
	OrientationOverhangDeg  float64
	OrientationMaxTriangles int

	// Sarvam places the outbound voice calls that ask a customer about the cart
	// they left behind.
	//
	// SarvamAPIKey is a VOICE AGENTS key (sk_samvaad_...), not one of Sarvam's
	// model-API keys. The two look alike and only one works here; the wrong one
	// answers 401 "Invalid API key format", which names neither the product nor
	// the fix. It is a spending credential: environment only, never the repo,
	// never logged.
	//
	// The four ids below are configured in Sarvam's console and cannot be
	// guessed - which agent, which revision of it, which telephony connection,
	// and which number it dials FROM. The number must be imported onto that
	// connection or every call answers 404.
	//
	// Unset means no calls: the client is nil and the route answers 503 rather
	// than the service refusing to start.
	// AnthropicAPIKey lets the Tensor Assistant ask Claude. Unset means the
	// chat answers "not set up yet" instead of the service refusing to start.
	AnthropicAPIKey string
	// OpenRouterAPIKey sends the assistant through OpenRouter when there is
	// no Anthropic key. AssistantModel overrides the model either way.
	OpenRouterAPIKey string
	AssistantModel   string

	SarvamAPIKey           string
	SarvamOrgID            string
	SarvamWorkspaceID      string
	SarvamAgentID          string
	SarvamAgentVersion     int
	SarvamConnectionID     string
	SarvamAgentPhoneNumber string
	// SarvamBaseURL overrides Sarvam's API, for tests and nothing else.
	SarvamBaseURL string
	// SarvamProductVariable is the agent's variable for what was in the cart.
	//
	// Configurable because this one keeps moving. It shipped as "Product_name"
	// - a capital P among three lowercase siblings - and renaming it in
	// Sarvam's console broke every call with "Agent variables
	// '{'Product_name'}' not found", because Sarvam matches names exactly and
	// refuses the whole call over one it does not recognise.
	//
	// It then moved again, to "cart_item_name", which is the current default.
	// A name that lives on somebody else's console should not need a deploy to
	// follow. The other three have never moved and stay in the code.
	SarvamProductVariable string
	// SarvamLanguageVariable names the agent variable that carries the language
	// a call opens in, chosen by Tensor from the customer's state (see
	// callLanguageForState), e.g. preferred_language. EMPTY BY DEFAULT, which
	// sends nothing: Sarvam refuses a whole call over a variable its agent
	// version does not define, so it is switched on only once every agent
	// version Tensor calls has it.
	SarvamLanguageVariable string

	// The win-back scheduler: the worker that rings a customer a few minutes
	// after they walk away from a checkout. See
	// internal/httpapi/winback_call_worker.go.
	//
	// WinbackCallsEnabled is the master switch and it DEFAULTS TO FALSE.
	// Everything else here is configuration; this is consent. A deployment
	// that merely has Sarvam credentials should not start phoning customers
	// because somebody restarted a worker - switching it on has to be an act,
	// not a side effect. With it off the scheduler still runs and still logs
	// every checkout it would have rung, which is how you check the rules
	// before anybody's phone does.
	WinbackCallsEnabled bool
	// WinbackCallDelayMinutes is how long a checkout must have been abandoned
	// before the first call and the message. ZERO by default: the shop wants
	// the customer reached while the basket is still in their head, and the
	// first call is placed on the first sweep that sees the checkout.
	WinbackCallDelayMinutes int
	// WinbackCallAgentVersion is the agent revision the FIRST call runs, and
	// WinbackFollowUpAgentVersion the one the follow-up runs. Two scripts on
	// one agent: the opening call, and the "your code runs out in ten
	// minutes" reminder. Zero falls back to the brand's own version.
	WinbackCallAgentVersion     int
	WinbackFollowUpAgentVersion int
	// WinbackFollowUpDelayMinutes is how long after the first call the second
	// one is placed, if the basket is still unpaid. Twenty, so that it lands
	// with ten minutes left on the thirty-minute code the message carried.
	WinbackFollowUpDelayMinutes int
	// WinbackCallMaxAgeHours stops the scheduler working through history. A
	// basket left three weeks ago is not a win-back, it is a cold call.
	WinbackCallMaxAgeHours int
	// WinbackCallIntervalMinutes is how often the scheduler looks. One
	// minute: with no delay, this IS how soon after walking away a customer
	// is rung, and it is the follow-up's precision too.
	WinbackCallIntervalMinutes int
	// WinbackCallMaxPerRun bounds one pass. A burst of calls from one tick is
	// how a telephony account gets flagged, and a bug that selects everybody
	// should cost a handful of calls rather than a day's worth.
	WinbackCallMaxPerRun int
	// WinbackCallOnly restricts calling to these checkout names (Shopify's
	// "#66850294530261" form), comma-separated.
	//
	// The testing gate. While it is non-empty NOTHING else is ever called, no
	// matter what the rules above would allow - so the scheduler can be run
	// against the live store with one real checkout and no risk to the rest.
	// Empty means the rules alone decide, which is the production setting.
	WinbackCallOnly []string

	// WhatsApp Business (Meta Cloud API) sends the win-back message and the
	// order updates. Tensor only ever SENDS templates from it.
	//
	// WhatsAppAccessToken must be a SYSTEM USER token. A user token works
	// identically for an hour and then stops, which is the worst possible
	// failure for a thing that messages customers: nothing breaks loudly, the
	// sends simply start returning 401 and the shop finds out from silence.
	// Verified against the live account - the first token supplied was type
	// USER with an hour left on it.
	WhatsAppAccessToken string
	// WhatsAppPhoneNumberID is the NUMBER's id, not the business account's.
	// Sending posts to /{phone_number_id}/messages; using the WABA id there
	// answers 404.
	WhatsAppPhoneNumberID string
	// WhatsAppWABAID owns the templates and the delivery analytics.
	WhatsAppWABAID string
	WhatsAppAppID  string
	// WhatsAppAppSecret verifies X-Hub-Signature-256 on inbound webhooks. Not
	// needed to send, so it is optional: without it Tensor can message
	// customers but cannot trust anything Meta posts back.
	WhatsAppAppSecret string
	// WhatsAppBaseURL overrides Meta's Graph API host, for tests and nothing else.
	WhatsAppBaseURL string
	// WhatsAppAPIVersion pins the Graph API version. Meta deprecates these on
	// a schedule, and a silently floating version is how a working integration
	// breaks on a date nobody wrote down.
	WhatsAppAPIVersion string
	// WhatsAppTemplateName and WhatsAppTemplateLanguage are the approved
	// template the win-back message uses.
	//
	// THE LANGUAGE IS PART OF THE IDENTITY. "en" and "en_US" are different
	// templates to Meta, and asking for the wrong one answers "(#132001)
	// Template name does not exist in the translation" - which reads like the
	// template is missing when it is only the locale that is wrong. Measured.
	WhatsAppTemplateName     string
	WhatsAppTemplateLanguage string

	// Delhivery is the courier. Tensor only ever READS from it: the tracking
	// endpoint, so the Shipment Exceptions page can say which parcels could not
	// be delivered and why.
	//
	// There is no list-by-status endpoint, so the waybills come from Shopify's
	// fulfilments and the filtering happens in Tensor. See
	// internal/integrations/delhivery.
	DelhiveryAPIKey string
	// DelhiveryBaseURL overrides the carrier host. Production is
	// https://track.delhivery.com; the staging host has its own keys and its own
	// data, so a production key pointed at it returns nothing rather than
	// failing - which looks exactly like "no shipments".
	DelhiveryBaseURL string
	// DelhiveryPickupLocation is the FACILITY NAME of the warehouse, exactly as
	// Delhivery's dashboard spells it: "Alt Optiminastic".
	//
	// Every manifestation call - a forward shipment for a reprint, a reverse
	// pickup for a repair - references a registered pickup location BY NAME,
	// and Delhivery matches it as a string. A typo is not a validation error
	// at our end; it is a refusal at theirs, at the moment somebody is waiting
	// for a courier.
	//
	// The return address on this location is the same as the pickup address,
	// which is what makes a reverse pickup land back at the warehouse that
	// sent the parcel.
	DelhiveryPickupLocation string

	// Shopify Admin API version used when publishing an approved design, and the
	// per-request timeout for the outbound Admin API calls.
	ShopifyAPIVersion string
	// ShopifyBaseURL overrides every shop's Admin API host, for tests and
	// nothing else. Empty means https://<shop>.
	ShopifyBaseURL string
	ShopifyTimeout time.Duration

	// Shopify order import (inbound): the single app's OAuth credentials, this
	// backend's own reachable URL (for the OAuth redirect + webhook callback), the
	// frontend URL to bounce back to after connecting, and the key used to encrypt
	// each store's access token at rest.
	ShopifyClientID     string
	ShopifyClientSecret string
	PublicBaseURL       string
	// PayQRBaseURL is where the Rs 100 payment QR is served from, for Meta to
	// fetch.
	//
	// ITS OWN SETTING BECAUSE ONE HOST CANNOT SERVE BOTH USES. PublicBaseURL
	// also builds the Shopify OAuth redirect, which has to be a URL
	// REGISTERED WITH SHOPIFY - on this deployment that is the frontend. The
	// QR is served by this binary and nothing else, so the frontend answers
	// 404 for it. Meta then accepts the send and quietly delivers nothing:
	// the timeline says the customer was asked and the customer was not.
	//
	// Falls back to PublicBaseURL, which is correct wherever the API is its
	// own public host.
	PayQRBaseURL string
	FrontendURL  string
	// CustomerLinkURL is the address customers are sent, and it is
	// deliberately separate from FrontendURL.
	//
	// The dashboard lives at tensor.optiminastic.com. A customer opening a
	// personalisation check or a damage form should never see that: it is
	// the shop's internal tool, the name means nothing to them, and the link
	// arrives in WhatsApp where an unfamiliar domain is what a scam looks
	// like. These pages go out under the shop's own name instead.
	//
	// Empty falls back to FrontendURL, so a brand that has not set up a
	// second domain keeps working exactly as before - and local development
	// needs no extra configuration at all.
	CustomerLinkURL    string
	TokenEncryptionKey string
}

// Load reads settings from the process environment. It never fails: missing
// values fall back to the same defaults as the Python backend, and the guards
// that need a value (JWKS URL, issuer, internal secret) fail closed at use.
func Load() Settings {
	return Settings{
		Environment:       envOr("ENVIRONMENT", "development"),
		Port:              envOr("PORT", "8001"),
		LogLevel:          envOr("LOG_LEVEL", "info"),
		DatabaseURL:       normaliseDSN(os.Getenv("DATABASE_URL")),
		AuthJWKSURL:       os.Getenv("AUTH_JWKS_URL"),
		AuthIssuer:        os.Getenv("AUTH_ISSUER"),
		AuthAudience:      envOr("AUTH_AUDIENCE", "tensor-core"),
		InternalAPISecret: os.Getenv("INTERNAL_API_SECRET"),
		JWKSCacheSeconds:  intEnvOr("JWKS_CACHE_SECONDS", 300),
		CORSOrigins:       corsOrigins(envOr("CORS_ORIGINS", `["http://localhost:3000"]`)),

		// A revoked permission takes effect within this window instead of lingering
		// until the token expires. Safe with the current frontend: Better Auth's
		// getToken re-mints a fresh token (running definePayload -> fetchUserAuthz)
		// on every server-action call, so a legitimate request always carries the
		// current version and the 401 only rejects a genuinely stale token. Set 0
		// to disable.
		PermissionFreshnessTTL: secondsEnvOr("PERMISSION_FRESHNESS_TTL_SECONDS", 30),

		HTTPReadHeaderTimeout: secondsEnvOr("HTTP_READ_HEADER_TIMEOUT_SECONDS", 10),
		HTTPWriteTimeout:      secondsEnvOr("HTTP_WRITE_TIMEOUT_SECONDS", 60),
		HTTPIdleTimeout:       secondsEnvOr("HTTP_IDLE_TIMEOUT_SECONDS", 120),
		ShutdownTimeout:       secondsEnvOr("HTTP_SHUTDOWN_TIMEOUT_SECONDS", 10),

		DBMaxConns:         int32(intEnvOr("DB_MAX_CONNS", 10)),
		DBMinConns:         int32(intEnvOr("DB_MIN_CONNS", 0)),
		DBMaxConnLifetime:  secondsEnvOr("DB_MAX_CONN_LIFETIME_SECONDS", 3600),
		DBMaxConnIdleTime:  secondsEnvOr("DB_MAX_CONN_IDLE_SECONDS", 1800),
		DBHealthCheck:      secondsEnvOr("DB_HEALTHCHECK_SECONDS", 60),
		DBConnectTimeout:   secondsEnvOr("DB_CONNECT_TIMEOUT_SECONDS", 10),
		DBStatementTimeout: secondsEnvOr("DB_STATEMENT_TIMEOUT_SECONDS", 15),

		S3Endpoint:           envOr("S3_ENDPOINT", "localhost:9100"),
		S3AccessKey:          envOr("S3_ACCESS_KEY", "tensor"),
		S3SecretKey:          envOr("S3_SECRET_KEY", "tensor_local_dev"),
		S3Bucket:             envOr("S3_BUCKET", "designs"),
		S3KeyPrefix:          os.Getenv("S3_KEY_PREFIX"),
		S3Secure:             boolEnvOr("S3_SECURE", false),
		S3AssumeBucketExists: boolEnvOr("S3_ASSUME_BUCKET_EXISTS", false),

		BambuRoot:           envOr("BAMBU_ROOT", "/opt/bambu/squashfs-root"),
		SliceTimeoutSeconds: intEnvOr("SLICE_TIMEOUT_SECONDS", 300),
		PrinterAvgPowerKW:   floatEnvOr("PRINTER_AVG_POWER_KW", 0.11),
		SliceConcurrency:    intEnvOr("SLICE_CONCURRENCY", 2),
		FakeSlice:           boolEnvOr("FAKE_SLICE", false),
		TensorSliceFamilies: csvEnv("TENSOR_SLICE_FAMILIES"),

		ProductionConcurrency:   intEnvOr("PRODUCTION_CONCURRENCY", 5),
		BatchMaxWaitHours:       floatEnvOr("BATCH_MAX_WAIT_HOURS", 4),
		BatchDueSoonHours:       floatEnvOr("BATCH_DUE_SOON_HOURS", 24),
		BatchAgingWindowMinutes: floatEnvOr("BATCH_AGING_WINDOW_MINUTES", 60),
		BatchAgingFloorPercent:  floatEnvOr("BATCH_AGING_FLOOR_PERCENT", 73),

		BatchPlanIntervalMinutes: intEnvOr("BATCH_PLAN_INTERVAL_MINUTES", 7),
		BatchPlanJobThreshold:    intEnvOr("BATCH_PLAN_JOB_THRESHOLD", 5),

		BatchPlanTimeoutMinutes:          intEnvOr("BATCH_PLAN_TIMEOUT_MINUTES", 15),
		BatchDispatchTimeoutMinutes:      intEnvOr("BATCH_DISPATCH_TIMEOUT_MINUTES", 20),
		JobCreationTimeoutMinutes:        intEnvOr("JOB_CREATION_TIMEOUT_MINUTES", 5),
		BatchPlanDebounceSeconds:         intEnvOr("BATCH_PLAN_DEBOUNCE_SECONDS", 5),
		BatchReplanMinImprovementPercent: floatEnvOr("BATCH_REPLAN_MIN_IMPROVEMENT_PERCENT", 2),
		BatchHorizonJobs:                 intEnvOr("BATCH_HORIZON_JOBS", 250),
		ModelGenConcurrency:              intEnvOr("MODEL_GEN_CONCURRENCY", 0),
		BatchAutoDispatch:                boolEnvOr("BATCH_AUTO_DISPATCH", true),
		BatchAutoDispatchMax:             intEnvOr("BATCH_AUTO_DISPATCH_MAX", 0),
		BatchAutoComplete:                boolEnvOr("BATCH_AUTO_COMPLETE", true),
		ArchiveReconcileLimit:            intEnvOr("ARCHIVE_RECONCILE_LIMIT", 0),
		BatchStrategy:                    envOr("BATCH_STRATEGY", ""),
		BatchMaxUnitsPerBed:              intEnvOr("BATCH_MAX_UNITS_PER_BED", 0),
		BatchMinUnitsPerBed:              intEnvOr("BATCH_MIN_UNITS_PER_BED", 0),
		BatchAgeOutHours:                 intEnvOr("BATCH_AGE_OUT_HOURS", 0),
		BambuBuddyWebhookSecret:          envOr("BAMBUBUDDY_WEBHOOK_SECRET", ""),
		BatchIdleWaitMinutes:             floatEnvOr("BATCH_IDLE_WAIT_MINUTES", 10),
		BambuBuddyURL:                    envOr("BAMBUBUDDY_URL", ""),
		BambuBuddyAPIKey:                 envOr("BAMBUBUDDY_API_KEY", ""),
		WinbackWhatsAppEnabled:           boolEnvOr("WINBACK_WHATSAPP_ENABLED", false),
		WinbackWhatsAppMaxPerRun:         intEnvOr("WINBACK_WHATSAPP_MAX_PER_RUN", 10),
		WinbackShopPath:                  envOr("WINBACK_SHOP_PATH", "#"),
		PersonalisationCheckEnabled:      boolEnvOr("PERSONALISATION_CHECK_ENABLED", false),
		PersonalisationLinkMinutes:       intEnvOr("PERSONALISATION_LINK_MINUTES", 30),
		PersonalisationOnly:              csvEnv("PERSONALISATION_ONLY"),
		PersonalisationTemplate:          envOr("PERSONALISATION_TEMPLATE_NAME", ""),
		PersonalisationTestRecipient:     envOr("PERSONALISATION_TEST_RECIPIENT", ""),
		PersonalisationSendEnabled:       boolEnvOr("PERSONALISATION_SEND_ENABLED", true),
		RetentionEnabled:                 boolEnvOr("RETENTION_ENABLED", false),
		RetentionDays:                    intEnvOr("RETENTION_DAYS", 30),
		RetentionDryRun:                  boolEnvOr("RETENTION_DRY_RUN", true),
		PersonalisationColours: csvEnvOr("PERSONALISATION_COLOURS",
			[]string{"PINK", "BLUE", "BLACK", "GOLD", "YELLOW", "GREEN", "RED", "WHITE"}),
		WinbackLinkHost:           envOr("WINBACK_LINK_HOST", ""),
		OpenSCADBin:               envOr("OPENSCAD_BIN", ""),
		OpenSCADAssetDir:          envOr("OPENSCAD_ASSET_DIR", ""),
		BambuStatusTTL:            secondsEnvOr("BAMBU_STATUS_TTL_SECONDS", 5),
		BambuPrinterIndexTTL:      secondsEnvOr("BAMBU_PRINTER_INDEX_TTL_SECONDS", 300),
		BambuErrorTTL:             secondsEnvOr("BAMBU_ERROR_TTL_SECONDS", 5),
		FleetSyncIntervalSeconds:  intEnvOr("FLEET_SYNC_INTERVAL_SECONDS", 60),
		FleetSyncTimeoutMinutes:   intEnvOr("FLEET_SYNC_TIMEOUT_MINUTES", 2),
		RunMigrations:             boolEnvOr("RUN_MIGRATIONS", true),
		RunSeed:                   boolEnvOr("RUN_SEED", true),
		RunProductionWorkers:      boolEnvOr("RUN_PRODUCTION_WORKERS", true),
		RunPersonalisationWorkers: boolEnvOr("RUN_PERSONALISATION_WORKERS", true),
		RunBatchWorkers:           boolEnvOr("RUN_BATCH_WORKERS", true),
		SMTPHost:                  envOr("SMTP_HOST", ""),
		SMTPPort:                  intEnvOr("SMTP_PORT", 587),
		SMTPUsername:              envOr("SMTP_USERNAME", envOr("SMTP_USER", "")),
		SMTPPassword:              envOr("SMTP_PASSWORD", ""),
		SMTPFrom:                  envOr("SMTP_FROM", envOr("SMTP_FROM_EMAIL", envOr("EMAIL_FROM", ""))),
		SMTPFromName:              envOr("SMTP_FROM_NAME", envOr("EMAIL_FROM_NAME", "Tensor")),
		OrderSyncIntervalMinutes:  intEnvOr("ORDER_SYNC_INTERVAL_MINUTES", 10),
		OrderSyncTimeoutMinutes:   intEnvOr("ORDER_SYNC_TIMEOUT_MINUTES", 15),
		OrderSyncRecentSeconds:    intEnvOr("ORDER_SYNC_RECENT_SECONDS", 60),
		BambuBuddyTimeoutSeconds:  intEnvOr("BAMBUBUDDY_TIMEOUT_SECONDS", 0),

		MachineMaterialMatchBonusMinutes:    floatEnvOr("MACHINE_MATERIAL_MATCH_BONUS_MINUTES", 30),
		MachineColourMatchBonusMinutes:      floatEnvOr("MACHINE_COLOUR_MATCH_BONUS_MINUTES", 15),
		MachineMaterialChangePenaltyMinutes: floatEnvOr("MACHINE_MATERIAL_CHANGE_PENALTY_MINUTES", 45),
		MachineQueueLengthPenaltyMinutes:    floatEnvOr("MACHINE_QUEUE_LENGTH_PENALTY_MINUTES", 10),
		MachineDraftLoadFraction:            floatEnvOr("MACHINE_DRAFT_LOAD_FRACTION", 0.5),
		MachineIdleRecencyBonusMinutes:      floatEnvOr("MACHINE_IDLE_RECENCY_BONUS_MINUTES", 5),
		MachineIdleRecencyWindowMinutes:     floatEnvOr("MACHINE_IDLE_RECENCY_WINDOW_MINUTES", 60),
		MachineHealthBonusMinutes:           floatEnvOr("MACHINE_HEALTH_BONUS_MINUTES", 10),

		OrientationOverhangDeg:  floatEnvOr("ORIENTATION_OVERHANG_DEG", 45),
		OrientationMaxTriangles: intEnvOr("ORIENTATION_MAX_TRIANGLES", 500_000),

		AnthropicAPIKey:             envOr("ANTHROPIC_API_KEY", ""),
		OpenRouterAPIKey:            envOr("OPENROUTER_API_KEY", ""),
		AssistantModel:              envOr("ASSISTANT_MODEL", ""),
		SarvamAPIKey:                envOr("SARVAM_API_KEY", ""),
		SarvamOrgID:                 envOr("SARVAM_ORG_ID", ""),
		SarvamWorkspaceID:           envOr("SARVAM_WORKSPACE_ID", ""),
		SarvamAgentID:               envOr("SARVAM_AGENT_ID", ""),
		SarvamAgentVersion:          intEnvOr("SARVAM_AGENT_VERSION", 1),
		SarvamConnectionID:          envOr("SARVAM_CONNECTION_ID", ""),
		SarvamAgentPhoneNumber:      envOr("SARVAM_AGENT_PHONE_NUMBER", ""),
		SarvamBaseURL:               envOr("SARVAM_BASE_URL", ""),
		SarvamProductVariable:       envOr("SARVAM_PRODUCT_VARIABLE", "cart_item_name"),
		SarvamLanguageVariable:      envOr("SARVAM_LANGUAGE_VARIABLE", ""),
		WinbackCallsEnabled:         boolEnvOr("WINBACK_CALLS_ENABLED", false),
		WinbackCallDelayMinutes:     intEnvOr("WINBACK_CALL_DELAY_MINUTES", 0),
		WinbackCallAgentVersion:     intEnvOr("WINBACK_CALL_AGENT_VERSION", 8),
		WinbackFollowUpAgentVersion: intEnvOr("WINBACK_FOLLOWUP_AGENT_VERSION", 9),
		WinbackFollowUpDelayMinutes: intEnvOr("WINBACK_FOLLOWUP_DELAY_MINUTES", 20),
		WinbackCallMaxAgeHours:      intEnvOr("WINBACK_CALL_MAX_AGE_HOURS", 24),
		WinbackCallIntervalMinutes:  intEnvOr("WINBACK_CALL_INTERVAL_MINUTES", 1),
		WinbackCallMaxPerRun:        intEnvOr("WINBACK_CALL_MAX_PER_RUN", 5),
		WinbackCallOnly:             csvEnv("WINBACK_CALL_ONLY"),
		WhatsAppAccessToken:         os.Getenv("WHATSAPP_ACCESS_TOKEN"),
		WhatsAppPhoneNumberID:       envOr("WHATSAPP_PHONE_NUMBER_ID", ""),
		WhatsAppWABAID:              envOr("WHATSAPP_WABA_ID", ""),
		WhatsAppAppID:               envOr("WHATSAPP_APP_ID", ""),
		WhatsAppAppSecret:           os.Getenv("WHATSAPP_APP_SECRET"),
		WhatsAppBaseURL:             envOr("WHATSAPP_BASE_URL", ""),
		WhatsAppAPIVersion:          envOr("WHATSAPP_API_VERSION", "v25.0"),
		WhatsAppTemplateName:        envOr("WHATSAPP_TEMPLATE_NAME", "cart_recovery_personalised"),
		WhatsAppTemplateLanguage:    envOr("WHATSAPP_TEMPLATE_LANGUAGE", "en"),

		DelhiveryAPIKey:         os.Getenv("DELHIVERY_API_KEY"),
		DelhiveryPickupLocation: strings.TrimSpace(os.Getenv("DELHIVERY_PICKUP_LOCATION")),
		DelhiveryBaseURL:        envOr("DELHIVERY_BASE_URL", ""),

		ShopifyAPIVersion: envOr("SHOPIFY_API_VERSION", "2024-10"),
		ShopifyBaseURL:    envOr("SHOPIFY_BASE_URL", ""),
		ShopifyTimeout:    secondsEnvOr("SHOPIFY_TIMEOUT_SECONDS", 15),

		ShopifyClientID:     os.Getenv("SHOPIFY_CLIENT_ID"),
		ShopifyClientSecret: os.Getenv("SHOPIFY_CLIENT_SECRET"),
		PublicBaseURL:       strings.TrimRight(os.Getenv("PUBLIC_BASE_URL"), "/"),
		PayQRBaseURL:        strings.TrimRight(os.Getenv("PAY_QR_BASE_URL"), "/"),
		FrontendURL:         strings.TrimRight(envOr("FRONTEND_URL", "http://localhost:3001"), "/"),
		CustomerLinkURL:     strings.TrimRight(os.Getenv("CUSTOMER_LINK_URL"), "/"),
		TokenEncryptionKey:  os.Getenv("TOKEN_ENCRYPTION_KEY"),
	}
}

// ShopifyImportConfigured reports whether the inbound Shopify order-import flow
// has everything it needs. When false, the integration endpoints fail closed with
// a 503 rather than half-working.
func (s Settings) ShopifyImportConfigured() bool {
	return s.ShopifyClientID != "" && s.ShopifyClientSecret != "" &&
		s.PublicBaseURL != "" && s.TokenEncryptionKey != ""
}

// IsProduction reports whether the service is running outside development, where
// missing secrets must fail fast rather than silently fall back to dev defaults.
func (s Settings) IsProduction() bool {
	return !strings.EqualFold(strings.TrimSpace(s.Environment), "development")
}

// Validate fails closed on a misconfigured production deploy. In development it
// is a no-op so local runs keep working with the built-in defaults. It is kept
// separate from Load so Load itself never fails (mirroring the Python Settings).
func (s Settings) Validate() error {
	if !s.IsProduction() {
		return nil
	}
	var missing []string
	require := func(name, value string) {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}
	require("AUTH_JWKS_URL", s.AuthJWKSURL)
	require("AUTH_ISSUER", s.AuthIssuer)
	require("INTERNAL_API_SECRET", s.InternalAPISecret)
	require("DATABASE_URL", s.DatabaseURL)
	if len(missing) > 0 {
		return fmt.Errorf("config: required in production but unset: %s", strings.Join(missing, ", "))
	}
	if s.S3SecretKey == s3DevSecret {
		return errors.New("config: S3_SECRET_KEY is the development default in production; set a real secret")
	}
	return nil
}

// boolEnvOr parses a boolean env var, accepting the common truthy spellings.
func boolEnvOr(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// normaliseDSN strips a SQLAlchemy driver suffix so pgx accepts the URL:
// "postgresql+psycopg://..." becomes "postgresql://...". The frontend and the
// Python backend share a DATABASE_URL in the +psycopg form; pgx and goose want
// it without the driver.
func normaliseDSN(raw string) string {
	scheme := strings.Index(raw, "://")
	plus := strings.Index(raw, "+")
	if scheme > 0 && plus > 0 && plus < scheme {
		return raw[:plus] + raw[scheme:]
	}
	return raw
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func intEnvOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// secondsEnvOr reads an integer number of seconds and returns it as a Duration,
// falling back to the given default (also in seconds).
func secondsEnvOr(key string, fallbackSeconds int) time.Duration {
	return time.Duration(intEnvOr(key, fallbackSeconds)) * time.Second
}

func floatEnvOr(key string, fallback float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return fallback
}

// corsOrigins parses CORS_ORIGINS. pydantic-settings accepts a JSON array; we
// accept that first, then fall back to a comma-separated list, so either form in
// .env works.
func corsOrigins(raw string) []string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "[") {
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err == nil {
			return list
		}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// csvEnv reads a comma-separated list, trimming blanks.
//
// An unset or empty variable gives nil rather than a one-element slice
// containing "", which would otherwise read as "allow exactly the empty name"
// and silently block everything.
func csvEnv(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// csvEnvOr is csvEnv with a fallback, for a list that has a sensible default.
//
// Separate from csvEnv because the two mean opposite things when unset: an
// allow-list left blank must allow nothing in particular, while a catalogue
// left blank should be the one the shop already uses.
func csvEnvOr(key string, fallback []string) []string {
	if v := csvEnv(key); len(v) > 0 {
		return v
	}
	return fallback
}
