package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PGAuditLogRepository struct {
	pool *pgxpool.Pool
}

func NewAuditLogRepository(pool *pgxpool.Pool) *PGAuditLogRepository {
	return &PGAuditLogRepository{pool: pool}
}

func (r *PGAuditLogRepository) Log(ctx context.Context, entry *AuditLogEntry) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO admin_audit_log (action, entity_type, entity_id, old_value, new_value, admin_ip, admin_user_agent)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, entry.Action, entry.EntityType, entry.EntityID, entry.OldValue, entry.NewValue, entry.AdminIP, entry.AdminUA)
	return err
}

// LastSyncInfo returns the newest price-sync audit row, or empty zero values if none.
func (r *PGAuditLogRepository) LastSyncInfo(ctx context.Context) (action, detail string, at time.Time, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT action, new_value, created_at
		FROM admin_audit_log
		WHERE action IN ('sync_digiflazz', 'sync_prices')
		ORDER BY created_at DESC
		LIMIT 1
	`).Scan(&action, &detail, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", time.Time{}, nil
	}
	return action, detail, at, err
}
