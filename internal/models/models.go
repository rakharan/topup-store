package models

import "time"

type Product struct {
	ID               string     `json:"id"`
	Game             string     `json:"game"`
	Name             string     `json:"name"`
	Description      string     `json:"description"`
	PriceIDR         int        `json:"price_idr"`
	CostPriceIDR     int        `json:"cost_price_idr"`
	ItemQty          int        `json:"item_qty"`
	ProductType      string     `json:"product_type"`
	SKU              string     `json:"sku"`
	CustomerNoFormat string     `json:"customer_no_format"`
	CompetitorPrice  int        `json:"competitor_price_idr"`
	BenchmarkNote    string     `json:"benchmark_note"`
	IsActive         bool       `json:"is_active"`
	Stock            int        `json:"stock"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

// PublicProduct is the buyer-visible projection. Cost price, supplier SKU,
// and benchmark notes never leave via the public API.
type PublicProduct struct {
	ID              string `json:"id"`
	Game            string `json:"game"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	PriceIDR        int    `json:"price_idr"`
	ItemQty         int    `json:"item_qty"`
	ProductType     string `json:"product_type"`
	CompetitorPrice int    `json:"competitor_price_idr"`
	IsActive        bool   `json:"is_active"`
	Stock           int    `json:"stock"`
}

func (p *Product) Public() PublicProduct {
	return PublicProduct{
		ID: p.ID, Game: p.Game, Name: p.Name, Description: p.Description,
		PriceIDR: p.PriceIDR, ItemQty: p.ItemQty, ProductType: p.ProductType,
		CompetitorPrice: p.CompetitorPrice, IsActive: p.IsActive, Stock: p.Stock,
	}
}

type Order struct {
	ID              string    `json:"id"`
	OrderNumber     string    `json:"order_number"`
	OrderType       string    `json:"order_type"`
	ListingID       string    `json:"listing_id,omitempty"`
	ProductID       string    `json:"product_id"`
	UserPhone       string    `json:"user_phone"`
	GameUID         string    `json:"game_uid"`
	GameServer      string    `json:"game_server"`
	AmountIDR       int       `json:"amount_idr"`
	Status          string    `json:"status"`
	MidtransOrderID *string   `json:"midtrans_order_id"`
	Channel         string    `json:"channel"`
	SerialNumber    *string   `json:"serial_number"`
	DigiflazzRefID  string    `json:"digiflazz_ref_id"`
	StockReserved   bool      `json:"stock_reserved"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type OrderQRIS struct {
	OrderID         string     `json:"order_id"`
	QRISURL         *string    `json:"qris_url"`
	QRString        *string    `json:"qr_string"`
	QRISImageBase64 *string    `json:"qris_image_base64"`
	ExpiryTime      *time.Time `json:"expiry_time"`
	CreatedAt       time.Time  `json:"created_at"`
}

type OrderSnap struct {
	OrderID         string    `json:"order_id"`
	SnapToken       string    `json:"snap_token"`
	SnapRedirectURL string    `json:"snap_redirect_url"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type OrderStatusHistory struct {
	ID         string    `json:"id"`
	OrderID    string    `json:"order_id"`
	FromStatus *string   `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Reason     *string   `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
}

type BlockedIdentity struct {
	ID        string    `json:"id"`
	Phone     *string   `json:"phone,omitempty"`
	GameUID   *string   `json:"game_uid,omitempty"`
	IPAddress *string   `json:"ip_address,omitempty"`
	Reason    string    `json:"reason"`
	BlockedBy string    `json:"blocked_by"`
	CreatedAt time.Time `json:"created_at"`
}

type WebhookLog struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	RefID     *string   `json:"ref_id"`
	Payload   string    `json:"payload"`
	Signature *string   `json:"signature"`
	UserAgent *string   `json:"user_agent"`
	Status    string    `json:"status"`
	Error     *string   `json:"error"`
	CreatedAt time.Time `json:"created_at"`
}

type ReferralCode struct {
	ID           string    `json:"id"`
	Code         string    `json:"code"`
	OwnerPhone   string    `json:"owner_phone"`
	DiscountIDR  int       `json:"discount_idr"`
	RewardPoints int       `json:"reward_points"`
	MinOrderIDR  int       `json:"min_order_idr"`
	MaxUses      int       `json:"max_uses"`
	UsedCount    int       `json:"used_count"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
}

type OrderReferral struct {
	ID        string    `json:"id"`
	OrderID   string    `json:"order_id"`
	CodeID    string    `json:"code_id"`
	Discount  int       `json:"discount_idr"`
	CreatedAt time.Time `json:"created_at"`
}

type ReferralPointBalance struct {
	OwnerPhone string     `json:"owner_phone"`
	Points     int        `json:"points"`
	LastEarned *time.Time `json:"last_earned,omitempty"`
}

// AccountListing is JB Free Fire inventory. Private fields (purchase price,
// supplier, handover_ref) must never be serialized in public API responses;
// public handlers use PublicListing below.
type AccountListing struct {
	ID                string     `json:"id"`
	Game              string     `json:"game"`
	Slug              string     `json:"slug"`
	Title             string     `json:"title"`
	FFUID             string     `json:"ff_uid"`
	Nickname          string     `json:"nickname"`
	Level             int        `json:"level"`
	RankCurrent       string     `json:"rank_current"`
	RankPeak          string     `json:"rank_peak"`
	LikedCount        int        `json:"liked_count"`
	VaultCount        int        `json:"vault_count"`
	DiamondBalance    int        `json:"diamond_balance"`
	EvoGuns           []string   `json:"evo_guns"`
	RareBundles       []string   `json:"rare_bundles"`
	BindSummary       []string   `json:"bind_summary"`
	Description       string     `json:"description"`
	CoverURL          string     `json:"cover_url"`
	Gallery           []string   `json:"gallery"`
	PriceIDR          int        `json:"price_idr"`
	CompareAtIDR      int        `json:"compare_at_idr"`
	Status            string     `json:"status"`
	ReservedOrderID   *string    `json:"reserved_order_id,omitempty"`
	ReservedUntil     *time.Time `json:"reserved_until,omitempty"`
	PurchasePriceIDR  int        `json:"purchase_price_idr"`
	SupplierName      string     `json:"supplier_name"`
	SupplierPhone     string     `json:"supplier_phone"`
	SourceNote        string     `json:"source_note"`
	HandoverRef       string     `json:"handover_ref"`
	GaransiUntil      *time.Time `json:"garansi_until,omitempty"`
	SoldAt            *time.Time `json:"sold_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// PublicAccountListing is the buyer-visible projection: no cost, supplier
// contact, vault pointer, or reservation internals.
type PublicAccountListing struct {
	ID             string   `json:"id"`
	Game           string   `json:"game"`
	Slug           string   `json:"slug"`
	Title          string   `json:"title"`
	FFUID          string   `json:"ff_uid"`
	Nickname       string   `json:"nickname"`
	Level          int      `json:"level"`
	RankCurrent    string   `json:"rank_current"`
	RankPeak       string   `json:"rank_peak"`
	LikedCount     int      `json:"liked_count"`
	VaultCount     int      `json:"vault_count"`
	DiamondBalance int      `json:"diamond_balance"`
	EvoGuns        []string `json:"evo_guns"`
	RareBundles    []string `json:"rare_bundles"`
	BindSummary    []string `json:"bind_summary"`
	Description    string   `json:"description"`
	CoverURL       string   `json:"cover_url"`
	Gallery        []string `json:"gallery"`
	PriceIDR       int      `json:"price_idr"`
	CompareAtIDR   int      `json:"compare_at_idr"`
	Status         string   `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

func (l *AccountListing) Public() PublicAccountListing {
	return PublicAccountListing{
		ID: l.ID, Game: l.Game, Slug: l.Slug, Title: l.Title, FFUID: l.FFUID,
		Nickname: l.Nickname, Level: l.Level, RankCurrent: l.RankCurrent,
		RankPeak: l.RankPeak, LikedCount: l.LikedCount, VaultCount: l.VaultCount,
		DiamondBalance: l.DiamondBalance, EvoGuns: l.EvoGuns, RareBundles: l.RareBundles,
		BindSummary: l.BindSummary, Description: l.Description, CoverURL: l.CoverURL,
		Gallery: l.Gallery, PriceIDR: l.PriceIDR, CompareAtIDR: l.CompareAtIDR,
		Status: l.Status, CreatedAt: l.CreatedAt,
	}
}
