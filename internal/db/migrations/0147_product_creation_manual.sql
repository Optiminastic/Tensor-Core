-- +goose Up
-- Product Creation with the values typed in rather than read from an order.
--
-- The build is still made on the production worker, which reads the order a
-- build names. A manual build has no order: what it renders from is the one
-- line written here - the registry SKU and the values typed for each of its
-- mapped fields - and the worker renders that line instead.
ALTER TABLE product_creation_builds ADD COLUMN IF NOT EXISTS manual_line jsonb;

-- +goose Down
ALTER TABLE product_creation_builds DROP COLUMN IF EXISTS manual_line;
