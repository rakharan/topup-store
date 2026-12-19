DROP INDEX IF EXISTS idx_osh_order_created;
DROP INDEX IF EXISTS idx_orders_product;
DROP INDEX IF EXISTS idx_orders_phone_created;
CREATE INDEX IF NOT EXISTS idx_orders_midtrans ON orders(midtrans_order_id);
