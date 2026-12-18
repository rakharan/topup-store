-- JB (jual beli) Free Fire account inventory. Own-stock model: SagaMeda buys,
-- owns and resells accounts. Credentials NEVER stored here (offline vault only);
-- handover_ref is a pointer to the vault item.
-- ponytail: gallery/cover are URL strings; add upload storage when admin needs file upload.
CREATE TABLE IF NOT EXISTS account_listings (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    game             TEXT NOT NULL DEFAULT 'free_fire' CHECK (game = 'free_fire'),
    slug             TEXT NOT NULL UNIQUE,
    title            TEXT NOT NULL,
    ff_uid           TEXT NOT NULL,
    nickname         TEXT NOT NULL DEFAULT '',
    level            INT NOT NULL DEFAULT 0,
    rank_current     TEXT NOT NULL DEFAULT '',
    rank_peak        TEXT NOT NULL DEFAULT '',
    liked_count      INT NOT NULL DEFAULT 0,
    vault_count      INT NOT NULL DEFAULT 0,
    diamond_balance  INT NOT NULL DEFAULT 0,
    evo_guns         TEXT[] NOT NULL DEFAULT '{}',
    rare_bundles     TEXT[] NOT NULL DEFAULT '{}',
    bind_summary     TEXT[] NOT NULL DEFAULT '{}',
    description      TEXT NOT NULL DEFAULT '',
    cover_url        TEXT NOT NULL DEFAULT '',
    gallery          TEXT[] NOT NULL DEFAULT '{}',
    price_idr        INT NOT NULL CHECK (price_idr > 0),
    compare_at_idr   INT NOT NULL DEFAULT 0,
    status           TEXT NOT NULL DEFAULT 'available'
                     CHECK (status IN ('available','reserved','paid_handover','sold','withdrawn','disputed')),
    reserved_order_id UUID,
    reserved_until   TIMESTAMPTZ,
    purchase_price_idr INT NOT NULL DEFAULT 0,
    supplier_name    TEXT NOT NULL DEFAULT '',
    supplier_phone   TEXT NOT NULL DEFAULT '',
    source_note      TEXT NOT NULL DEFAULT '',
    handover_ref     TEXT NOT NULL DEFAULT '',
    garansi_until    TIMESTAMPTZ,
    sold_at          TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One active row per FF UID. Sold/withdrawn rows are immutable history and
-- must not block buying the same UID back later.
CREATE UNIQUE INDEX IF NOT EXISTS idx_account_listings_uid_active
    ON account_listings(ff_uid)
    WHERE status NOT IN ('withdrawn', 'sold');

CREATE INDEX IF NOT EXISTS idx_account_listings_status ON account_listings(status);
CREATE INDEX IF NOT EXISTS idx_account_listings_game_status ON account_listings(game, status);

ALTER TABLE orders ADD COLUMN IF NOT EXISTS order_type TEXT NOT NULL DEFAULT 'topup'
    CHECK (order_type IN ('topup', 'jb_account'));
ALTER TABLE orders ADD COLUMN IF NOT EXISTS listing_id UUID REFERENCES account_listings(id) ON DELETE SET NULL;
ALTER TABLE orders ALTER COLUMN product_id DROP NOT NULL;

CREATE INDEX IF NOT EXISTS idx_orders_listing ON orders(listing_id);
CREATE INDEX IF NOT EXISTS idx_orders_type_status ON orders(order_type, status);
-- Supports idempotent JB re-post lookup (same phone + listing + pending).
CREATE INDEX IF NOT EXISTS idx_orders_jb_pending ON orders(listing_id, user_phone, status);
