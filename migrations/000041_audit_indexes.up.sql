-- Audit indexes: phone lookup + FK + history ordering (hot paths).
CREATE INDEX IF NOT EXISTS idx_orders_phone_created ON orders(user_phone, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_orders_product ON orders(product_id);
CREATE INDEX IF NOT EXISTS idx_osh_order_created ON order_status_history(order_id, created_at DESC);
-- Duplicate of idx_orders_midtrans (000001) vs unique (000008): drop plain one.
DROP INDEX IF EXISTS idx_orders_midtrans;
