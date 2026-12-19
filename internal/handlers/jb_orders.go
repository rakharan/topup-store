package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/topup-store/internal/apperrors"
	"github.com/topup-store/internal/constants"
	"github.com/topup-store/internal/middleware"
	"github.com/topup-store/internal/models"
	"github.com/topup-store/internal/repositories"
	"github.com/topup-store/internal/services"
)

// JBOrderHandler handles JB account purchases. Own-inventory only:
// payment via existing Midtrans, fulfillment by admin handover (rekber).
// No coupon/referral discounts for JB in v1 (excluded at checkout).
type JBOrderHandler struct {
	paymentSvc  services.PaymentServiceInterface
	notifySvc   services.NotifyServiceInterface
	listingRepo repositories.AccountListingRepository
	blockedRepo repositories.BlockedIdentityRepository
	pool        *pgxpool.Pool
	rootCtx     context.Context
	logger      *slog.Logger
}

func NewJBOrderHandler(paymentSvc services.PaymentServiceInterface, notifySvc services.NotifyServiceInterface, listingRepo repositories.AccountListingRepository, blockedRepo repositories.BlockedIdentityRepository, pool *pgxpool.Pool, rootCtx context.Context, logger *slog.Logger) *JBOrderHandler {
	return &JBOrderHandler{
		paymentSvc: paymentSvc, notifySvc: notifySvc, listingRepo: listingRepo,
		blockedRepo: blockedRepo, pool: pool, rootCtx: rootCtx, logger: logger,
	}
}

var jbPhoneRe = rePhone // reuse orders.go regex

// CreateAccountOrder reserves a listing and creates a pending Midtrans order.
// Idempotent: same phone + listing + unexpired pending returns existing order
// payment data instead of a second reservation/order.
func (h *JBOrderHandler) CreateAccountOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ListingID string `json:"listing_id"`
		Slug      string `json:"slug"`
		Phone     string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		drainBody(r)
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}
	req.Phone = strings.TrimSpace(req.Phone)
	req.ListingID = strings.TrimSpace(req.ListingID)
	req.Slug = strings.TrimSpace(req.Slug)
	if req.ListingID == "" && req.Slug == "" {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("listing_id", "listing_id or slug is required"), middleware.GetRequestID(r.Context()))
		return
	}
	if !jbPhoneRe.MatchString(req.Phone) {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("phone", "must be valid Indonesian number (08xxx or 628xxx, 10-15 digits)"), middleware.GetRequestID(r.Context()))
		return
	}
	if h.blockedRepo != nil {
		blocked, reason, err := h.blockedRepo.IsBlocked(r.Context(), req.Phone, "", r.RemoteAddr)
		if err == nil && blocked {
			apperrors.WriteError(w, http.StatusForbidden, apperrors.FieldError("account", "account blocked: "+reason), middleware.GetRequestID(r.Context()))
			return
		}
	}

	ctx := r.Context()
	var listing *models.AccountListing
	var err error
	if req.ListingID != "" {
		listing, err = h.listingRepo.GetByID(ctx, req.ListingID)
	} else {
		listing, err = h.listingRepo.GetBySlug(ctx, req.Slug)
	}
	if err != nil || listing == nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}

	// Idempotent re-post: return existing pending order for this phone+listing.
	if existing, err := h.findPendingJBOrder(ctx, listing.ID, req.Phone); err == nil && existing != nil {
		h.writeJBOrderResponse(r, w, existing, listing, true)
		return
	}

	if listing.Status != constants.ListingAvailable {
		apperrors.WriteError(w, http.StatusConflict, apperrors.FieldError("listing", "akun tidak tersedia"), middleware.GetRequestID(r.Context()))
		return
	}

	orderID := uuid.New().String()
	reserved, err := h.listingRepo.Reserve(ctx, listing.ID, orderID, time.Now().Add(30*time.Minute))
	if err != nil {
		h.logger.Error("jb reserve failed", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if !reserved {
		// Lost race: maybe same buyer already reserved.
		if existing, err := h.findPendingJBOrder(ctx, listing.ID, req.Phone); err == nil && existing != nil {
			h.writeJBOrderResponse(r, w, existing, listing, true)
			return
		}
		apperrors.WriteError(w, http.StatusConflict, apperrors.FieldError("listing", "akun baru saja terjual/ter-reserve"), middleware.GetRequestID(r.Context()))
		return
	}

	orderNumber := "JB-TEST-0001"
	if h.pool != nil {
		orderNumber, err = services.GenerateOrderNumber(ctx, h.pool)
		if err != nil {
			if rerr := h.listingRepo.ReleaseReservation(ctx, listing.ID, orderID); rerr != nil {
				h.logger.Error("jb release after order-number failure failed", slog.String("error", rerr.Error()))
			}
			h.logger.Error("jb order number failed", slog.String("error", err.Error()))
			apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
			return
		}
	}
	order := &models.Order{
		ID: orderID, OrderNumber: orderNumber, OrderType: constants.OrderTypeJBAccount,
		ListingID: listing.ID, ProductID: "", UserPhone: req.Phone,
		GameUID: listing.FFUID, GameServer: "", AmountIDR: listing.PriceIDR,
		Status: constants.StatusPending, Channel: constants.ChannelWeb,
		DigiflazzRefID: orderID, StockReserved: false,
	}
	if err := h.paymentSvc.CreateOrder(ctx, order); err != nil {
		if rerr := h.listingRepo.ReleaseReservation(ctx, listing.ID, orderID); rerr != nil {
			h.logger.Error("jb release after create failure failed", slog.String("error", rerr.Error()))
		}
		h.logger.Error("jb create order failed", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}

	// Payment: Snap first, QRIS fallback — mirrors topup flow. JB orders
	// never carry coupon/referral discounts in v1.
	snapToken, snapRedirectURL, snapErr := h.paymentSvc.CreateSnapPayment(ctx, order)
	if snapErr != nil {
		h.logger.Warn("jb snap failed", slog.String("error", snapErr.Error()))
	} else if snapRedirectURL != "" {
		_ = h.paymentSvc.SaveOrderSnap(ctx, order.ID, snapToken, snapRedirectURL)
	}
	qrString, qrisURL, expiryTime, qErr := h.paymentSvc.CreateQRIS(ctx, order)
	if qErr != nil {
		if snapToken == "" {
			// Cannot take payment: fail order + release listing.
			_ = h.paymentSvc.UpdateOrderStatus(ctx, order.ID, constants.StatusFailed)
			h.paymentSvc.RecordStatusChange(ctx, order.ID, constants.StatusPending, constants.StatusFailed, "jb payment creation failed")
			if rerr := h.listingRepo.ReleaseReservation(ctx, listing.ID, orderID); rerr != nil {
				h.logger.Error("jb release after payment failure failed", slog.String("error", rerr.Error()))
			}
			apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
			return
		}
		expiryTime = time.Now().Add(30 * time.Minute).Format(time.RFC3339)
		qrString, qrisURL = "", ""
	}

	orderCopy := *order
	listingCopy := *listing
	payLink := qrisURL
	if payLink == "" {
		payLink = snapRedirectURL
	}
	if payLink == "" {
		payLink = "https://sagameda.com/status?id=" + orderNumber
	}
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				h.logger.Error("jb notify panicked", slog.Any("panic", rec))
			}
		}()
		nctx, cancel := context.WithTimeout(h.rootCtx, 10*time.Second)
		defer cancel()
		if err := h.notifySvc.SendJBOrderConfirmation(nctx, &orderCopy, &listingCopy, orderCopy.UserPhone, payLink); err != nil {
			h.logger.Error("jb notify failed", slog.String("error", err.Error()))
		}
	}()

	apperrors.WriteSuccess(w, http.StatusCreated, map[string]any{
		"order_id": order.ID, "order_number": order.OrderNumber,
		"order_type": constants.OrderTypeJBAccount, "listing_id": listing.ID,
		"slug": listing.Slug, "title": listing.Title, "ff_uid": listing.FFUID,
		"amount_idr": order.AmountIDR, "qr_string": qrString, "qris_url": qrisURL,
		"snap_token": snapToken, "snap_redirect_url": snapRedirectURL,
		"expiry_time": expiryTime, "status": constants.StatusPending,
	}, middleware.GetRequestID(r.Context()))
}

func (h *JBOrderHandler) findPendingJBOrder(ctx context.Context, listingID, phone string) (*models.Order, error) {
	if h.pool == nil {
		return nil, fmt.Errorf("no pool")
	}
	var order models.Order
	err := h.pool.QueryRow(ctx, `
		SELECT id, order_number, COALESCE(order_type,'topup'), COALESCE(listing_id::text,''), COALESCE(product_id::text,''),
		       user_phone, game_uid, game_server, amount_idr, status, channel, digiflazz_ref_id, created_at, updated_at
		FROM orders WHERE listing_id=$1 AND user_phone=$2 AND status='pending' AND created_at > NOW() - INTERVAL '30 minutes'
		ORDER BY created_at DESC LIMIT 1
	`, listingID, phone).Scan(&order.ID, &order.OrderNumber, &order.OrderType, &order.ListingID, &order.ProductID,
		&order.UserPhone, &order.GameUID, &order.GameServer, &order.AmountIDR, &order.Status, &order.Channel,
		&order.DigiflazzRefID, &order.CreatedAt, &order.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &order, nil
}

func (h *JBOrderHandler) writeJBOrderResponse(r *http.Request, w http.ResponseWriter, order *models.Order, listing *models.AccountListing, existing bool) {
	ctx := r.Context()
	snapToken, snapRedirectURL := "", ""
	qrString := ""
	if snap, err := h.paymentSvc.GetOrderSnap(ctx, order.ID); err == nil && snap != nil {
		snapToken, snapRedirectURL = snap.SnapToken, snap.SnapRedirectURL
	}
	if qris, err := h.paymentSvc.GetOrderQRIS(ctx, order.ID); err == nil && qris != nil && qris.QRString != nil {
		qrString = *qris.QRString
	}
	apperrors.WriteSuccess(w, http.StatusOK, map[string]any{
		"order_id": order.ID, "order_number": order.OrderNumber,
		"order_type": constants.OrderTypeJBAccount, "listing_id": listing.ID,
		"slug": listing.Slug, "title": listing.Title, "ff_uid": order.GameUID,
		"amount_idr": order.AmountIDR, "existing": existing,
		"qr_string": qrString, "snap_token": snapToken, "snap_redirect_url": snapRedirectURL,
		"status": order.Status,
	}, middleware.GetRequestID(r.Context()))
}

// ListPublicAccounts: GET /api/jb-accounts (public projection only).
func (h *JBOrderHandler) ListPublicAccounts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	minP, _ := fmt.Sscanf(q.Get("min_price"), "%d", new(int))
	_ = minP
	minPrice := atoiOr(q.Get("min_price"), 0)
	maxPrice := atoiOr(q.Get("max_price"), 0)
	list, err := h.listingRepo.ListPublic(r.Context(), q.Get("q"), q.Get("rank"), minPrice, maxPrice)
	if err != nil {
		h.logger.Error("jb list public failed", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	out := make([]models.PublicAccountListing, 0, len(list))
	for i := range list {
		out = append(out, list[i].Public())
	}
	apperrors.WriteSuccess(w, http.StatusOK, out, middleware.GetRequestID(r.Context()))
}

func (h *JBOrderHandler) GetPublicAccount(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	l, err := h.listingRepo.GetBySlug(r.Context(), slug)
	if err != nil || l == nil || l.Status == constants.ListingWithdrawn {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}
	apperrors.WriteSuccess(w, http.StatusOK, l.Public(), middleware.GetRequestID(r.Context()))
}

func atoiOr(s string, def int) int {
	n := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n); err != nil {
		return def
	}
	return n
}
