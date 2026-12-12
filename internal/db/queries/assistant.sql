-- The Assistant chat: conversations, their messages, and the read-only
-- lookups its tools make. Every conversation query filters on user_id - a chat
-- is private to the person who started it.

-- name: CreateAssistantConversation :one
INSERT INTO assistant_conversations (id, user_id, brand_slug, title)
VALUES (sqlc.arg('id'), sqlc.arg('user_id'), sqlc.arg('brand_slug'), sqlc.arg('title'))
RETURNING id, user_id, brand_slug, title, created_at, updated_at;

-- name: ListAssistantConversations :many
SELECT id, brand_slug, title, created_at, updated_at
FROM assistant_conversations
WHERE user_id = sqlc.arg('user_id') AND deleted_at IS NULL
ORDER BY updated_at DESC
LIMIT 200;

-- name: GetAssistantConversation :one
SELECT id, user_id, brand_slug, title, created_at, updated_at
FROM assistant_conversations
WHERE id = sqlc.arg('id') AND user_id = sqlc.arg('user_id') AND deleted_at IS NULL;

-- name: RenameAssistantConversation :execrows
UPDATE assistant_conversations
SET title = sqlc.arg('title'), updated_at = now()
WHERE id = sqlc.arg('id') AND user_id = sqlc.arg('user_id') AND deleted_at IS NULL;

-- name: DeleteAssistantConversation :execrows
UPDATE assistant_conversations
SET deleted_at = now()
WHERE id = sqlc.arg('id') AND user_id = sqlc.arg('user_id') AND deleted_at IS NULL;

-- name: TouchAssistantConversation :exec
UPDATE assistant_conversations SET updated_at = now() WHERE id = sqlc.arg('id');

-- name: ListAssistantMessages :many
SELECT id, seq, role, content, tool_calls, created_at
FROM assistant_messages
WHERE conversation_id = sqlc.arg('conversation_id')
ORDER BY seq ASC;

-- name: InsertAssistantMessage :exec
INSERT INTO assistant_messages
    (id, conversation_id, seq, role, content, tool_calls, tokens_in, tokens_out)
VALUES (sqlc.arg('id'), sqlc.arg('conversation_id'),
        (SELECT coalesce(max(seq), 0) + 1 FROM assistant_messages
         WHERE conversation_id = sqlc.arg('conversation_id')),
        sqlc.arg('role'), sqlc.arg('content'), sqlc.arg('tool_calls'),
        sqlc.narg('tokens_in'), sqlc.narg('tokens_out'));

-- name: AssistantFindOrders :many
-- An order by its number (any part of it: "117423" finds "T3DPS-117423") or
-- by the customer's name.
SELECT id, order_number, brand_slug, customer_name, status, financial_status,
       fulfillment_status, delivery_status, total_price, currency, placed_at,
       imported_at, job_creation_error, line_items
FROM orders
WHERE order_number ILIKE '%' || sqlc.arg('query')::text || '%'
   OR customer_name ILIKE '%' || sqlc.arg('query')::text || '%'
ORDER BY coalesce(placed_at, imported_at) DESC
LIMIT 5;

-- name: AssistantJobsForOrder :many
SELECT j.id, j.job_number, j.description, j.sku, j.product_name, j.quantity,
       j.status, j.assembly_status, j.finishing_status, j.qc_status,
       j.packaging_status, j.personalisation_status, j.held, j.model_error,
       j.issue_reason, j.colour, j.material, b.batch_number,
       b.status AS batch_status
FROM production_jobs j
LEFT JOIN batches b ON b.id = j.batch_id
WHERE j.order_id = sqlc.arg('order_id')
ORDER BY j.job_number;

-- name: AssistantFindJobs :many
-- A job by any part of its number: "110203" finds "JOB-110203-1".
SELECT j.id, j.job_number, j.description, j.sku, j.product_name, j.quantity,
       j.status, j.assembly_status, j.finishing_status, j.qc_status,
       j.packaging_status, j.personalisation_status, j.held, j.model_error,
       j.model_error_at, j.issue_reason, j.colour, j.material,
       j.updated_at, o.order_number, b.batch_number, b.status AS batch_status,
       b.print_error AS batch_print_error, b.plate_slice_error AS batch_slice_error
FROM production_jobs j
LEFT JOIN orders o ON o.id = j.order_id
LEFT JOIN batches b ON b.id = j.batch_id
WHERE j.job_number ILIKE '%' || sqlc.arg('query')::text || '%'
ORDER BY j.job_number
LIMIT 10;

-- name: AssistantJobFailures :many
SELECT stage, reason, notes, created_by, created_at
FROM production_job_failures
WHERE job_id = sqlc.arg('job_id')
ORDER BY created_at DESC
LIMIT 10;

-- name: AssistantJobRecentEvents :many
SELECT event_type, stage, reason, comment, created_at
FROM production_job_events
WHERE job_id = sqlc.arg('job_id')
ORDER BY seq DESC
LIMIT 15;

-- name: AssistantFindBatches :many
SELECT b.id, b.batch_number, b.status, b.units_per_bed, b.machine_family,
       b.total_print_time_minutes, b.total_filament_grams, b.plate_slice_error,
       b.print_error, b.print_outcome, b.print_started_at, b.print_finished_at,
       b.created_at, m.name AS machine_name
FROM batches b
LEFT JOIN machines m ON m.id = b.fleet_machine_id
WHERE b.batch_number ILIKE '%' || sqlc.arg('query')::text || '%'
ORDER BY b.created_at DESC
LIMIT 5;

-- name: AssistantJobsInBatch :many
SELECT j.job_number, j.product_name, j.sku, j.quantity, j.status,
       o.order_number
FROM production_jobs j
LEFT JOIN orders o ON o.id = j.order_id
WHERE j.batch_id = sqlc.arg('batch_id')
ORDER BY j.job_number
LIMIT 50;

-- name: AssistantRecentBatches :many
-- The newest batches, optionally only one status ('' means any).
SELECT b.batch_number, b.status, b.units_per_bed, b.total_print_time_minutes,
       b.print_error, b.created_at, m.name AS machine_name
FROM batches b
LEFT JOIN machines m ON m.id = b.fleet_machine_id
WHERE sqlc.arg('status')::text = '' OR b.status = sqlc.arg('status')::text
ORDER BY b.created_at DESC
LIMIT 25;

-- name: AssistantMachines :many
SELECT m.name, m.model, m.status, m.status_reason, m.remaining_minutes,
       m.current_layer, m.total_layers, b.batch_number AS current_batch
FROM machines m
LEFT JOIN batches b ON b.id = m.current_batch_id
ORDER BY m.name;

-- name: AssistantRecoveryContactCounts :many
-- Calls and WhatsApp messages the win-back agent made to abandoned checkouts,
-- counted by channel and outcome over a time window. Counted in the database:
-- the call-log list stops at 200 rows.
SELECT channel, status, count(*)::int AS contacts,
       coalesce(sum(attempts), 0)::int AS attempts,
       count(DISTINCT checkout_id)::int AS checkouts
FROM abandoned_checkout_calls
WHERE brand_slug = sqlc.arg('brand_slug')
  AND created_at >= sqlc.arg('since')
  AND created_at < sqlc.arg('until')
GROUP BY channel, status
ORDER BY channel, status;

-- name: AssistantJobStatusCounts :many
-- Open work by stage, for "what does the floor look like today".
SELECT status, count(*)::int AS jobs, count(*) FILTER (WHERE held)::int AS held,
       count(*) FILTER (WHERE model_error IS NOT NULL)::int AS model_errors
FROM production_jobs
WHERE status NOT IN ('completed', 'cancelled')
GROUP BY status
ORDER BY status;

-- name: AssistantFindRegistryProducts :many
SELECT p.code, p.name, p.kind, p.status, v.sku, v.name AS variant_name,
       v.status AS variant_status
FROM products p
LEFT JOIN product_variants v ON v.product_id = p.id
WHERE p.code ILIKE '%' || sqlc.arg('query')::text || '%'
   OR p.name ILIKE '%' || sqlc.arg('query')::text || '%'
   OR v.sku ILIKE '%' || sqlc.arg('query')::text || '%'
ORDER BY p.code, v.sku
LIMIT 40;

-- name: AssistantRecentOrders :many
-- Orders newest first in a window, optionally one brand or one status.
-- total is every match, not only the rows returned.
SELECT order_number, brand_slug, customer_name, status, financial_status,
       fulfillment_status, total_price, currency, placed_at, imported_at,
       line_items, count(*) OVER ()::int AS total
FROM orders
WHERE (sqlc.arg('brand_slug')::text = '' OR brand_slug = sqlc.arg('brand_slug')::text)
  AND (sqlc.arg('status')::text = '' OR status = sqlc.arg('status')::text)
  AND coalesce(placed_at, imported_at) >= sqlc.arg('since')
  AND coalesce(placed_at, imported_at) < sqlc.arg('until')
ORDER BY coalesce(placed_at, imported_at) DESC
LIMIT sqlc.arg('max_rows');

-- name: AssistantOrdersWithProduct :many
-- Order lines whose SKU starts with the query or whose product name contains
-- it, newest first. total_lines and total_quantity cover every match.
SELECT o.order_number, o.brand_slug, o.customer_name, o.status,
       o.placed_at, o.imported_at,
       coalesce(li->>'sku', '')::text AS sku,
       coalesce(li->>'product_name', '')::text AS product_name,
       coalesce(li->>'variant_title', '')::text AS variant_title,
       coalesce((li->>'quantity')::int, 1)::int AS quantity,
       count(*) OVER ()::int AS total_lines,
       (sum(coalesce((li->>'quantity')::int, 1)) OVER ())::int AS total_quantity
FROM orders o, jsonb_array_elements(o.line_items) li
WHERE (sqlc.arg('brand_slug')::text = '' OR o.brand_slug = sqlc.arg('brand_slug')::text)
  AND coalesce(o.placed_at, o.imported_at) >= sqlc.arg('since')
  AND (upper(coalesce(li->>'sku', '')) LIKE upper(sqlc.arg('query')::text) || '%'
       OR coalesce(li->>'product_name', '') ILIKE '%' || sqlc.arg('query')::text || '%')
ORDER BY coalesce(o.placed_at, o.imported_at) DESC
LIMIT sqlc.arg('max_rows');

-- name: AssistantRecoveryContacts :many
-- The win-back agent's calls and messages one by one, newest first. Only the
-- phone's last four digits leave the database.
SELECT created_at, last_attempt_at, channel, status, checkout_name,
       customer_name, right(phone, 4)::text AS phone_last4, attempts, detail,
       discount_code, count(*) OVER ()::int AS total
FROM abandoned_checkout_calls
WHERE brand_slug = sqlc.arg('brand_slug')
  AND (sqlc.arg('channel')::text = '' OR channel = sqlc.arg('channel')::text)
  AND created_at >= sqlc.arg('since')
  AND created_at < sqlc.arg('until')
ORDER BY created_at DESC
LIMIT sqlc.arg('max_rows');

-- name: SetAssistantMessageToolCalls :execrows
-- Records what became of a confirmed action on the message that proposed it,
-- only in a conversation the person owns.
UPDATE assistant_messages m
SET tool_calls = sqlc.arg('tool_calls')
FROM assistant_conversations c
WHERE m.id = sqlc.arg('id')
  AND m.conversation_id = c.id
  AND c.user_id = sqlc.arg('user_id')
  AND c.deleted_at IS NULL;
