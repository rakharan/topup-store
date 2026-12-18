DROP INDEX IF EXISTS idx_orders_jb_pending;
DROP INDEX IF EXISTS idx_orders_type_status;
DROP INDEX IF EXISTS idx_orders_listing;
ALTER TABLE orders DROP COLUMN IF EXISTS listing_id;
ALTER TABLE orders DROP COLUMN IF EXISTS order_type;
DROP INDEX IF EXISTS idx_account_listings_uid_active;
DROP INDEX IF EXISTS idx_account_listings_status;
DROP INDEX IF EXISTS idx_account_listings_game_status;
DROP TABLE IF EXISTS account_listings;
