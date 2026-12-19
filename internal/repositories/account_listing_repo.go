package repositories

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/topup-store/internal/models"
)

type PGAccountListingRepository struct {
	pool *pgxpool.Pool
}

func NewAccountListingRepository(pool *pgxpool.Pool) *PGAccountListingRepository {
	return &PGAccountListingRepository{pool: pool}
}

const listingCols = `
	id, game, slug, title, ff_uid, nickname, level, rank_current, rank_peak,
	liked_count, vault_count, diamond_balance, evo_guns, rare_bundles, bind_summary,
	description, cover_url, gallery, price_idr, compare_at_idr, status,
	reserved_order_id::text, reserved_until, purchase_price_idr, supplier_name, supplier_phone,
	source_note, handover_ref, garansi_until, sold_at, created_at, updated_at`

func scanListing(row pgx.Row) (*models.AccountListing, error) {
	var l models.AccountListing
	err := row.Scan(
		&l.ID, &l.Game, &l.Slug, &l.Title, &l.FFUID, &l.Nickname, &l.Level,
		&l.RankCurrent, &l.RankPeak, &l.LikedCount, &l.VaultCount, &l.DiamondBalance,
		&l.EvoGuns, &l.RareBundles, &l.BindSummary, &l.Description, &l.CoverURL, &l.Gallery,
		&l.PriceIDR, &l.CompareAtIDR, &l.Status, &l.ReservedOrderID, &l.ReservedUntil,
		&l.PurchasePriceIDR, &l.SupplierName, &l.SupplierPhone, &l.SourceNote, &l.HandoverRef,
		&l.GaransiUntil, &l.SoldAt, &l.CreatedAt, &l.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if l.EvoGuns == nil {
		l.EvoGuns = []string{}
	}
	if l.RareBundles == nil {
		l.RareBundles = []string{}
	}
	if l.BindSummary == nil {
		l.BindSummary = []string{}
	}
	if l.Gallery == nil {
		l.Gallery = []string{}
	}
	return &l, nil
}

func (r *PGAccountListingRepository) Create(ctx context.Context, l *models.AccountListing) error {
	if l.Game == "" {
		l.Game = "free_fire"
	}
	if l.Status == "" {
		l.Status = "available"
	}
	err := r.pool.QueryRow(ctx, `
		INSERT INTO account_listings (game, slug, title, ff_uid, nickname, level, rank_current, rank_peak,
			liked_count, vault_count, diamond_balance, evo_guns, rare_bundles, bind_summary,
			description, cover_url, gallery, price_idr, compare_at_idr, status,
			purchase_price_idr, supplier_name, supplier_phone, source_note, handover_ref)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24)
		RETURNING id, created_at, updated_at
	`, l.Game, l.Slug, l.Title, l.FFUID, l.Nickname, l.Level, l.RankCurrent, l.RankPeak,
		l.LikedCount, l.VaultCount, l.DiamondBalance, l.EvoGuns, l.RareBundles, l.BindSummary,
		l.Description, l.CoverURL, l.Gallery, l.PriceIDR, l.CompareAtIDR, l.Status,
		l.PurchasePriceIDR, l.SupplierName, l.SupplierPhone, l.SourceNote, l.HandoverRef,
	).Scan(&l.ID, &l.CreatedAt, &l.UpdatedAt)
	return err
}

func (r *PGAccountListingRepository) Update(ctx context.Context, l *models.AccountListing) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET title=$2, nickname=$3, level=$4, rank_current=$5, rank_peak=$6,
			liked_count=$7, vault_count=$8, diamond_balance=$9, evo_guns=$10, rare_bundles=$11, bind_summary=$12,
			description=$13, cover_url=$14, gallery=$15, price_idr=$16, compare_at_idr=$17, status=$18,
			purchase_price_idr=$19, supplier_name=$20, supplier_phone=$21, source_note=$22, handover_ref=$23,
			updated_at=NOW()
		WHERE id=$1
	`, l.ID, l.Title, l.Nickname, l.Level, l.RankCurrent, l.RankPeak, l.LikedCount, l.VaultCount,
		l.DiamondBalance, l.EvoGuns, l.RareBundles, l.BindSummary, l.Description, l.CoverURL, l.Gallery,
		l.PriceIDR, l.CompareAtIDR, l.Status, l.PurchasePriceIDR, l.SupplierName, l.SupplierPhone,
		l.SourceNote, l.HandoverRef)
	return err
}

func (r *PGAccountListingRepository) Delete(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM account_listings WHERE id=$1`, id)
	return err
}

func (r *PGAccountListingRepository) GetByID(ctx context.Context, id string) (*models.AccountListing, error) {
	return r.getOne(ctx, `SELECT `+listingCols+` FROM account_listings WHERE id=$1`, id)
}

func (r *PGAccountListingRepository) GetBySlug(ctx context.Context, slug string) (*models.AccountListing, error) {
	return r.getOne(ctx, `SELECT `+listingCols+` FROM account_listings WHERE slug=$1`, slug)
}

func (r *PGAccountListingRepository) getOne(ctx context.Context, q string, arg string) (*models.AccountListing, error) {
	l, err := scanListing(r.pool.QueryRow(ctx, q, arg))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get listing: %w", err)
	}
	return l, nil
}

// ListPublic returns buyer-browsable rows (available/reserved/sold shown with badge).
func (r *PGAccountListingRepository) ListPublic(ctx context.Context, search, rank string, minPrice, maxPrice int) ([]models.AccountListing, error) {
	q := `SELECT ` + listingCols + ` FROM account_listings WHERE status IN ('available','reserved','sold','paid_handover')`
	args := []any{}
	n := 1
	if strings.TrimSpace(search) != "" {
		q += fmt.Sprintf(` AND (title ILIKE $%d OR nickname ILIKE $%d OR ff_uid ILIKE $%d)`, n, n, n)
		args = append(args, "%"+strings.TrimSpace(search)+"%")
		n++
	}
	if strings.TrimSpace(rank) != "" {
		q += fmt.Sprintf(` AND (rank_current ILIKE $%d OR rank_peak ILIKE $%d)`, n, n)
		args = append(args, "%"+strings.TrimSpace(rank)+"%")
		n++
	}
	if minPrice > 0 {
		q += fmt.Sprintf(` AND price_idr >= $%d`, n)
		args = append(args, minPrice)
		n++
	}
	if maxPrice > 0 {
		q += fmt.Sprintf(` AND price_idr <= $%d`, n)
		args = append(args, maxPrice)
		n++
	}
	q += ` ORDER BY CASE status WHEN 'available' THEN 0 WHEN 'reserved' THEN 1 WHEN 'paid_handover' THEN 2 ELSE 3 END, created_at DESC`

	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list public listings: %w", err)
	}
	defer rows.Close()
	return scanListings(rows)
}

func (r *PGAccountListingRepository) ListAdmin(ctx context.Context, status string) ([]models.AccountListing, error) {
	q := `SELECT ` + listingCols + ` FROM account_listings`
	args := []any{}
	if strings.TrimSpace(status) != "" {
		q += ` WHERE status=$1`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list admin listings: %w", err)
	}
	defer rows.Close()
	return scanListings(rows)
}

func scanListings(rows pgx.Rows) ([]models.AccountListing, error) {
	var out []models.AccountListing
	for rows.Next() {
		l, err := scanListing(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = []models.AccountListing{}
	}
	return out, nil
}

// Reserve atomically moves available -> reserved for one buyer order.
func (r *PGAccountListingRepository) Reserve(ctx context.Context, id, orderID string, until time.Time) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET status='reserved', reserved_order_id=$2, reserved_until=$3, updated_at=NOW()
		WHERE id=$1 AND status='available'
	`, id, orderID, until)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *PGAccountListingRepository) ReleaseReservation(ctx context.Context, id, ownerOrderID string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET status='available', reserved_order_id=NULL, reserved_until=NULL, updated_at=NOW()
		WHERE id=$1 AND status='reserved' AND reserved_order_id=$2
	`, id, ownerOrderID)
	return err
}

// ReleaseExpiredReservations frees listings whose reserve window lapsed
// (buyer never paid and the pending-order expiry ticker missed them).
func (r *PGAccountListingRepository) ReleaseExpiredReservations(ctx context.Context) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET status='available', reserved_order_id=NULL, reserved_until=NULL, updated_at=NOW()
		WHERE status='reserved' AND reserved_until IS NOT NULL AND reserved_until < NOW()
	`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *PGAccountListingRepository) MarkPaidHandover(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET status='paid_handover', updated_at=NOW()
		WHERE id=$1 AND status='reserved'
	`, id)
	return err
}

func (r *PGAccountListingRepository) MarkSold(ctx context.Context, id string, garansiUntil time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE account_listings SET status='sold', sold_at=NOW(), garansi_until=$2, updated_at=NOW()
		WHERE id=$1 AND status IN ('paid_handover','reserved')
	`, id, garansiUntil)
	return err
}

func (r *PGAccountListingRepository) MarkStatus(ctx context.Context, id, status string) error {
	_, err := r.pool.Exec(ctx, `UPDATE account_listings SET status=$2, updated_at=NOW() WHERE id=$1`, id, status)
	return err
}
