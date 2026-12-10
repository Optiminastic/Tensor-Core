-- +goose Up
-- A mapped text field may be written in CAPITALS.
--
-- The Dual Name Plank family's no-heart files (dnp_with_no_heart for the
-- Premium plank, dnpf_without_heart for the photo frame) draw a name exactly
-- as it arrives. The Go plank path upper-cased both names before rendering,
-- so "Rahul" has always printed as RAHUL. Moving those products into the
-- registry with a plain 'string' row would print "Rahul" in mixed case - a
-- different-looking product, rendered successfully.
--
-- 'upper' is 'string' with that one step added: quoted like text, limited by
-- max_runes like text, and upper-cased on the way to OpenSCAD.
ALTER TABLE product_field_maps
    DROP CONSTRAINT IF EXISTS product_field_maps_value_type_check;

ALTER TABLE product_field_maps
    ADD CONSTRAINT product_field_maps_value_type_check
        CHECK (value_type IN ('string', 'number', 'count', 'upper'));

-- +goose Down
-- Rows using the new type are put back to 'string' rather than blocking the
-- rollback: lossy (names stop being upper-cased), but a rolled-back schema has
-- no code that understands 'upper'.
UPDATE product_field_maps SET value_type = 'string' WHERE value_type = 'upper';

ALTER TABLE product_field_maps
    DROP CONSTRAINT IF EXISTS product_field_maps_value_type_check;

ALTER TABLE product_field_maps
    ADD CONSTRAINT product_field_maps_value_type_check
        CHECK (value_type IN ('string', 'number', 'count'));
