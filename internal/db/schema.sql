-- Plain DDL used ONLY by sqlc to build its type catalog for code generation.
-- The runtime source of truth is the goose migrations in internal/db/migrations
-- (idempotent). These must describe the same final schema; the DB integration
-- tests apply the migrations and then run every sqlc query, so any drift fails.

-- Brands are now free-form (user-created), so `brand` is plain text, referenced
-- by a brand's slug -- there is no brand enum anymore. project_status stays a
-- fixed set, modelled as a domain (sqlc maps a domain to its base text type).
CREATE DOMAIN project_status AS text CHECK (VALUE IN ('active', 'archived'));

CREATE TABLE cost_assumption_sets (
    id                        uuid PRIMARY KEY,
    name                      varchar(120) NOT NULL UNIQUE,
    brand                     text,
    filament_cost_per_kg      numeric(10, 2) NOT NULL,
    electricity_cost_per_unit numeric(10, 2) NOT NULL,
    machine_hour_cost         numeric(10, 2) NOT NULL,
    finishing_labour          numeric(10, 2) NOT NULL,
    consumables               numeric(10, 2) NOT NULL,
    failure_pct               numeric(5, 4) NOT NULL,
    fixed_costs               json NOT NULL DEFAULT '{}',
    margins                   json NOT NULL DEFAULT '{}',
    is_default                boolean NOT NULL,
    created_at                timestamptz NOT NULL DEFAULT now(),
    updated_at                timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE machine_profiles (
    id                   uuid PRIMARY KEY,
    name                 varchar(120) NOT NULL UNIQUE,
    machine_hour_cost    numeric(10, 2) NOT NULL,
    is_active            boolean NOT NULL,
    -- Operational status for the print queue: online | busy | offline | maintenance.
    -- Only 'online' machines are eligible to run a batch.
    status               varchar(32) NOT NULL DEFAULT 'offline',
    -- Slicing config, exposed via /machines (distinct from /config/machines'
    -- cost-only view). right_nozzle_mm is null for single-nozzle machines.
    family               varchar(16) NOT NULL DEFAULT 'H2S',
    nozzle_mm            numeric(3, 2) NOT NULL DEFAULT 0.4,
    right_nozzle_mm      numeric(3, 2),
    flow                 varchar(16) NOT NULL DEFAULT 'standard',
    -- The right nozzle's flow setting (dual-nozzle machines only); null for a
    -- single-nozzle profile, matching right_nozzle_mm's nullability.
    right_flow           varchar(16),
    default_colour       varchar(40),
    layer_height_min_mm  numeric(4, 2) NOT NULL DEFAULT 0.08,
    layer_height_max_mm  numeric(4, 2) NOT NULL DEFAULT 0.28,
    supported_filaments  jsonb NOT NULL DEFAULT '[]',
    is_default           boolean NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_machine_profiles_default ON machine_profiles (is_default) WHERE is_default;

CREATE TABLE material_profiles (
    id            uuid PRIMARY KEY,
    name          varchar(120) NOT NULL UNIQUE,
    material_type varchar(40) NOT NULL,
    cost_per_kg   numeric(10, 2) NOT NULL,
    colour        varchar(60),
    is_active     boolean NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE roles (
    id          uuid PRIMARY KEY,
    name        varchar(40) NOT NULL UNIQUE,
    description varchar(200) NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE permissions (
    id          uuid PRIMARY KEY,
    resource    varchar(40) NOT NULL,
    action      varchar(40) NOT NULL,
    description varchar(200) NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT uq_permission_resource_action UNIQUE (resource, action)
);

CREATE TABLE role_permissions (
    role_id       uuid NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    permission_id uuid NOT NULL REFERENCES permissions (id) ON DELETE CASCADE,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (role_id, permission_id)
);

CREATE TABLE user_roles (
    user_id     varchar(64) NOT NULL,
    role_id     uuid NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    assigned_by varchar(64),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, role_id)
);
CREATE INDEX ix_user_roles_user_id ON user_roles (user_id);

CREATE TABLE user_authz_state (
    user_id             varchar(64) PRIMARY KEY,
    permissions_version integer NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_invites (
    id               uuid PRIMARY KEY,
    email            varchar(255) NOT NULL,
    role_id          uuid NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    token_hash       varchar(64) NOT NULL UNIQUE,
    expires_at       timestamptz NOT NULL,
    accepted_at      timestamptz,
    accepted_user_id varchar(64),
    revoked_at       timestamptz,
    created_by       varchar(64),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_user_invites_email ON user_invites (email);
CREATE INDEX ix_user_invites_created ON user_invites (created_at DESC, id DESC);

CREATE TABLE brands (
    id                  uuid PRIMARY KEY,
    slug                text NOT NULL UNIQUE,
    name                varchar(120) NOT NULL,
    logo_url            text,
    starting_price      numeric(10, 2) NOT NULL,
    shopify_url         varchar(255),
    description         varchar(500),
    is_active           boolean NOT NULL,
    ladder              json NOT NULL,
    cp_green_max        numeric(5, 4) NOT NULL,
    cp_yellow_max       numeric(5, 4) NOT NULL,
    entry_machine_hours numeric(5, 2),
    entry_rung          integer,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE projects (
    id          uuid PRIMARY KEY,
    name        varchar(120) NOT NULL UNIQUE,
    brand       text NOT NULL REFERENCES brands (slug) ON DELETE RESTRICT,
    description varchar(500),
    status      project_status NOT NULL,
    created_by  varchar(64) NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- Per-brand connections to external ad and commerce platforms. Tokens are stored
-- so the platform can be called on the brand's behalf; one row per (brand,
-- provider). status is 'disconnected' | 'connected' | 'error'.
CREATE TABLE brand_connections (
    id                  uuid PRIMARY KEY,
    brand_slug          text NOT NULL REFERENCES brands (slug) ON DELETE CASCADE,
    provider            text NOT NULL,
    status              text NOT NULL,
    external_account_id text,
    access_token        text,
    refresh_token       text,
    expires_at          timestamptz,
    connected_by        varchar(64),
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT uq_brand_connection UNIQUE (brand_slug, provider)
);

-- The design pipeline (see migration 0003). A design is the uploaded model plus
-- the answers that drive slicing; status is queued -> slicing -> priced | failed.
CREATE TABLE designs (
    id            uuid PRIMARY KEY,
    brand_slug    text NOT NULL REFERENCES brands (slug) ON DELETE CASCADE,
    name          varchar(160) NOT NULL,
    created_by    varchar(64) NOT NULL,
    status        text NOT NULL,
    stl_key       text NOT NULL,
    material      varchar(20) NOT NULL,
    colour        varchar(60),
    finish        varchar(20) NOT NULL,
    units_per_bed integer NOT NULL,
    quality       varchar(20) NOT NULL,
    infill_pct    numeric(5, 2) NOT NULL,
    sku           varchar(64),
    -- Which printer profile this design was sliced for; the job-creation
    -- worker snapshots its nozzle/quality facts onto a matched job.
    machine_id    uuid REFERENCES machine_profiles (id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_designs_brand_slug ON designs (brand_slug);
CREATE INDEX ix_designs_brand_created ON designs (brand_slug, created_at DESC, id DESC);
CREATE UNIQUE INDEX uq_designs_sku ON designs (sku) WHERE sku IS NOT NULL;

CREATE TABLE slice_jobs (
    id         uuid PRIMARY KEY,
    design_id  uuid NOT NULL REFERENCES designs (id) ON DELETE CASCADE,
    status     text NOT NULL,
    attempt    integer NOT NULL DEFAULT 1,
    error      text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_slice_jobs_design_id ON slice_jobs (design_id);
CREATE UNIQUE INDEX uq_slice_jobs_design_attempt ON slice_jobs (design_id, attempt);

CREATE TABLE slice_metrics (
    job_id                    uuid PRIMARY KEY REFERENCES slice_jobs (id) ON DELETE CASCADE,
    print_time_hr             numeric(10, 4) NOT NULL,
    effective_machine_time_hr numeric(10, 4) NOT NULL,
    filament_g                numeric(10, 3) NOT NULL,
    purge_g                   numeric(10, 3) NOT NULL DEFAULT 0,
    support_g                 numeric(10, 3) NOT NULL DEFAULT 0,
    colour_changes            integer NOT NULL DEFAULT 0,
    electricity_kwh           numeric(10, 4) NOT NULL DEFAULT 0,
    units_per_bed             integer NOT NULL,
    layer_height_mm           numeric(6, 3) NOT NULL DEFAULT 0,
    infill_density_pct        numeric(6, 2) NOT NULL DEFAULT 0,
    wall_loops                integer NOT NULL DEFAULT 0,
    support_used              boolean NOT NULL DEFAULT false,
    filament_length_mm        numeric(12, 2) NOT NULL DEFAULT 0,
    gcode_key                 text NOT NULL DEFAULT '',
    orientation               jsonb,
    created_at                timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE design_pricing (
    design_id             uuid PRIMARY KEY REFERENCES designs (id) ON DELETE CASCADE,
    design_cp             numeric(12, 2) NOT NULL,
    breakdown             json NOT NULL,
    verdict               text NOT NULL,
    cp_pct                numeric(6, 4) NOT NULL,
    recommended_sp        integer,
    raw_sp                numeric(12, 2) NOT NULL DEFAULT 0,
    cp_pct_at_recommended numeric(6, 4),
    passes_normal         boolean NOT NULL DEFAULT false,
    survives_stress       boolean NOT NULL DEFAULT false,
    sp_warnings           json NOT NULL DEFAULT '[]',
    reasons               json NOT NULL,
    suggestions           json NOT NULL,
    approved_sp           integer,
    approved_by           varchar(64),
    approved_at           timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE shopify_products (
    design_id    uuid PRIMARY KEY REFERENCES designs (id) ON DELETE CASCADE,
    brand_slug   text NOT NULL REFERENCES brands (slug) ON DELETE CASCADE,
    product_gid  text NOT NULL,
    variant_gid  text NOT NULL DEFAULT '',
    handle       text NOT NULL DEFAULT '',
    admin_url    text NOT NULL DEFAULT '',
    status       text NOT NULL,
    published_by varchar(64),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- The production pipeline (migration 0010). Actor ids are Better Auth user ids
-- (varchar(64), no FK). Model files live in object storage keyed by storage_key.

CREATE TABLE file_assets (
    id           uuid PRIMARY KEY,
    filename     varchar(255) NOT NULL,
    content_type varchar(127) NOT NULL,
    size_bytes   bigint NOT NULL,
    storage_key  text NOT NULL,
    is_template  boolean NOT NULL DEFAULT false,
    uploaded_by  varchar(64) NOT NULL,
    bbox_x_mm    numeric(10, 2),
    bbox_y_mm    numeric(10, 2),
    bbox_z_mm    numeric(10, 2),
    -- What a generated model was built from: template, heart count and both
    -- names as given to OpenSCAD. Null on an uploaded file, and on anything
    -- rendered before 0073 - see that migration for why the filename could not
    -- answer this.
    render_params jsonb,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_file_assets_uploaded_by ON file_assets (uploaded_by);

CREATE TABLE orders (
    id                  uuid PRIMARY KEY,
    shop_connection_id  uuid,
    -- Which brand this order belongs to. See migration 0103: the connection
    -- id above cannot answer that - it references shopify_connections while
    -- the brand lives on brand_connections, and the routine sync leaves it
    -- null regardless.
    brand_slug          text,
    shopify_order_id    bigint NOT NULL,
    order_number        varchar(64) NOT NULL,
    customer_name       varchar(255),
    shopify_customer_id bigint,
    customer_email      varchar(255),
    customer_phone      varchar(64),
    financial_status    varchar(32) NOT NULL,
    total_price         numeric(10, 2) NOT NULL,
    currency            varchar(3) NOT NULL,
    line_items          jsonb NOT NULL DEFAULT '[]',
    status              varchar(32) NOT NULL DEFAULT 'queued',
    source              varchar(20) NOT NULL DEFAULT 'shopify_webhook'
        CHECK (source IN ('shopify_webhook', 'seed')),
    imported_at         timestamptz NOT NULL DEFAULT now(),
    -- Why the create_jobs_from_order River job gave up, and when. Null on a
    -- healthy order; see migration 0034.
    job_creation_error     text,
    job_creation_failed_at timestamptz,
    -- Shopify's own order page, mirrored - see migration 0061. Money is
    -- nullable because an order imported before that migration does not know
    -- these figures, and a zero would render as a confident wrong number.
    placed_at           timestamptz,
    note                text,
    attributes          jsonb NOT NULL DEFAULT '[]',
    tags                jsonb NOT NULL DEFAULT '[]',
    fulfillment_status  varchar(32),
    -- The carrier's view and the return state - see migration 0063.
    delivery_status     varchar(32),
    return_status       varchar(32),
    source_name         varchar(64),
    subtotal_price      numeric(10, 2),
    total_discounts     numeric(10, 2),
    total_shipping      numeric(10, 2),
    total_received      numeric(10, 2),
    discount_title      text,
    shipping_title      text,
    shipping_address    jsonb,
    billing_address     jsonb,
    -- Why this order's customer was never asked to check their
    -- personalisation - see migration 0105. Null while a link is live, and on
    -- any order the sender has not reached a verdict on yet.
    personalisation_skip_reason text,
    personalisation_skipped_at  timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX ix_orders_shopify_order_id ON orders (shopify_order_id);
CREATE INDEX ix_orders_job_creation_failed ON orders (job_creation_failed_at DESC)
    WHERE job_creation_error IS NOT NULL;
CREATE INDEX ix_orders_imported ON orders (imported_at DESC, id DESC);
CREATE INDEX ix_orders_source ON orders (source);

CREATE TABLE order_line_items (
    id                  uuid PRIMARY KEY,
    order_id            uuid NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    shopify_order_id    bigint NOT NULL,
    shopify_customer_id bigint,
    sku                 varchar(120),
    product_name        varchar(255) NOT NULL,
    product_image_url   text,
    quantity            integer NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_order_line_items_order ON order_line_items (order_id);
CREATE INDEX ix_order_line_items_shopify_order ON order_line_items (shopify_order_id);

CREATE TABLE production_jobs (
    id                            uuid PRIMARY KEY,
    job_number                    varchar(64) NOT NULL,
    order_id                      uuid REFERENCES orders (id) ON DELETE SET NULL,
    batch_id                      uuid,
    description                   varchar(255) NOT NULL,
    quantity                      integer NOT NULL DEFAULT 1,
    status                        varchar(32) NOT NULL DEFAULT 'queued',
    assembly_status               varchar(32) NOT NULL DEFAULT 'pending',
    finishing_status              varchar(32) NOT NULL DEFAULT 'pending',
    qc_status                     varchar(32) NOT NULL DEFAULT 'pending',
    packaging_status              varchar(32) NOT NULL DEFAULT 'pending',
    shopify_order_id              bigint,
    sku                           varchar(128),
    product_name                  varchar(255),
    material                      varchar(255),
    colour                        varchar(255),
    nozzle_profile                varchar(255),
    filament_grams_required       numeric(10, 2),
    print_file_id                 uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    estimated_print_time_minutes  integer,
    due_date                      timestamptz,
    priority                      integer NOT NULL DEFAULT 0,
    personalisation_name          varchar(255),
    personalisation_font          varchar(255),
    personalisation_colour        varchar(255),
    personalisation_variant       varchar(255),
    personalisation_status        varchar(32) NOT NULL DEFAULT 'pending',
    name_confirmed                boolean NOT NULL DEFAULT false,
    photo_confirmed               boolean NOT NULL DEFAULT false,
    font_confirmed                boolean NOT NULL DEFAULT false,
    colour_confirmed              boolean NOT NULL DEFAULT false,
    variant_confirmed             boolean NOT NULL DEFAULT false,
    customer_approval_received    boolean NOT NULL DEFAULT false,
    personalisation_notes         varchar(1000),
    personalisation_photo_file_id uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    personalisation_validated_by  varchar(64),
    personalisation_validated_at  timestamptz,
    reprint_of_job_id             uuid REFERENCES production_jobs (id) ON DELETE SET NULL,
    -- Set when this row is a fragment peeled off another job's quantity
    -- because the whole amount didn't fit on one bed (see 0028_job_split.sql).
    split_of_job_id               uuid REFERENCES production_jobs (id) ON DELETE SET NULL,
    -- Denormalised from orders.shopify_customer_id / customer_name at job
    -- creation time (see buildJobsForOrder) - avoids a join for the planner
    -- and batch listings; both null when the order has no customer object
    -- (guest checkout) or the job has no linked order (see 0029).
    shopify_customer_id           bigint,
    customer_name                 varchar(255),
    held                          boolean NOT NULL DEFAULT false,
    -- Multi-colour set (e.g. ["Red","Yellow","Black"]) and the grouping/
    -- validation-stage snapshots: support usage and infill from the matched
    -- design's slice, dual-nozzle + quality from its printer profile, and the
    -- fixed issue-reason taxonomy from job creation (null = no issue).
    colours                       jsonb NOT NULL DEFAULT '[]',
    support_used                  boolean,
    infill_pct                    numeric(5, 2),
    left_nozzle_mm                numeric(3, 2),
    right_nozzle_mm               numeric(3, 2),
    flow_pct                      numeric(6, 2),
    quality_mm                    numeric(4, 3),
    machine_family                varchar(16),
    -- What the customer asked for, snapshotted at creation - see 0064.
    variant_title                 varchar(255),
    personalisation_properties    jsonb NOT NULL DEFAULT '[]',
    -- What the order said before the customer edited it, written once on the
    -- first edit and never moved. Null means nothing was ever changed. Carries
    -- the colour as well as the properties - colour is not a property.
    personalisation_original      jsonb,
    -- Which of its product's design files this job prints - see 0081. A
    -- product may print from several, and a combo prints three: a plank, a
    -- rose and a keychain, one job each.
    part_role                     varchar(24) NOT NULL DEFAULT 'body',
    -- Why a generated model could not be built - see migration 0065.
    model_error                   text,
    model_error_at                timestamptz,
    issue_reason                  varchar(32),
    -- Geometry/slice snapshot from the matched design at creation time (see
    -- 0030_job_geometry_snapshot.sql): bounding box from file_assets, and
    -- support/purge weight (already scaled to this job's quantity, same
    -- convention as filament_grams_required) plus colour count (per-unit,
    -- not scaled) from the design's latest slice metrics.
    bbox_x_mm                     numeric(10, 2),
    bbox_y_mm                     numeric(10, 2),
    bbox_z_mm                     numeric(10, 2),
    support_weight_g              numeric(10, 3),
    purge_weight_g                numeric(10, 3),
    colour_count                  integer,
    created_at                    timestamptz NOT NULL DEFAULT now(),
    updated_at                    timestamptz NOT NULL DEFAULT now(),
    -- The quotation this job was approved from, when it came from one. Null for
    -- every Shopify job. LAST, because migration 0089 adds it with ALTER TABLE
    -- ADD COLUMN, which appends - and this file has to describe the same table,
    -- column order included, or sqlc stops mapping SELECT * to gen.ProductionJob.
    bulk_order_id                 uuid REFERENCES bulk_orders (id) ON DELETE SET NULL,
    -- When a rebuild of this job's model was queued, so the planner can tell a
    -- model that is about to change from one that is settled. Set by the
    -- customer's own edit, cleared when a print file is attached. See
    -- migration 0102 for the race it closes. Appended for the same reason as
    -- bulk_order_id above.
    model_render_queued_at        timestamptz
);
CREATE UNIQUE INDEX uq_production_jobs_job_number ON production_jobs (job_number);
CREATE INDEX ix_production_jobs_order_id ON production_jobs (order_id);
CREATE INDEX ix_production_jobs_batch_id ON production_jobs (batch_id);
CREATE INDEX ix_production_jobs_created ON production_jobs (created_at DESC, id DESC);
CREATE INDEX ix_production_jobs_personalisation ON production_jobs (personalisation_status);
CREATE INDEX ix_production_jobs_reprint_of ON production_jobs (reprint_of_job_id);
CREATE INDEX ix_production_jobs_split_of ON production_jobs (split_of_job_id);
CREATE INDEX ix_production_jobs_shopify_customer_id ON production_jobs (shopify_customer_id);
CREATE INDEX ix_production_jobs_shopify_order_id ON production_jobs (shopify_order_id);
CREATE INDEX ix_production_jobs_colours ON production_jobs USING gin (colours);
CREATE INDEX ix_production_jobs_issue ON production_jobs (issue_reason) WHERE issue_reason IS NOT NULL;

CREATE TABLE production_job_failures (
    id                    uuid PRIMARY KEY,
    job_id                uuid NOT NULL REFERENCES production_jobs (id) ON DELETE CASCADE,
    stage                 varchar(16) NOT NULL,
    reason                varchar(64) NOT NULL,
    notes                 varchar(1000),
    filament_wasted_grams numeric(10, 2),
    time_wasted_minutes   integer,
    created_by            varchar(64) NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_production_job_failures_job_id ON production_job_failures (job_id);

CREATE TABLE batches (
    id                              uuid PRIMARY KEY,
    batch_number                    varchar(64) NOT NULL,
    machine_id                      uuid REFERENCES machine_profiles (id) ON DELETE SET NULL,
    status                          varchar(32) NOT NULL DEFAULT 'open',
    approved_by                     varchar(64),
    approved_at                     timestamptz,
    material_shortage               boolean NOT NULL DEFAULT false,
    merged_file_id                  uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    preview_file_id                 uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    units_per_bed                   integer,
    -- The printer class this bed was laid out for - see migration 0083. The
    -- plate's offsets are fixed and the slicer is told not to rearrange them,
    -- so this is the only class that can print it.
    machine_family                  varchar(16),
    total_print_time_minutes        integer,
    effective_time_per_unit_minutes numeric(10, 2),
    total_filament_grams            numeric(10, 2),
    bed_utilization_percent         numeric(5, 2),
    packing_strategy                varchar(32),
    -- Set true the moment approveBatch debits filament stock, so a lost race
    -- against the pending_approval-only guard can't double-reserve.
    filament_reserved               boolean NOT NULL DEFAULT false,
    -- Built by a person, so the planner leaves it alone. It dissolves and
    -- rebuilds every Draft it proposed; this marks the ones it did not. See
    -- migration 0078.
    manual                          boolean NOT NULL DEFAULT false,
    -- Set when the merged plate itself was sliced (see 0036). While NULL,
    -- total_print_time_minutes is batchTimeFromJobs' MAX-of-jobs
    -- approximation rather than a measurement of this actual bed.
    plate_sliced_at                 timestamptz,
    plate_slice_error               text,
    -- Why the batch never reached the printer, and when. Null on a batch that
    -- either printed or was never sent (see 0044).
    print_error                     text,
    print_error_at                  timestamptz,
    -- BambuBuddy's queue item id, so the batch can be followed after sending.
    queue_item_id                   integer,
    -- What slicing the merged plate measured beyond time and total filament
    -- (see 0039). Plate-level figures, not sums of per-job estimates.
    total_layers                    integer,
    support_grams                   numeric(10, 2),
    purge_grams                     numeric(10, 2),
    colour_changes                  integer,
    filament_by_colour              jsonb NOT NULL DEFAULT '[]',
    created_at                      timestamptz NOT NULL DEFAULT now(),
    updated_at                      timestamptz NOT NULL DEFAULT now(),
    -- The BambuBuddy slicer-pipeline run this batch was dispatched as. Set
    -- when the run is accepted (202), before any queue entry exists - see
    -- migration 0066.
    pipeline_run_id                 integer,
    -- The slice BambuBuddy is running for this bed right now, before any
    -- queue item exists. See migration 0075: without it a bed mid-slice
    -- looks undispatched and can be sent - and printed - twice.
    bambu_slice_job_id              integer,
    -- Which PHYSICAL printer this bed was sent to. batches.machine_id is a
    -- machine_profiles id - a class shared by up to five units - so it cannot
    -- answer this. See migration 0077.
    fleet_machine_id                uuid REFERENCES machines (id) ON DELETE SET NULL,
    -- What actually happened on the printer, from BambuBuddy's archive - see
    -- migration 0068. print_outcome is null until a print resolves and is the
    -- idempotency key for the write that resolves it. The actual_* pair sits
    -- beside the planned figures above rather than overwriting them.
    archive_id                      integer,
    print_outcome                   varchar(16),
    print_started_at                timestamptz,
    print_finished_at               timestamptz,
    actual_print_time_minutes       integer,
    actual_filament_grams           numeric(10, 2)
);
CREATE UNIQUE INDEX uq_batches_batch_number ON batches (batch_number);
CREATE INDEX ix_batches_queue_item ON batches (queue_item_id) WHERE queue_item_id IS NOT NULL;
CREATE INDEX ix_batches_fleet_machine ON batches (fleet_machine_id) WHERE fleet_machine_id IS NOT NULL;
CREATE INDEX ix_batches_archive ON batches (archive_id) WHERE archive_id IS NOT NULL;
CREATE INDEX ix_batches_unsliced ON batches (created_at DESC) WHERE plate_sliced_at IS NULL;
CREATE INDEX ix_batches_created ON batches (created_at DESC, id DESC);
CREATE INDEX ix_batches_machine_status ON batches (machine_id, status);

ALTER TABLE production_jobs
    ADD CONSTRAINT fk_production_jobs_batch_id
    FOREIGN KEY (batch_id) REFERENCES batches (id) ON DELETE SET NULL;

CREATE TABLE filament_inventory (
    id                  uuid PRIMARY KEY,
    material            varchar(255) NOT NULL,
    colour              varchar(255),
    -- The swatch for `colour`, e.g. '#1A1A1A'. A name is what the planner keys
    -- on; the hex is what an operator recognises on a shelf. Null when the row
    -- was entered by hand rather than synced (see 0043).
    colour_hex          varchar(9),
    grams_available     numeric(10, 2) NOT NULL DEFAULT 0,
    reorder_level_grams numeric(10, 2) NOT NULL DEFAULT 0,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    -- Values for the shelf's custom columns, by column name (0141).
    extra               jsonb NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX uq_filament_material_colour
    ON filament_inventory (material, COALESCE(colour, ''));

-- What a colour NAME means to the printers that have to print it. See migration
-- 0074: an order says "BLUE", an AMS reports only a hex, and nothing else holds
-- both. A name accepts many hexes (thirteen printers do not agree on blue) with
-- exactly one primary - the swatch used for rendering and for the dialog.
--
-- Separate from filament_inventory.colour_hex on purpose: the spool sync
-- overwrites that column and deletes its row when the shelf stops reporting the
-- colour, either of which would silently discard an operator's confirmation.
CREATE TABLE colour_map (
    id           uuid PRIMARY KEY,
    colour_name  varchar(64) NOT NULL,
    hex          varchar(7) NOT NULL,
    is_primary   boolean NOT NULL DEFAULT false,
    note         text,
    confirmed_by varchar(255),
    confirmed_at timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_colour_map_pair
    ON colour_map (lower(trim(colour_name)), upper(hex));
CREATE UNIQUE INDEX uq_colour_map_primary
    ON colour_map (lower(trim(colour_name))) WHERE is_primary;

-- Everything on the shelf that is not filament: boxes, inserts, cards, tape.
-- Separate from filament_inventory because that table is keyed
-- (material, colour) and its grams are read by the planner, the colour resolver
-- and the reservation path - see migration 0067.
CREATE TABLE inventory_items (
    id         uuid PRIMARY KEY,
    name       varchar(255) NOT NULL,
    quantity   numeric(12, 3) NOT NULL DEFAULT 0,
    unit       varchar(32) NOT NULL,
    unit_price numeric(12, 2),
    -- 'bought' (it arrives from a supplier) or 'printed' (the shop makes it).
    -- A printed component is a part of a product that nobody personalises -
    -- the diya holder, the red heart, the box a lit plank sits in - and it is
    -- an inventory item rather than a design role because one is shared by
    -- every colourway and several products, while a role belongs to one.
    source     varchar(16) NOT NULL DEFAULT 'bought',
    -- What prints it, when it is printed here. A parameterised component names
    -- a .scad already in the registry; a fixed mesh carries its own file,
    -- because design_templates refuses anything but .scad.
    --
    -- Both are global, like this table. `designs` is brand scoped, so a link
    -- to one would let a shared shelf item point at another brand's file.
    template_key  varchar(64),
    model_file_id uuid REFERENCES file_assets (id) ON DELETE RESTRICT,
    -- Which Shopify product this component is a part of. A gid rather than a
    -- products(id) FK because the picker lists the LIVE catalogue, which is
    -- wider than the registry.
    shopify_product_gid varchar(64),
    -- Readable name for that product, snapshotted so the registry's component
    -- picker can say what each part belongs to without a live Shopify call.
    shopify_product_title varchar(255),
    -- 'shared' - one set of plates for every SKU, for a part that does not
    -- change with the colourway (the plank's red heart, identical on all
    -- twenty). 'per_sku' - one set each, for a part whose filament follows the
    -- variant (the Royal's diya cup). A shared plate is stored with sku = ''.
    plate_scope varchar(16) NOT NULL DEFAULT 'per_sku',
    -- How this piece is drawn in the assembled preview. NULL takes the colour
    -- the customer chose (the foot); a hex pins it (the cup, gold on every
    -- colourway). It describes the PICTURE, never the print.
    preview_colour varchar(7),
    preview_position integer NOT NULL DEFAULT 0,
    -- A stable handle a bill of materials points at, so a BOM line survives the
    -- shelf being renamed - see migration 0069. Nullable: a code is only needed
    -- once a part is actually used by a product.
    code       varchar(64),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    extra      jsonb NOT NULL DEFAULT '{}',
    CONSTRAINT ck_inventory_item_source CHECK (source IN ('bought', 'printed')),
    CONSTRAINT ck_inventory_item_plate_scope CHECK (plate_scope IN ('shared', 'per_sku')),
    CONSTRAINT ck_inventory_item_preview_colour CHECK (
        preview_colour IS NULL OR preview_colour ~ '^#[0-9A-Fa-f]{6}$'
    ),
    -- Shaped like ck_variant_design_target: a row naming both files is
    -- ambiguous about which one prints, and one naming neither claims to be
    -- made here with nothing to make it from.
    CONSTRAINT ck_inventory_item_made CHECK (
        (source = 'bought' AND template_key IS NULL AND model_file_id IS NULL)
        OR (source = 'printed' AND num_nonnulls(template_key, model_file_id) = 1)
    )
);
CREATE TABLE inventory_custom_columns (
    id         uuid PRIMARY KEY,
    shelf      varchar(16) NOT NULL CHECK (shelf IN ('filament', 'items')),
    name       varchar(64) NOT NULL,
    position   integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_inventory_custom_column
    ON inventory_custom_columns (shelf, lower(name));

CREATE UNIQUE INDEX uq_inventory_item_name
    ON inventory_items (lower(name));
CREATE UNIQUE INDEX uq_inventory_item_code
    ON inventory_items (lower(code)) WHERE code IS NOT NULL;

-- The physical printer fleet - one row per physical unit, live print-state.
-- Distinct from machine_profiles (the printer model/slicing profile).
CREATE TABLE machines (
    id                        uuid PRIMARY KEY,
    machine_id                varchar(64) NOT NULL UNIQUE,
    name                      varchar(120) NOT NULL DEFAULT 'Bambu H2C',
    image_url                 text,
    status                    varchar(16) NOT NULL DEFAULT 'idle'
                              CHECK (status IN ('idle', 'running', 'off', 'error')),
    filaments                 jsonb NOT NULL DEFAULT '[]',
    current_batch_id          uuid REFERENCES batches (id) ON DELETE SET NULL,
    current_layer             integer,
    total_layers              integer,
    batch_total_time_minutes  integer,
    print_started_at          timestamptz,
    total_waste_grams         numeric(10, 2) NOT NULL DEFAULT 0,
    -- Which slicing config (machine_profiles row) this physical unit runs. The
    -- scheduler resolves a batch's machine_id (a machine_profiles id) to a
    -- specific fleet machine by matching this column.
    machine_profile_id       uuid REFERENCES machine_profiles (id) ON DELETE SET NULL,
    -- HMS text from the printer explaining an 'error' status; null otherwise.
    status_reason            text,
    -- What the printer says is left on the plate it is running, and when it
    -- said it. Distinct from print_started_at/batch_total_time_minutes above,
    -- which record what Tensor ASKED this unit to run; these are what it
    -- reports. Readers fence on the observation time - a remaining time from an
    -- unreachable printer is a lie, not a smaller number. See migration 0076.
    remaining_minutes        integer,
    remaining_observed_at    timestamptz,
    -- What the printer is, as BambuBuddy reports it - see migration 0062.
    model                    varchar(64),
    location                 varchar(255),
    ip_address               varchar(64),
    nozzle_count             integer,
    -- What the fixed (external-spool) nozzle holds on a two-nozzle machine, and
    -- which extruder that is, 0-based. The colour is declared by an operator -
    -- an external spool has no RFID, so the printer reports it as 00000000 -
    -- while the index is synced from extruder_slots, where the fixed feed shows
    -- as ams_id 254. Both null on a single-nozzle machine. See migration 0084.
    fixed_nozzle_colour      varchar(16),
    fixed_nozzle_index       integer,
    created_at                timestamptz NOT NULL DEFAULT now(),
    updated_at                timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_machines_status ON machines (status);
CREATE INDEX ix_machines_current_batch ON machines (current_batch_id);
CREATE INDEX idx_machines_machine_profile_id ON machines (machine_profile_id);

CREATE TABLE production_job_assembly_checks (
    id                uuid PRIMARY KEY,
    job_id            uuid NOT NULL REFERENCES production_jobs (id) ON DELETE CASCADE,
    parts_combined    boolean NOT NULL DEFAULT false,
    hardware_attached boolean NOT NULL DEFAULT false,
    addons_attached   boolean NOT NULL DEFAULT false,
    fit_check_ok      boolean NOT NULL DEFAULT false,
    photo_file_id     uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    notes             varchar(1000),
    assembled_by      varchar(64) NOT NULL,
    assembled_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_assembly_checks_job_id ON production_job_assembly_checks (job_id);

CREATE TABLE production_job_finishing_checks (
    id                uuid PRIMARY KEY,
    job_id            uuid NOT NULL REFERENCES production_jobs (id) ON DELETE CASCADE,
    supports_removed  boolean NOT NULL DEFAULT false,
    sanded            boolean NOT NULL DEFAULT false,
    seams_cleaned     boolean NOT NULL DEFAULT false,
    surface_finish_ok boolean NOT NULL DEFAULT false,
    photo_file_id     uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    notes             varchar(1000),
    finished_by       varchar(64) NOT NULL,
    finished_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_finishing_checks_job_id ON production_job_finishing_checks (job_id);

CREATE TABLE production_job_qc_checks (
    id                      uuid PRIMARY KEY,
    job_id                  uuid NOT NULL REFERENCES production_jobs (id) ON DELETE CASCADE,
    correct_personalisation boolean NOT NULL DEFAULT false,
    correct_colour          boolean NOT NULL DEFAULT false,
    surface_finish_ok       boolean NOT NULL DEFAULT false,
    no_cracks               boolean NOT NULL DEFAULT false,
    no_layer_defects        boolean NOT NULL DEFAULT false,
    dimensions_ok           boolean NOT NULL DEFAULT false,
    assembly_fit_ok         boolean NOT NULL DEFAULT false,
    addons_working          boolean NOT NULL DEFAULT false,
    packaging_safe          boolean NOT NULL DEFAULT false,
    photo_file_id           uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    decision                varchar(16) NOT NULL,
    notes                   varchar(1000),
    inspected_by            varchar(64) NOT NULL,
    inspected_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_qc_checks_job_id ON production_job_qc_checks (job_id);

CREATE TABLE production_job_packaging_details (
    id                uuid PRIMARY KEY,
    job_id            uuid NOT NULL UNIQUE REFERENCES production_jobs (id) ON DELETE CASCADE,
    packaging_type    varchar(128) NOT NULL,
    addons            varchar(500),
    gift_message      varchar(500),
    fragile           boolean NOT NULL DEFAULT false,
    courier_partner   varchar(128),
    invoice_reference varchar(128),
    photo_file_id     uuid REFERENCES file_assets (id) ON DELETE SET NULL,
    packed_by         varchar(64) NOT NULL,
    packed_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE dispatch_orders (
    id              uuid PRIMARY KEY,
    order_id        uuid NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    carrier         varchar(100),
    tracking_number varchar(100),
    status          varchar(32) NOT NULL DEFAULT 'pending',
    dispatched_at   timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_dispatch_orders_order_id ON dispatch_orders (order_id);
CREATE INDEX ix_dispatch_orders_created ON dispatch_orders (created_at DESC, id DESC);

CREATE TABLE shopify_connections (
    id                      uuid PRIMARY KEY,
    shop_domain             varchar(255) NOT NULL,
    encrypted_access_token  text NOT NULL,
    scopes                  text,
    webhook_subscription_id varchar(255),
    is_active               boolean NOT NULL DEFAULT true,
    connected_at            timestamptz NOT NULL DEFAULT now(),
    disconnected_at         timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX ix_shopify_connections_active_domain
    ON shopify_connections (shop_domain) WHERE is_active;

ALTER TABLE orders
    ADD CONSTRAINT fk_orders_shop_connection_id
    FOREIGN KEY (shop_connection_id) REFERENCES shopify_connections (id) ON DELETE SET NULL;
CREATE UNIQUE INDEX uq_orders_shop_order_number
    ON orders (shop_connection_id, order_number);

-- Number minting for production_jobs.job_number and batches.batch_number (see
-- migration 0033). Sequences rather than random digits: uniqueness becomes
-- structural instead of probabilistic, and the unique indexes above can be
-- relied on rather than merely hoped for.
CREATE SEQUENCE production_job_number_seq START WITH 1000000;
CREATE SEQUENCE batch_number_seq START WITH 1000000;

-- One append-only stream per job (see migration 0035). seq orders events
-- written in the same transaction, which created_at alone cannot.
CREATE TABLE production_job_events (
    id             uuid PRIMARY KEY,
    job_id         uuid NOT NULL REFERENCES production_jobs (id) ON DELETE CASCADE,
    seq            bigserial NOT NULL,
    event_type     varchar(48) NOT NULL,
    stage          varchar(24),
    reason         varchar(64),
    comment        varchar(1000),
    actor_id       varchar(64) NOT NULL,
    batch_id       uuid REFERENCES batches (id) ON DELETE SET NULL,
    related_job_id uuid REFERENCES production_jobs (id) ON DELETE SET NULL,
    metadata       jsonb NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ix_job_events_job ON production_job_events (job_id, seq);
CREATE INDEX ix_job_events_type ON production_job_events (event_type);

-- The product registry: what a product IS, as against what happened to one.
-- See migration 0070. Product -> Option -> Variant -> (Design, BOM); a variant
-- is a COMBINATION of option values, never a product of its own.
CREATE TABLE products (
    id     uuid PRIMARY KEY,
    code   varchar(32)  NOT NULL,
    name   varchar(160) NOT NULL,
    -- 'generated' (Tensor renders it) or 'uploaded' (somebody supplies a 3MF).
    kind   varchar(16)  NOT NULL DEFAULT 'generated',
    status varchar(16)  NOT NULL DEFAULT 'active',
    notes  text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- The Shopify product this is, for order lines with no SKU (0142).
    shopify_product_id varchar(32)
);
CREATE INDEX ix_products_shopify_product_id
    ON products (shopify_product_id) WHERE shopify_product_id IS NOT NULL;
CREATE UNIQUE INDEX uq_products_code ON products (lower(code));

CREATE TABLE product_options (
    id         uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    code       varchar(32)  NOT NULL,
    label      varchar(80)  NOT NULL,
    position   integer      NOT NULL DEFAULT 0,
    created_at timestamptz  NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_product_option_code ON product_options (product_id, lower(code));

CREATE TABLE product_option_values (
    id        uuid PRIMARY KEY,
    option_id uuid NOT NULL REFERENCES product_options (id) ON DELETE CASCADE,
    code      varchar(48) NOT NULL,
    label     varchar(80) NOT NULL,
    position  integer     NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_product_option_value_code
    ON product_option_values (option_id, lower(code));

CREATE TABLE product_variants (
    id         uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    -- Nullable: nine live plank lines carry no SKU and are matched by name.
    sku        varchar(128),
    name       varchar(200) NOT NULL,
    status     varchar(16)  NOT NULL DEFAULT 'active',
    -- Whether this SKU's customer is asked to confirm their personalisation.
    -- False skips the link and the thirty-minute hold, so the job renders and
    -- batches straight away - see migration 0128.
    personalisation_link_enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz  NOT NULL DEFAULT now(),
    updated_at timestamptz  NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_product_variant_sku
    ON product_variants (lower(sku)) WHERE sku IS NOT NULL;
CREATE INDEX ix_product_variants_product ON product_variants (product_id);

CREATE TABLE product_variant_options (
    variant_id      uuid NOT NULL REFERENCES product_variants (id) ON DELETE CASCADE,
    option_value_id uuid NOT NULL REFERENCES product_option_values (id) ON DELETE CASCADE,
    PRIMARY KEY (variant_id, option_value_id)
);

CREATE TABLE variant_designs (
    id           uuid PRIMARY KEY,
    variant_id   uuid NOT NULL REFERENCES product_variants (id) ON DELETE CASCADE,
    -- 'body' is the product; 'base' is the light box it sits on.
    role         varchar(24) NOT NULL DEFAULT 'body',
    template_key varchar(64),
    design_id    uuid REFERENCES designs (id) ON DELETE SET NULL,
    version      integer     NOT NULL DEFAULT 1,
    status       varchar(16) NOT NULL DEFAULT 'active',
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT ck_variant_design_target CHECK (
        (template_key IS NOT NULL AND design_id IS NULL)
        OR (template_key IS NULL AND design_id IS NOT NULL)
    )
);
CREATE UNIQUE INDEX uq_variant_design_role
    ON variant_designs (variant_id, role) WHERE status = 'active';

CREATE TABLE variant_bom (
    id                uuid PRIMARY KEY,
    variant_id        uuid NOT NULL REFERENCES product_variants (id) ON DELETE CASCADE,
    -- RESTRICT: deleting a part products are built from must fail loudly.
    inventory_item_id uuid NOT NULL REFERENCES inventory_items (id) ON DELETE RESTRICT,
    quantity          numeric(12, 3) NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_variant_bom_item ON variant_bom (variant_id, inventory_item_id);

-- A bill of materials belonging to the PRODUCT, inherited by every variant
-- that does not declare one of its own.
--
-- variant_bom is right for a part only one colourway carries and wrong for
-- every part they all do: a red heart goes on every plank, and declared per
-- variant that is forty-four rows saying the same thing.
CREATE TABLE IF NOT EXISTS product_bom (
    id         uuid PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    inventory_item_id uuid NOT NULL REFERENCES inventory_items (id) ON DELETE RESTRICT,
    quantity   numeric(12, 3) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_product_bom_item
    ON product_bom (product_id, inventory_item_id);

-- The ready-made plate a printed component is replenished from, per machine
-- class. See migration 0118: pipeline_name, material and colour are recorded
-- because a sliced plate is only valid for what it was sliced with, and a
-- G-code file does not say so itself.
CREATE TABLE IF NOT EXISTS component_plates (
    id uuid PRIMARY KEY,
    inventory_item_id uuid NOT NULL REFERENCES inventory_items (id) ON DELETE CASCADE,
    -- The SKU this plate prints for. A sliced file has the filament baked into
    -- it, so a plate of purple cups is not a plate of red ones - three SKUs on
    -- three machine classes is nine files, not three.
    --
    -- The SKU STRING, like sku_slicer_pipelines and for migration 0085's
    -- reason: the SKUs on the floor run ahead of the registry, and a component
    -- may be declared for a product nobody has imported yet.
    sku varchar(128) NOT NULL DEFAULT '',
    machine_family varchar(16) NOT NULL,
    file_id uuid NOT NULL REFERENCES file_assets (id) ON DELETE RESTRICT,
    notes varchar(500),
    uploaded_by varchar(64) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_component_plate_sku_family
    ON component_plates (inventory_item_id, lower(sku), upper(machine_family));

-- Which order field feeds which OpenSCAD variable, per product - see migration
-- 0079. Product-level, because NAME_L is the same for every colour and a
-- per-variant mapping would be the same rows repeated with somewhere to
-- disagree. property_key is stored normalised, as normalisePropKey produces.
CREATE TABLE product_field_maps (
    id            uuid PRIMARY KEY,
    product_id    uuid NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    property_key  varchar(120) NOT NULL,
    scad_variable varchar(64)  NOT NULL,
    value_type    varchar(16)  NOT NULL DEFAULT 'string',
    -- Which design file this row feeds, matching variant_designs.role - see
    -- migration 0080. A product may print from more than one .scad, and a
    -- combo prints three.
    role          varchar(24)  NOT NULL DEFAULT 'body',
    -- Whether a missing answer holds the job. Required is right for a plank,
    -- where a blank name is scrap; wrong for a rose the customer left unnamed.
    required      boolean      NOT NULL DEFAULT true,
    -- A value that does not come from the order - see migration 0082. The
    -- plank needs OUT_X=200 to reach the product's finished size, and without
    -- it renders at its natural 377 mm: the wrong product, successfully.
    fixed_value   varchar(120),
    -- What to pass when the order does not answer an optional field - see
    -- migration 0112. Without it an unanswered heart count fell through to the
    -- template's own default of 1, and every plank sold without a heart option
    -- would have grown one.
    default_value varchar(120),
    -- How many characters this product's design fits here. NULL is the
    -- plank's twelve, which every product used to borrow - see migration
    -- 0127. The lotus holder's box takes about sixteen.
    max_runes     integer,
    -- NULL is the PRODUCT's mapping, which every colourway falls back to. A
    -- variant_id overrides it for that colourway alone, for a child SKU whose
    -- own .scad names the customer's text differently - see migration 0129.
    variant_id    uuid REFERENCES product_variants (id) ON DELETE CASCADE,
    position      integer      NOT NULL DEFAULT 0,
    created_at    timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT product_field_maps_value_type_check
        CHECK (value_type IN ('string', 'number', 'count')),
    -- One source or the other. A row that is half a mapping renders a model
    -- missing what it names, and exits 0.
    CONSTRAINT ck_product_field_map_source CHECK (
        fixed_value IS NOT NULL OR btrim(property_key) <> ''
    )
);
-- Both partial: a variant's rows must not collide with the product's on the
-- same variable, and an upsert against either has to repeat its WHERE clause
-- in ON CONFLICT or Postgres refuses with 42P10. See migration 0129.
CREATE UNIQUE INDEX uq_product_field_map_variable
    ON product_field_maps (product_id, role, lower(scad_variable))
    WHERE variant_id IS NULL;
CREATE UNIQUE INDEX uq_variant_field_map_variable
    ON product_field_maps (variant_id, role, lower(scad_variable))
    WHERE variant_id IS NOT NULL;
CREATE INDEX ix_product_field_maps_product
    ON product_field_maps (product_id, role, position);

-- Which BambuBuddy slicer pipeline a SKU prints with, per machine class - see
-- migration 0085. No row means the class default, which is how slicing behaved
-- before this table existed: the first pipeline whose target class matched the
-- printer's model. Keyed on the SKU string because that is what a job carries
-- and what the rule compares; the registry's variants do not hold the SKUs that
-- actually print. Many SKUs may name one pipeline, and the batching token is
-- built from the mapping so that those SKUs keep sharing a plate.
CREATE TABLE sku_slicer_pipelines (
    id             uuid PRIMARY KEY,
    -- Exactly one of sku and product_id. A product row is the default every
    -- one of its SKUs inherits; a SKU row overrides it for that colourway.
    sku            varchar(128),
    product_id     uuid REFERENCES products (id) ON DELETE CASCADE,
    -- The Shopify product every printing SKU sits under, whether or not the
    -- registry has caught up with it. An order line carries this id, so a job
    -- reaches its parent without asking Shopify anything.
    shopify_product_id varchar(64),
    machine_family varchar(16) NOT NULL,
    pipeline_id    integer NOT NULL,
    pipeline_name  varchar(200) NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT ck_sku_pipeline_target
        CHECK (num_nonnulls(sku, product_id, shopify_product_id) = 1)
);
CREATE UNIQUE INDEX uq_sku_pipeline_family
    ON sku_slicer_pipelines (lower(sku), upper(machine_family))
    WHERE sku IS NOT NULL;

CREATE UNIQUE INDEX uq_product_pipeline_family
    ON sku_slicer_pipelines (product_id, upper(machine_family))
    WHERE product_id IS NOT NULL;

CREATE UNIQUE INDEX uq_shopify_product_pipeline_family
    ON sku_slicer_pipelines (shopify_product_id, upper(machine_family))
    WHERE shopify_product_id IS NOT NULL;

-- An uploaded OpenSCAD template that overrides the embedded one - see migration
-- 0071. No rows means the binary's own templates are used, which is how this
-- behaved before the table existed.
CREATE TABLE design_templates (
    id           uuid PRIMARY KEY,
    template_key varchar(64) NOT NULL,
    file_id      uuid NOT NULL REFERENCES file_assets (id) ON DELETE RESTRICT,
    version      integer     NOT NULL DEFAULT 1,
    status       varchar(16) NOT NULL DEFAULT 'active',
    uploaded_by  varchar(64) NOT NULL,
    notes        varchar(500),
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_design_template_active
    ON design_templates (lower(template_key)) WHERE status = 'active';
CREATE INDEX ix_design_templates_key
    ON design_templates (lower(template_key), version DESC);

-- Bulk orders and the quotations they produce. Prices are snapshotted onto each
-- line: a quotation is a number somebody was given on a date. See migration
-- 0088 for the full reasoning.
CREATE TABLE bulk_orders (
    id              uuid PRIMARY KEY,
    quotation_number varchar(32) NOT NULL UNIQUE,
    brand_slug      text NOT NULL REFERENCES brands (slug) ON DELETE RESTRICT,
    customer_name   varchar(200) NOT NULL,
    customer_email  varchar(255),
    customer_phone  varchar(40),
    notes           text,
    order_date      date NOT NULL,
    valid_until     date,
    status          varchar(16) NOT NULL DEFAULT 'draft'
                    CHECK (status IN ('draft', 'sent', 'accepted', 'cancelled')),
    discount_percent numeric(5, 2) NOT NULL DEFAULT 0
                     CHECK (discount_percent >= 0 AND discount_percent <= 100),
    subtotal        numeric(12, 2) NOT NULL DEFAULT 0,
    discount_amount numeric(12, 2) NOT NULL DEFAULT 0,
    total           numeric(12, 2) NOT NULL DEFAULT 0,
    currency        varchar(8) NOT NULL DEFAULT 'INR',
    created_by      varchar(64),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    -- The code this order's production jobs are numbered from: OMPT gives
    -- OMPT-1, OMPT-2. Set at approval, unique across orders. LAST, because
    -- migration 0091 appends it. See that migration.
    job_code        varchar(16)
);
CREATE INDEX ix_bulk_orders_brand ON bulk_orders (brand_slug, created_at DESC);
CREATE UNIQUE INDEX uq_bulk_orders_job_code ON bulk_orders (upper(job_code)) WHERE job_code IS NOT NULL;

CREATE TABLE bulk_order_lines (
    id             uuid PRIMARY KEY,
    bulk_order_id  uuid NOT NULL REFERENCES bulk_orders (id) ON DELETE CASCADE,
    variant_id     uuid REFERENCES product_variants (id) ON DELETE SET NULL,
    sku            varchar(128) NOT NULL,
    product_name   varchar(300) NOT NULL,
    quantity       integer NOT NULL CHECK (quantity > 0),
    unit_price     numeric(12, 2) NOT NULL CHECK (unit_price >= 0),
    line_total     numeric(12, 2) NOT NULL CHECK (line_total >= 0),
    position       integer NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now(),
    -- The Shopify product this line belongs to, snapshotted. The workbook has
    -- one sheet per product, and a product is not a SKU. LAST, because
    -- migration 0090 appends it. See that migration for why.
    product_group  varchar(300) NOT NULL DEFAULT ''
);
CREATE INDEX ix_bulk_order_lines_order ON bulk_order_lines (bulk_order_id, position);

-- The coloured pieces one design file prints as.
--
-- Colour has never been configurable. The renderer runs every template twice -
-- PART="base" and PART="text" - paints the first white and the second whatever
-- the customer chose, and assembles the two into a 3MF. That is a plank
-- described in Go: exactly two pieces, the fixed one always white, and no way
-- to say that a rose's heart is red while its stem follows the order.
--
-- A row here is one piece of one product's design file. part_name is BOTH the
-- value passed as -D PART= and the object name in the reference 3MF the parts
-- were read from, deliberately: they have to agree for the render to produce
-- the piece at all, so storing them as one value removes the chance of a
-- mapping between them drifting.
--
-- colour_hex NULL means "whatever the customer chose", and that is why it is a
-- nullable colour rather than a colour plus a boolean: two columns can disagree
-- - fixed with no hex, or a hex that is ignored - and there is no state here
-- that needs them to.
--
-- Products with no rows keep the two-pass behaviour exactly. This is additive
-- in the same way the registry render path is: nothing printing today changes
-- until somebody configures it.
-- The model the CUSTOMER is shown, for a job whose picture is not a picture
-- of the file that prints.
--
-- A side table rather than a column on production_jobs, which is where it
-- naturally belongs, because that table is converted structurally between a
-- dozen generated row types across the codebase and one more column breaks
-- every one of them. The cost of the column is paid by code that has nothing
-- to do with previews; the cost of the table is one join, here.
CREATE TABLE IF NOT EXISTS job_preview_models (
    job_id     uuid PRIMARY KEY REFERENCES production_jobs (id) ON DELETE CASCADE,
    file_id    uuid NOT NULL REFERENCES file_assets (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS design_colour_parts (
    id         uuid PRIMARY KEY,
    product_id uuid        NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    role       varchar(24) NOT NULL DEFAULT 'body',
    part_name  varchar(64) NOT NULL,
    colour_hex varchar(7),
    position   integer     NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- NULL is the PRODUCT's scheme, used by every variant that does not
    -- declare one of its own. A variant_id is that variant's override, for a
    -- product whose palette is designed per colourway rather than being one
    -- fixed piece and one that follows the order.
    variant_id uuid REFERENCES product_variants (id) ON DELETE CASCADE,
    -- A piece only some orders have. The mirror's blue verified tick is drawn
    -- only when the order bought one, and `PART="tick"` on an order without
    -- writes no file at all - so without this the four-piece mirror would fail
    -- every order without one. A flag per piece, never a looser rule for all of
    -- them: every other piece still holds the job when it renders nothing,
    -- which is what catches a misspelled piece name.
    optional   boolean     NOT NULL DEFAULT false,
    -- Rejected at the boundary AND here: a colour that is not #RRGGBB reaches
    -- Write3MF, which refuses it, and a job fails at render time for a typo
    -- made in a form weeks earlier.
    CONSTRAINT ck_design_colour_part_hex CHECK (
        colour_hex IS NULL OR colour_hex ~ '^#[0-9A-Fa-f]{6}$'
    )
);

-- One row per piece per role. Case-insensitive because OpenSCAD string
-- comparison is not, and "Base" and "base" being two rows would render one
-- piece twice and the other never.
--
-- Two partial indexes rather than one over four columns: a NULL variant_id
-- does not collide in a plain unique index, so the product-level row would
-- stop being unique as soon as a variant declared the same piece.
CREATE UNIQUE INDEX IF NOT EXISTS uq_design_colour_part_product
    ON design_colour_parts (product_id, lower(role), lower(part_name))
    WHERE variant_id IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_design_colour_part_variant
    ON design_colour_parts (variant_id, lower(role), lower(part_name))
    WHERE variant_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_design_colour_parts_product
    ON design_colour_parts (product_id, role);

CREATE INDEX IF NOT EXISTS ix_design_colour_parts_variant
    ON design_colour_parts (variant_id, role)
    WHERE variant_id IS NOT NULL;

-- One row per abandoned checkout the win-back agent has rung, or tried to.
--
-- THE POINT OF THIS TABLE IS NOT TO CALL TWICE. The scheduler re-reads
-- Shopify's abandoned list every few minutes, and the same checkout is in every
-- read for as long as Shopify keeps it. Without a record of what has already
-- been dialled, a customer who left a basket this morning gets a phone call on
-- every tick for the next thirty days - which is not a bug anybody would catch
-- from a log line, but a person being harassed.
--
-- The unique index is the enforcement, not the SELECT above it: two scheduler
-- replicas can read the same list at the same moment and both decide to call.
-- The database is the only place that decision can be made once.
--
-- A failed attempt is recorded too, with its reason. The most likely failure
-- today is Sarvam answering 402 (no credit), and a row saying so is what tells
-- an operator why the shop's carts went unrung - rather than silence, which
-- looks identical to "nobody abandoned anything".

-- One row per abandoned checkout the win-back agent has rung, or tried to.
--
-- THE POINT OF THIS TABLE IS NOT TO CALL TWICE. The scheduler re-reads
-- Shopify's abandoned list every few minutes, and the same checkout is in every
-- read for as long as Shopify keeps it. Without a record of what has already
-- been dialled, a customer who left a basket this morning gets a phone call on
-- every tick for the next thirty days - which is not a bug anybody would catch
-- from a log line, but a person being harassed.
--
-- THE KEY IS THE PHONE NUMBER, NOT THE CHECKOUT. One call per person, ever.
-- A customer who abandons three carts in a fortnight is one person, and
-- deduplicating per checkout would ring them three times while every row
-- looked correct in isolation.
--
-- The unique index is the enforcement, not the SELECT above it: two scheduler
-- replicas can read the same list at the same moment and both decide to call.
-- The database is the only place that decision can be made once.
--
-- A failed attempt is recorded too, with its reason. The most likely failure
-- today is Sarvam answering 402 (no credit), and a row saying so is what tells
-- an operator why the shop's carts went unrung - rather than silence, which
-- looks identical to "nobody abandoned anything".
CREATE TABLE IF NOT EXISTS abandoned_checkout_calls (
    id              uuid PRIMARY KEY,
    brand_slug      varchar(64)  NOT NULL,
    -- Shopify's gid. The stable key; `name` is for people.
    checkout_id     varchar(128) NOT NULL,
    checkout_name   varchar(64)  NOT NULL,
    customer_name   varchar(120) NOT NULL DEFAULT '',
    -- E.164. Kept so an operator can see WHO was rung without going back to
    -- Shopify for a checkout it may since have dropped.
    phone           varchar(24)  NOT NULL,
    -- 'voice' | 'whatsapp'. Both fire at the same T+10 trigger and both
    -- claim per person, so the channel is part of the key - without it the
    -- first to claim silently cancels the second.
    channel         varchar(16)  NOT NULL DEFAULT 'voice',
    -- Sarvam's correlation key, null when the call never got placed.
    attempt_id      varchar(128),
    -- Sarvam's interaction id, which is what its transcript and recording are
    -- addressed by. Learned AFTER the call from the analytics API, never at
    -- dial time, so it is null until the log page has resolved it once.
    interaction_id  varchar(160),
    -- 'claimed' | 'placed' (voice) | 'sent' (whatsapp) | 'failed'
    status          varchar(16)  NOT NULL,
    -- Sarvam's own sentence on a refusal. Its errors name the thing to fix.
    detail          varchar(500),
    attempts        integer      NOT NULL DEFAULT 1,
    -- What was actually said, frozen at send time. The template copy lives at
    -- Meta and is edited there, so rendering the log from today's copy would
    -- redraw last week's messages in this week's words. Null on every voice
    -- row - a call has no text - and on every row written before 0099.
    message_body    text,
    -- The recovery link behind the button, whole and tappable. Separate from
    -- the body because Meta keeps button URLs out of the body text.
    message_link    text,
    -- The code minted for this one customer - see migration 0138. A win-back
    -- code reaches a checkout only by the customer following our link, so it
    -- is what makes a recovery provably ours rather than estimated.
    discount_code   varchar(64),
    last_attempt_at timestamptz  NOT NULL DEFAULT now(),
    created_at      timestamptz  NOT NULL DEFAULT now()
);

-- One contact per person per channel, per brand. See migration 0098 for why
-- the brand and the channel are both in the key.
CREATE UNIQUE INDEX IF NOT EXISTS uq_winback_contact_brand_phone_channel
    ON abandoned_checkout_calls (brand_slug, phone, channel);

CREATE INDEX IF NOT EXISTS ix_abandoned_checkout_calls_channel
    ON abandoned_checkout_calls (brand_slug, channel);

-- Not unique: the same person's later checkouts are recorded as skipped
-- against their own id, so the log can say WHY a cart was never rung.
CREATE INDEX IF NOT EXISTS ix_abandoned_checkout_calls_checkout
    ON abandoned_checkout_calls (checkout_id);

-- The scheduler's own read: "which of these have I already handled?"
CREATE INDEX IF NOT EXISTS ix_abandoned_checkout_calls_brand
    ON abandoned_checkout_calls (brand_slug, created_at DESC);

-- When the win-back scheduler started watching each store.
--
-- WITHOUT THIS, THE FIRST SWEEP IS A BACKLOG. Shopify's abandoned list is
-- everything from the last thirty days, so a worker starting for the first
-- time - or on a fresh deployment, or after the table was cleared - looks at
-- hundreds of carts that have been sitting there for weeks and starts dialling
-- them. Every one of those people abandoned a basket long ago and has heard
-- nothing since; a call now is a cold call, not a win-back.
--
-- So the first sweep for a brand records the moment it looked, and from then
-- on only checkouts created AFTER that moment are eligible. The backlog is
-- skipped once and forever, rather than skipped by a rule somebody can relax.
--
-- One row per brand, because stores are connected at different times and a
-- single global mark would silence a newly connected one.
CREATE TABLE IF NOT EXISTS winback_watermarks (
    brand_slug varchar(64)  PRIMARY KEY,
    -- Only checkouts created strictly after this are considered.
    watch_from timestamptz  NOT NULL,
    created_at timestamptz  NOT NULL DEFAULT now()
);

-- Credentials an admin can enter, per brand, per provider.
--
-- brand_connections holds ONE token - it was built for OAuth, where that is
-- all there is. A credential-based provider needs several values (a key, a
-- host, ids from somebody else's console), so they do not fit that shape and
-- should not be bent into it.
--
-- Key-value rather than a column per field. The alternative is a migration
-- every time a provider adds a setting, and the set of settings is exactly
-- the thing that keeps moving.
--
-- SECRETS ARE SEALED (internal/secretbox, AES-256-GCM), the same way Shopify's
-- access token is. is_secret says which, so the form knows to mask them.
CREATE TABLE IF NOT EXISTS integration_settings (
    brand_slug varchar(64)  NOT NULL REFERENCES brands (slug) ON DELETE CASCADE,
    provider   varchar(32)  NOT NULL,
    setting_key varchar(64) NOT NULL,
    -- Sealed when is_secret, plain otherwise.
    setting_value text      NOT NULL,
    is_secret  boolean      NOT NULL DEFAULT false,
    updated_by varchar(64),
    updated_at timestamptz  NOT NULL DEFAULT now(),
    PRIMARY KEY (brand_slug, provider, setting_key)
);

CREATE INDEX IF NOT EXISTS ix_integration_settings_provider
    ON integration_settings (brand_slug, provider);

-- One personalisation link per ORDER. Keyed on the order and never on the
-- phone: a returning customer's second order must get its own link, and the
-- win-back ledger's one-contact-per-person-forever key would silently refuse
-- it. The unique order_id is also what makes a re-import safe.
CREATE TABLE IF NOT EXISTS personalisation_links (
    id           uuid PRIMARY KEY,
    brand_slug   varchar(64) NOT NULL,
    order_id     uuid NOT NULL UNIQUE REFERENCES orders(id) ON DELETE CASCADE,
    -- SHA-256 of a 32-byte random token; the raw token is never stored.
    token_hash   varchar(64) NOT NULL UNIQUE,
    -- The same token sealed with TOKEN_ENCRYPTION_KEY, so the floor can hand
    -- a customer back the page they are describing on the phone. NULLED the
    -- moment the window closes: the hash outlives the link and this must not.
    token_sealed text,
    phone        varchar(24) NOT NULL DEFAULT '',
    -- 'pending' | 'sent' | 'opened' | 'confirmed' | 'expired' | 'failed'
    status       varchar(16) NOT NULL,
    -- The countdown runs from issue. One instant for both the sweep and the
    -- timer on the page, so they cannot disagree.
    issued_at    timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    sent_at      timestamptz,
    opened_at    timestamptz,
    confirmed_at timestamptz,
    message_id   varchar(160),
    detail       varchar(500),
    -- What was actually sent, frozen at send time - see migration 0104. The
    -- name because the reader's own configuration is not evidence of which
    -- template this send used; the body because the copy lives at Meta and is
    -- edited there.
    template_name varchar(160),
    message_body  text,
    button_count  smallint,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_personalisation_links_brand_status
    ON personalisation_links (brand_slug, status);

CREATE INDEX IF NOT EXISTS ix_personalisation_links_expiry
    ON personalisation_links (expires_at)
    WHERE status IN ('sent', 'opened');

-- When this brand started asking customers, so switching the feature on does
-- not message a month of past orders.
CREATE TABLE IF NOT EXISTS personalisation_watermarks (
    brand_slug varchar(64) PRIMARY KEY,
    watch_from timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- 0106: WhatsApp bot, confirmations and inbox
-- The WhatsApp menu bot, the personalisation confirmation and the inbox.
--
-- One conversation per (brand, customer number). The bot's state machine is
-- pure; this row is where its state lives between messages, and the inbox reads
-- the same row for its chat list.
CREATE TABLE IF NOT EXISTS whatsapp_conversations (
    brand_slug           varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    wa_id                varchar(32) NOT NULL,
    profile_name         varchar(255) NOT NULL DEFAULT '',
    state                varchar(32) NOT NULL DEFAULT 'idle',
    context              jsonb NOT NULL DEFAULT '{}',
    last_customer_at     timestamptz,
    last_staff_at        timestamptz,
    human_since          timestamptz,
    opted_out            boolean NOT NULL DEFAULT false,
    last_message_at      timestamptz,
    last_message_preview text NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (brand_slug, wa_id)
);
CREATE INDEX IF NOT EXISTS ix_whatsapp_conversations_recent
    ON whatsapp_conversations (brand_slug, last_message_at DESC);

-- Every message in either direction. direction is 'in' (customer), 'out'
-- (bot or an inbox reply; sent_by says which) or 'echo' (staff, from the
-- WhatsApp Business app). wa_message_id is Meta's wamid and dedupes webhook
-- retries. Holds personal data: purged after 180 days.
CREATE TABLE IF NOT EXISTS whatsapp_messages (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    brand_slug    varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    wa_id         varchar(32) NOT NULL,
    wa_message_id varchar(128) NOT NULL UNIQUE,
    direction     varchar(8) NOT NULL,
    kind          varchar(32) NOT NULL,
    body          text NOT NULL DEFAULT '',
    status        varchar(16) NOT NULL DEFAULT '',
    error_code    integer,
    sent_by       varchar(64),
    -- The attachment, if any - see migration 0107. media_status is
    -- '' | pending | stored | failed; media_id is kept after the download
    -- because it is the only handle that can fetch those bytes again.
    media_id        varchar(256) NOT NULL DEFAULT '',
    media_mime_type varchar(127) NOT NULL DEFAULT '',
    media_sha256    varchar(64)  NOT NULL DEFAULT '',
    media_status    varchar(16)  NOT NULL DEFAULT '',
    media_error     text         NOT NULL DEFAULT '',
    file_asset_id   uuid REFERENCES file_assets(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_whatsapp_messages_media_pending
    ON whatsapp_messages (created_at) WHERE media_status = 'pending';
CREATE INDEX IF NOT EXISTS ix_whatsapp_messages_thread
    ON whatsapp_messages (brand_slug, wa_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_whatsapp_messages_created_at
    ON whatsapp_messages (created_at);

-- One personalisation confirmation per order. status moves pending -> sent ->
-- reminded -> confirmed | change_requested | auto_confirmed | unreachable, and
-- the outcome is written to Shopify as an order tag.
CREATE TABLE IF NOT EXISTS order_confirmations (
    order_id      uuid PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    brand_slug    varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    order_number  varchar(64) NOT NULL,
    shopify_gid   varchar(64) NOT NULL,
    wa_id         varchar(32) NOT NULL,
    first_name    varchar(255) NOT NULL DEFAULT '',
    summary       text NOT NULL,
    status        varchar(24) NOT NULL DEFAULT 'pending',
    wa_message_id varchar(128),
    change_text   text,
    sent_at       timestamptz,
    responded_at  timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_order_confirmations_wa_message_id
    ON order_confirmations (wa_message_id);

-- When confirmations were switched on for a brand. Orders placed before it are
-- never messaged, so turning the feature on does not text every past customer.
-- Its own row rather than the setting's updated_at, which moves every time an
-- admin saves the integration form.
CREATE TABLE IF NOT EXISTS whatsapp_brand_state (
    brand_slug          varchar(64) PRIMARY KEY REFERENCES brands(slug) ON DELETE CASCADE,
    confirmations_since timestamptz NOT NULL DEFAULT now()
);

-- 0110: damage links. Tapping "Damage concern" mints one of these and the bot
-- sends its URL; the customer fills in a web form instead of a conversation.
-- Same shape and same reasoning as personalisation_links: the URL is the whole
-- credential, so only its hash is stored. Keyed on the PHONE, not an order -
-- the form is where the order number is learnt.
CREATE TABLE IF NOT EXISTS damage_links (
    id          uuid PRIMARY KEY,
    brand_slug  varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    wa_id       varchar(32) NOT NULL,
    token_hash  varchar(64) NOT NULL UNIQUE,
    status      varchar(16) NOT NULL,
    issued_at   timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    sent_at     timestamptz,
    opened_at   timestamptz,
    submitted_at timestamptz,
    message_id  varchar(160),
    detail      varchar(500),
    created_at  timestamptz NOT NULL DEFAULT now()
);
-- One live link per person: a second tap resends the one they already hold.
CREATE UNIQUE INDEX IF NOT EXISTS ux_damage_links_live
    ON damage_links (brand_slug, wa_id)
    WHERE status IN ('sent', 'opened');
CREATE INDEX IF NOT EXISTS ix_damage_links_expiry
    ON damage_links (expires_at)
    WHERE status IN ('pending', 'sent', 'opened');

-- The uploaded files, by LINK: they arrive before the report is submitted, so
-- there is nothing else to hang them on. file_assets has no brand_slug, so
-- brand ownership runs through the link and never through a client-sent id.
CREATE TABLE IF NOT EXISTS damage_files (
    link_id    uuid NOT NULL REFERENCES damage_links(id) ON DELETE CASCADE,
    file_id    uuid NOT NULL REFERENCES file_assets(id) ON DELETE CASCADE,
    position   integer NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (link_id, file_id)
);

-- 0108: damage reports. One row per damage form a customer submitted. The
-- order number is whatever they typed, so order_id is best effort and the
-- Shopify GID is usually empty - there is no live lookup on this path. The
-- photographs hang off the LINK (damage_files), reached through link_id.
CREATE TABLE IF NOT EXISTS damage_reports (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    brand_slug        varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    wa_id             varchar(32) NOT NULL,
    shopify_order_gid varchar(64) NOT NULL DEFAULT '',
    order_number      varchar(64) NOT NULL,
    order_id          uuid REFERENCES orders(id) ON DELETE SET NULL,
    customer_name     varchar(255) NOT NULL DEFAULT '',
    photo_count       integer NOT NULL DEFAULT 0,
    status            varchar(16) NOT NULL DEFAULT 'new',
    resolution_note   text NOT NULL DEFAULT '',
    -- 0110: nullable and no longer unique. It identified the message that
    -- closed the old conversational flow; a report filed from the form has no
    -- wamid at all, and link_id is what dedupes now.
    wa_message_id     varchar(128),
    link_id           uuid REFERENCES damage_links(id) ON DELETE SET NULL,
    reported_at       timestamptz NOT NULL DEFAULT now(),
    status_changed_at timestamptz,
    status_changed_by varchar(64),
    -- What the shop decided and how far the reverse negotiation has got - see
    -- migrations 0113 and 0130, and internal/damage. Both are CHECKed to a
    -- closed set there: reprint/reverse/closed, and ''/offered/
    -- payment_claimed/paid/pickup_booked.
    resolution_kind       varchar(16) NOT NULL DEFAULT '',
    reverse_state         varchar(24) NOT NULL DEFAULT '',
    offered_at            timestamptz,
    -- Vestigial since 0130. The ask and the QR became one message, so there
    -- is no separate agreement to stamp; kept because dropping a column to
    -- reclaim nothing is how a restore stops matching a backup.
    agreed_at             timestamptz,
    payment_claimed_at    timestamptz,
    payment_confirmed_at  timestamptz,
    payment_confirmed_by  varchar(64),
    pickup_booked_at      timestamptz,
    pickup_booked_by      varchar(64),
    payment_proof_file_id uuid REFERENCES file_assets(id) ON DELETE SET NULL,
    pickup_waybill        varchar(40) NOT NULL DEFAULT '',
    -- The furthest step this report has reached - see migration 0114. A copy
    -- of the last damage_stages row, denormalised so the board needs no join.
    stage                 varchar(32) NOT NULL DEFAULT 'reported',
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_damage_reports_queue
    ON damage_reports (brand_slug, status, reported_at DESC);

-- Every step a damaged order passed through - see migration 0114. Append-only:
-- a failed attempt stays when a retry succeeds, because "the courier refused
-- us twice" is what somebody needs to know later.
CREATE TABLE damage_stages (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    report_id  uuid NOT NULL REFERENCES damage_reports(id) ON DELETE CASCADE,
    stage      varchar(32) NOT NULL,
    state      varchar(16) NOT NULL,
    detail     text NOT NULL DEFAULT '',
    actor      varchar(64),
    at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_damage_stages_report
    ON damage_stages (report_id, at);
CREATE INDEX IF NOT EXISTS ix_damage_reports_order
    ON damage_reports (order_id) WHERE order_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS ux_damage_reports_link
    ON damage_reports (link_id) WHERE link_id IS NOT NULL;


-- 0111: the bot as a tree, replacing 0109's flat word overlay. A node is a
-- message with options under it; an option carries an ACTION, so "Explore
-- products opens the website" is a row rather than a case in a switch. Three
-- actions stay in code - damage, track, team - because each changes the
-- conversation's state, which belongs to the pure state machine; their
-- option ids are reserved so it still recognises them.
-- The shop's own wording for the bot's one-off messages - the lines it
-- composes itself rather than the menu tree above. An overlay: a row REPLACES
-- the constant in the binary, and no row means the binary's wording is used,
-- so deleting a row undoes a bad edit without a deploy. See 0131.
CREATE TABLE IF NOT EXISTS whatsapp_bot_messages (
    brand_slug  varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    message_key varchar(64) NOT NULL,
    body        text NOT NULL,
    updated_by  text,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (brand_slug, message_key)
);

CREATE TABLE IF NOT EXISTS whatsapp_bot_nodes (
    brand_slug  varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    node_key    varchar(64) NOT NULL,
    -- 'buttons' (Meta allows at most 3) or 'list' (at most 10 rows behind
    -- one button). A fourth button is not something WhatsApp can send.
    kind        varchar(16) NOT NULL DEFAULT 'buttons',
    body        text NOT NULL DEFAULT '',
    list_button varchar(24) NOT NULL DEFAULT '',
    position    integer NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (brand_slug, node_key)
);

CREATE TABLE IF NOT EXISTS whatsapp_bot_options (
    brand_slug  varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    node_key    varchar(64) NOT NULL,
    option_key  varchar(64) NOT NULL,
    title       varchar(64) NOT NULL DEFAULT '',
    description varchar(96) NOT NULL DEFAULT '',
    -- 'answer' | 'open' | 'url' | 'damage' | 'track' | 'team'
    action      varchar(16) NOT NULL DEFAULT 'answer',
    answer      text NOT NULL DEFAULT '',
    -- A node key for 'open', a web address for 'url'.
    target      varchar(500) NOT NULL DEFAULT '',
    button_label varchar(24) NOT NULL DEFAULT '',
    position    integer NOT NULL DEFAULT 0,
    enabled     boolean NOT NULL DEFAULT true,
    updated_by  varchar(64),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (brand_slug, node_key, option_key),
    FOREIGN KEY (brand_slug, node_key)
        REFERENCES whatsapp_bot_nodes (brand_slug, node_key) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS ix_whatsapp_bot_options_order
    ON whatsapp_bot_options (brand_slug, node_key, position);

-- The daily sales register's recipients and send history. See migration 0132.
CREATE TABLE IF NOT EXISTS accounts_report_settings (
    brand_slug   varchar(64) PRIMARY KEY REFERENCES brands(slug) ON DELETE CASCADE,
    enabled      boolean NOT NULL DEFAULT false,
    to_addresses  text[] NOT NULL DEFAULT '{}',
    cc_addresses  text[] NOT NULL DEFAULT '{}',
    bcc_addresses text[] NOT NULL DEFAULT '{}',
    gst_percent  numeric(5, 2) NOT NULL DEFAULT 18.00,
    seller_state varchar(64) NOT NULL DEFAULT 'Maharashtra',
    last_window_end timestamptz,
    last_sent_at    timestamptz,
    last_row_count  integer,
    last_error      text,
    updated_by   text,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- Every register that has gone out, and every one that failed trying - see
-- migration 0136. The settings row above keeps only the LAST of each, which
-- cannot answer "send me Tuesday's file" or "why did Thursday not arrive".
CREATE TABLE IF NOT EXISTS accounts_report_runs (
    id            uuid PRIMARY KEY,
    brand_slug    varchar(64) NOT NULL REFERENCES brands(slug) ON DELETE CASCADE,
    window_start  timestamptz NOT NULL,
    window_end    timestamptz NOT NULL,
    sent_at       timestamptz NOT NULL DEFAULT now(),
    status        varchar(16) NOT NULL,
    detail        text,
    row_count     integer     NOT NULL DEFAULT 0,
    order_count   integer     NOT NULL DEFAULT 0,
    to_addresses  text[]      NOT NULL DEFAULT '{}',
    cc_addresses  text[]      NOT NULL DEFAULT '{}',
    bcc_addresses text[]      NOT NULL DEFAULT '{}',
    file_id       uuid        REFERENCES file_assets(id) ON DELETE SET NULL,
    source        varchar(16) NOT NULL DEFAULT 'scheduled',
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_accounts_report_runs_brand
    ON accounts_report_runs (brand_slug, window_end DESC);

-- What survives a day being deleted - see migration 0137. The shop keeps
-- thirty days of orders, jobs and batches; this is the rollup that stays so
-- that deleting them does not mean the month never happened.
CREATE TABLE IF NOT EXISTS retention_day_summaries (
    id             uuid PRIMARY KEY,
    brand_slug     varchar(64) NOT NULL,
    window_end     timestamptz NOT NULL,
    orders         integer NOT NULL DEFAULT 0,
    line_items     integer NOT NULL DEFAULT 0,
    revenue        numeric(14, 2) NOT NULL DEFAULT 0,
    currency       varchar(8) NOT NULL DEFAULT 'INR',
    jobs_completed integer NOT NULL DEFAULT 0,
    jobs_failed    integer NOT NULL DEFAULT 0,
    units          integer NOT NULL DEFAULT 0,
    batches        integer NOT NULL DEFAULT 0,
    deleted_at     timestamptz,
    deleted_orders integer NOT NULL DEFAULT 0,
    deleted_jobs   integer NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (brand_slug, window_end)
);

CREATE INDEX IF NOT EXISTS ix_retention_summaries_brand
    ON retention_day_summaries (brand_slug, window_end DESC);

CREATE INDEX IF NOT EXISTS ix_orders_created_at ON orders (created_at);

-- Which heading a design file is filed under on the Designs tab. A LABEL, and
-- nothing else reads it - see migration 0134. Keyed on the template key rather
-- than a design_templates row because that table is versioned and the embedded
-- templates have no row at all.
CREATE TABLE IF NOT EXISTS design_template_sections (
    template_key varchar(64) PRIMARY KEY,
    section      varchar(32) NOT NULL,
    updated_by   varchar(64) NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- A design file that states its own colours - see migration 0135. Its pieces
-- and their colours are read from the file's own <PIECE>_COLOR declarations
-- rather than configured per SKU. Presence is the flag; keyed on the template
-- key because design_templates is versioned and embedded templates have no row.
CREATE TABLE IF NOT EXISTS design_template_self_colour (
    template_key varchar(64) PRIMARY KEY,
    updated_by   varchar(64) NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_production_jobs_sku_lower
    ON production_jobs (lower(sku));

-- The things a product prints, named before any file exists. Mirrors
-- migration 0139; see it for why a part is no longer only derived.
CREATE TABLE IF NOT EXISTS product_parts (
    id          uuid PRIMARY KEY,
    product_id  uuid NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    role        varchar(64) NOT NULL,
    per_variant boolean NOT NULL DEFAULT true,
    position    integer NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_product_parts_role
    ON product_parts (product_id, lower(role));

-- Background print-file builds for Product Creation (0143).
CREATE TABLE product_creation_builds (
    id           uuid PRIMARY KEY,
    brand_slug   varchar(64)  NOT NULL,
    order_number varchar(64)  NOT NULL,
    product      varchar(32)  NOT NULL,
    variant      varchar(32)  NOT NULL DEFAULT '',
    status       varchar(16)  NOT NULL DEFAULT 'queued'
                 CHECK (status IN ('queued', 'building', 'done', 'failed')),
    storage_key  text,
    filename     varchar(200),
    error        text,
    requested_by varchar(64)  NOT NULL DEFAULT '',
    created_at   timestamptz  NOT NULL DEFAULT now(),
    updated_at   timestamptz  NOT NULL DEFAULT now(),
    -- 0147: a manual build's line (SKU + typed values); NULL for an order's build.
    manual_line  jsonb
);
CREATE INDEX ix_product_creation_builds_lookup
    ON product_creation_builds (brand_slug, product, lower(order_number), created_at DESC);

-- Tensor's own copy of a pipeline's slicer presets, plus overrides (0144).
CREATE TABLE slicing_profiles (
    id                   uuid PRIMARY KEY,
    bambu_pipeline_id    integer,
    name                 varchar(200) NOT NULL,
    machine_family       varchar(16)  NOT NULL,
    printer_preset_name  varchar(200) NOT NULL,
    printer_preset       jsonb        NOT NULL,
    process_preset_name  varchar(200) NOT NULL,
    process_preset       jsonb        NOT NULL,
    filament_preset_name varchar(200) NOT NULL,
    filament_preset      jsonb        NOT NULL,
    overrides            jsonb        NOT NULL DEFAULT '{}'::jsonb,
    version              integer      NOT NULL DEFAULT 1,
    imported_at          timestamptz,
    updated_by           varchar(64)  NOT NULL DEFAULT '',
    created_at           timestamptz  NOT NULL DEFAULT now(),
    updated_at           timestamptz  NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_slicing_profiles_pipeline
    ON slicing_profiles (bambu_pipeline_id) WHERE bambu_pipeline_id IS NOT NULL;

CREATE TABLE design_fonts (
    id           uuid PRIMARY KEY,
    families     text[] NOT NULL,
    style        varchar(128) NOT NULL DEFAULT '',
    filename     varchar(255) NOT NULL,
    storage_key  varchar(512) NOT NULL,
    sha256       char(64) NOT NULL,
    size_bytes   bigint NOT NULL,
    uploaded_by  varchar(255) NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT design_fonts_families_not_empty CHECK (cardinality(families) > 0)
);

CREATE UNIQUE INDEX uq_design_fonts_sha256 ON design_fonts (sha256);
CREATE INDEX ix_design_fonts_families ON design_fonts USING gin (families);

-- 0146: the size a product's customer photo prints at (Custom Photo sheets).
CREATE TABLE IF NOT EXISTS product_photo_sizes (
    id          uuid PRIMARY KEY,
    product_id  uuid NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    width_mm    double precision NOT NULL,
    height_mm   double precision NOT NULL,
    shape       varchar(8) NOT NULL DEFAULT 'rect',
    when_field  varchar(64) NOT NULL DEFAULT '',
    when_value  varchar(128) NOT NULL DEFAULT '',
    position    integer NOT NULL DEFAULT 0,
    updated_by  varchar(255) NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT product_photo_sizes_positive CHECK (width_mm > 0 AND height_mm > 0),
    CONSTRAINT product_photo_sizes_shape CHECK (shape IN ('rect', 'circle'))
);
CREATE INDEX IF NOT EXISTS ix_product_photo_sizes_product ON product_photo_sizes (product_id, position);

CREATE TABLE IF NOT EXISTS product_photo_samples (
    product_id   uuid PRIMARY KEY REFERENCES products (id) ON DELETE CASCADE,
    filename     varchar(255) NOT NULL,
    storage_key  varchar(512) NOT NULL,
    size_bytes   bigint NOT NULL,
    uploaded_by  varchar(255) NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- The Assistant chat (0149). Rows are private to user_id.
CREATE TABLE assistant_conversations (
    id          uuid PRIMARY KEY,
    user_id     varchar(64)  NOT NULL,
    brand_slug  varchar(64)  NOT NULL,
    title       varchar(200) NOT NULL DEFAULT 'New chat',
    created_at  timestamptz  NOT NULL DEFAULT now(),
    updated_at  timestamptz  NOT NULL DEFAULT now(),
    deleted_at  timestamptz
);

CREATE TABLE assistant_messages (
    id              uuid PRIMARY KEY,
    conversation_id uuid         NOT NULL REFERENCES assistant_conversations (id) ON DELETE CASCADE,
    seq             integer      NOT NULL,
    role            varchar(16)  NOT NULL CHECK (role IN ('user', 'assistant')),
    content         jsonb        NOT NULL,
    tool_calls      jsonb        NOT NULL DEFAULT '[]',
    tokens_in       integer,
    tokens_out      integer,
    created_at      timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (conversation_id, seq)
);
