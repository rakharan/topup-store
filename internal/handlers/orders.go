package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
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

type OrderHandler struct {
	paymentSvc          services.PaymentServiceInterface
	topupSvc            services.TopupServiceInterface
	notifySvc           services.NotifyServiceInterface
	blockedIdentityRepo repositories.BlockedIdentityRepository
	referralCodeRepo    repositories.ReferralCodeRepository
	listingRepo         repositories.AccountListingRepository
	pool                *pgxpool.Pool
	rootCtx             context.Context
	logger              *slog.Logger
	validateCacheMu     sync.Mutex
	validateCache       map[string]validateCacheEntry
}

// ponytail: cek-ID result cache is in-process and capped; move to Redis when
// the app runs multi-instance, otherwise each replica re-queries the supplier.
const (
	validateCacheTTL     = 5 * time.Minute
	validateCacheMaxSize = 500
)

type validateCacheEntry struct {
	result    *services.CustomerValidationResult
	expiresAt time.Time
}

func NewOrderHandler(paymentSvc services.PaymentServiceInterface, topupSvc services.TopupServiceInterface, notifySvc services.NotifyServiceInterface, blockedIdentityRepo repositories.BlockedIdentityRepository, referralCodeRepo repositories.ReferralCodeRepository, listingRepo repositories.AccountListingRepository, pool *pgxpool.Pool, rootCtx context.Context, logger *slog.Logger) *OrderHandler {
	return &OrderHandler{
		paymentSvc:          paymentSvc,
		topupSvc:            topupSvc,
		notifySvc:           notifySvc,
		blockedIdentityRepo: blockedIdentityRepo,
		referralCodeRepo:    referralCodeRepo,
		listingRepo:         listingRepo,
		pool:                pool,
		rootCtx:             rootCtx,
		logger:              logger,
	}
}

func (h *OrderHandler) CreateOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Game       string `json:"game"`
		GameUID    string `json:"game_uid"`
		GameServer string `json:"game_server"`
		ProductID  string `json:"product_id"`
		ItemQty    int    `json:"item_qty"`
		Phone      string `json:"phone"`
		CouponCode string `json:"coupon_code"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		drainBody(r)
		h.logger.Error("create order: decode error", slog.String("error", err.Error()), slog.String("request_id", middleware.GetRequestID(r.Context())))
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}

	h.logger.Info("create order request",
		slog.String("game", req.Game),
		slog.String("uid", req.GameUID),
		slog.String("product_id", req.ProductID),
		slog.String("request_id", middleware.GetRequestID(r.Context())),
	)

	// Idempotency: same Idempotency-Key replays the same pending order.
	// ponytail: header-key map in-process; move to DB unique index if multi-instance.
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey != "" {
		if existing := h.findIdempotentOrder(r.Context(), idemKey); existing != nil {
			snapToken, snapRedirectURL := "", ""
			if snapData, err := h.paymentSvc.GetOrderSnap(r.Context(), existing.ID); err == nil && snapData != nil {
				snapToken, snapRedirectURL = snapData.SnapToken, snapData.SnapRedirectURL
			}
			qrString, qrisURL := "", ""
			if qris, err := h.paymentSvc.GetOrderQRIS(r.Context(), existing.ID); err == nil && qris != nil {
				if qris.QRString != nil {
					qrString = *qris.QRString
				}
				if qris.QRISURL != nil {
					qrisURL = *qris.QRISURL
				}
			}
			apperrors.WriteSuccess(w, http.StatusOK, map[string]any{
				"order_id": existing.ID, "order_number": existing.OrderNumber,
				"amount_idr": existing.AmountIDR, "existing": true,
				"qr_string": qrString, "qris_url": qrisURL,
				"snap_token": snapToken, "snap_redirect_url": snapRedirectURL,
				"expiry_time": existing.CreatedAt.Add(30 * time.Minute).Format(time.RFC3339),
			}, middleware.GetRequestID(r.Context()))
			return
		}
	}

	if h.blockedIdentityRepo != nil {
		blocked, reason, err := h.blockedIdentityRepo.IsBlocked(r.Context(), req.Phone, req.GameUID, r.RemoteAddr)
		if err != nil {
			h.logger.Error("blocked identity check failed", slog.String("error", err.Error()))
		} else if blocked {
			h.logger.Warn("blocked identity attempted order",
				slog.String("phone", req.Phone),
				slog.String("game_uid", req.GameUID),
				slog.String("ip", r.RemoteAddr),
				slog.String("reason", reason),
			)
			apperrors.WriteError(w, http.StatusForbidden, apperrors.FieldError("account", "account blocked: "+reason), middleware.GetRequestID(r.Context()))
			return
		}
	}

	if err := validateOrderInput(struct {
		Game       string `json:"game"`
		GameUID    string `json:"game_uid"`
		GameServer string `json:"game_server"`
		ProductID  string `json:"product_id"`
		ItemQty    int    `json:"item_qty"`
		Phone      string `json:"phone"`
	}{Game: req.Game, GameUID: req.GameUID, GameServer: req.GameServer, ProductID: req.ProductID, ItemQty: req.ItemQty, Phone: req.Phone}); err != nil {
		h.logger.Warn("create order: validation error", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("input", err.Error()), middleware.GetRequestID(r.Context()))
		return
	}

	var product *models.Product
	var err error

	if req.ProductID != "" {
		product, err = h.topupSvc.GetProduct(r.Context(), req.ProductID)
		if err != nil && req.ItemQty > 0 {
			product, err = h.topupSvc.GetProductByGameAndDiamonds(r.Context(), req.Game, req.ItemQty)
		}
	} else {
		product, err = h.topupSvc.GetProductByGameAndDiamonds(r.Context(), req.Game, req.ItemQty)
	}

	if err != nil {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("product_id", "product not found"), middleware.GetRequestID(r.Context()))
		return
	}
	if product.ProductType == constants.ProductTypeValidation || !product.IsActive {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("product_id", "product not available for purchase"), middleware.GetRequestID(r.Context()))
		return
	}

	if product.Stock == 0 {
		h.logger.Warn("create order: product out of stock", slog.String("product_id", product.ID))
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("product", "product is out of stock"), middleware.GetRequestID(r.Context()))
		return
	}

	subtotalIDR := product.PriceIDR
	discountIDR, couponCode, err := h.calculateCouponDiscount(r.Context(), req.CouponCode, req.Game, subtotalIDR)
	if err != nil {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("coupon_code", err.Error()), middleware.GetRequestID(r.Context()))
		return
	}
	amountIDR := subtotalIDR - discountIDR
	if amountIDR < 1000 {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("coupon_code", "discount makes payment amount too low"), middleware.GetRequestID(r.Context()))
		return
	}

	validation, err := h.topupSvc.ValidateCustomer(r.Context(), req.Game, req.GameUID, req.GameServer)
	if err != nil {
		h.logger.Warn("create order: customer validation failed",
			slog.String("game", req.Game),
			slog.String("uid", req.GameUID),
			slog.String("server", req.GameServer),
			slog.String("error", err.Error()),
		)
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("game_uid", "UID/server tidak valid"), middleware.GetRequestID(r.Context()))
		return
	}

	orderID := uuid.New().String()
	var orderNumber string
	if h.pool != nil {
		orderNumber, err = services.GenerateOrderNumber(r.Context(), h.pool)
		if err != nil {
			h.logger.Error("generate order number", slog.String("error", err.Error()))
			apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
			return
		}
	} else {
		orderNumber = "FT-TEST-0001"
	}
	stockReserved := false
	if product.Stock > 0 {
		ok, err := h.topupSvc.DecrementProductStock(r.Context(), product.ID)
		if err != nil {
			h.logger.Error("create order: failed to decrement stock", slog.String("product_id", product.ID), slog.String("error", err.Error()))
			apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
			return
		}
		if !ok {
			h.logger.Warn("create order: product out of stock (race)", slog.String("product_id", product.ID))
			apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("product", "product is out of stock"), middleware.GetRequestID(r.Context()))
			return
		}
		stockReserved = true
	}

	digiflazzRef := orderID
	if idemKey != "" {
		digiflazzRef = "idem:" + idemKey
	}
	order := &models.Order{
		ID:             orderID,
		OrderNumber:    orderNumber,
		ProductID:      product.ID,
		UserPhone:      req.Phone,
		GameUID:        req.GameUID,
		GameServer:     req.GameServer,
		AmountIDR:      amountIDR,
		Status:         constants.StatusPending,
		Channel:        constants.ChannelWeb,
		DigiflazzRefID: digiflazzRef,
		StockReserved:  stockReserved,
	}

	restoreStock := func() {
		if stockReserved && h.topupSvc != nil {
			if err := h.topupSvc.IncrementProductStock(r.Context(), product.ID); err != nil {
				h.logger.Error("create order: failed to restore stock after failure", slog.String("product_id", product.ID), slog.String("error", err.Error()))
			}
		}
	}

	if err := h.paymentSvc.CreateOrder(r.Context(), order); err != nil {
		h.logger.Error("create order", slog.String("error", err.Error()))
		restoreStock()
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if couponCode != "" {
		claimed, err := h.claimCouponOrReferral(r.Context(), couponCode)
		if err != nil {
			h.logger.Error("create order: coupon claim failed", slog.String("coupon_code", couponCode), slog.String("error", err.Error()))
		} else if !claimed {
			// Quota drained between discount check and order creation: fail the
			// pending order and release stock instead of oversubscribing.
			_, _ = h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, constants.StatusFailed, constants.StatusPending)
			h.paymentSvc.RecordStatusChange(r.Context(), order.ID, constants.StatusPending, constants.StatusFailed, "coupon quota exhausted")
			restoreStock()
			apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("coupon_code", "coupon usage limit reached"), middleware.GetRequestID(r.Context()))
			return
		}
		if err := h.recordCouponUsage(r.Context(), order.ID, couponCode, subtotalIDR, discountIDR); err != nil {
			h.logger.Warn("create order: failed to record coupon usage", slog.String("order_id", order.ID), slog.String("coupon_code", couponCode), slog.String("error", err.Error()))
		}
	}

	// Try Snap first (snap token does not conflict with Core API)
	snapToken, snapRedirectURL, snapErr := h.paymentSvc.CreateSnapPayment(r.Context(), order)
	if snapErr != nil {
		h.logger.Warn("create snap token failed", slog.String("order_id", orderID), slog.String("error", snapErr.Error()))
	} else if snapRedirectURL != "" {
		if err := h.paymentSvc.SaveOrderSnap(r.Context(), order.ID, snapToken, snapRedirectURL); err != nil {
			h.logger.Warn("save snap checkout failed", slog.String("order_id", orderID), slog.String("error", err.Error()))
		}
	}

	qrString, qrisURL, expiryTime, err := h.paymentSvc.CreateQRIS(r.Context(), order)
	if err != nil {
		h.logger.Error("create qris failed", slog.String("order_id", orderID), slog.String("error", err.Error()))
		if snapToken == "" {
			// Neither Snap nor QRIS available — fail order, release stock + cancel.
			_, _ = h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, constants.StatusFailed, constants.StatusPending)
			h.paymentSvc.RecordStatusChange(r.Context(), order.ID, constants.StatusPending, constants.StatusFailed, "payment creation failed")
			restoreStock()
			apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
			return
		}
		// Snap succeeded but QRIS failed; continue with Snap only
		expiryTime = time.Now().Add(30 * time.Minute).Format(time.RFC3339)
	}

	orderCopy := *order
	productCopy := *product
	paymentLink := qrisURL
	if paymentLink == "" {
		paymentLink = snapRedirectURL
	}
	if paymentLink == "" {
		paymentLink = "https://sagameda.com/status?id=" + orderNumber
	}
	if qrString != "" {
		paymentLink = "https://sagameda.com/status?id=" + orderNumber
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				h.logger.Error("order notification panicked", slog.String("order_id", orderCopy.ID), slog.Any("panic", r))
			}
		}()
		ctx, cancel := context.WithTimeout(h.rootCtx, 10*time.Second)
		defer cancel()
		if err := h.notifySvc.SendOrderConfirmation(ctx, &orderCopy, &productCopy, orderCopy.UserPhone, paymentLink); err != nil {
			h.logger.Error("failed to send notification", slog.String("order_id", orderCopy.ID), slog.String("error", err.Error()))
		}
	}()

	apperrors.WriteSuccess(w, http.StatusCreated, map[string]any{
		"order_id":          orderID,
		"order_number":      orderNumber,
		"amount_idr":        order.AmountIDR,
		"subtotal_idr":      subtotalIDR,
		"discount_idr":      discountIDR,
		"coupon_code":       couponCode,
		"qr_string":         qrString,
		"qris_url":          qrisURL,
		"snap_token":        snapToken,
		"snap_redirect_url": snapRedirectURL,
		"expiry_time":       expiryTime,
		"validation":        validation,
	}, middleware.GetRequestID(r.Context()))
}

// publicOrderView masks identifiers that must require ownership proof.
// order_number is sequential (FT-YYYYMMDD-NNNN), so knowing it alone must
// not reveal phone, serial number, supplier ref, or payment links.
type publicOrderView struct {
	ID             string    `json:"id"`
	OrderNumber    string    `json:"order_number"`
	OrderType      string    `json:"order_type"`
	ListingID      string    `json:"listing_id,omitempty"`
	ProductID      string    `json:"product_id"`
	AmountIDR      int       `json:"amount_idr"`
	Status         string    `json:"status"`
	Channel        string    `json:"channel"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	PaymentExpires *time.Time `json:"payment_expires_at,omitempty"`
}

func maskPhone(p string) string {
	p = strings.TrimSpace(p)
	if len(p) <= 4 {
		return ""
	}
	return strings.Repeat("*", max(0, len(p)-4)) + p[len(p)-4:]
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

func (h *OrderHandler) GetOrder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	order, err := h.paymentSvc.GetOrder(r.Context(), id)
	if err != nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}
	h.expirePendingOrderIfNeeded(r.Context(), order)

	// Owner gets full detail (incl. game UID, SN, snap link) only with the
	// order's own phone as proof. Sequential order_number lookups without
	// ?phone= get the masked view — status/amount only.
	phoneProof := strings.TrimSpace(r.URL.Query().Get("phone"))
	isOwner := phoneProof != "" && phoneProof == order.UserPhone
	isUUIDLookup := isUUID(id) && id == order.ID

	if isOwner {
		response := map[string]any{
			"id":                 order.ID,
			"order_number":       order.OrderNumber,
			"order_type":         order.OrderType,
			"listing_id":         order.ListingID,
			"product_id":         order.ProductID,
			"product_game":       "",
			"user_phone":         order.UserPhone,
			"game_uid":           order.GameUID,
			"game_server":        order.GameServer,
			"amount_idr":         order.AmountIDR,
			"status":             order.Status,
			"midtrans_order_id":  order.MidtransOrderID,
			"channel":            order.Channel,
			"serial_number":      order.SerialNumber,
			"created_at":         order.CreatedAt,
			"updated_at":         order.UpdatedAt,
			"payment_expires_at": nil,
			"snap_token":         "",
			"snap_redirect_url":  "",
		}
		// "Beli lagi" needs the game slug; product read is best-effort so a
		// missing product never breaks the status page.
		if order.OrderType != constants.OrderTypeJBAccount && h.topupSvc != nil && order.ProductID != "" {
			if product, err := h.topupSvc.GetProduct(r.Context(), order.ProductID); err == nil && product != nil {
				response["product_game"] = product.Game
			}
		}
		if order.Status == constants.StatusPending {
			response["payment_expires_at"] = order.CreatedAt.Add(30 * time.Minute)
			if snapData, err := h.paymentSvc.GetOrderSnap(r.Context(), order.ID); err == nil && snapData != nil {
				response["snap_token"] = snapData.SnapToken
				response["snap_redirect_url"] = snapData.SnapRedirectURL
			}
		}
		apperrors.WriteSuccess(w, http.StatusOK, response, middleware.GetRequestID(r.Context()))
		return
	}

	if !isUUIDLookup {
		// order_number / digiflazz_ref lookup without proof: require phone.
		if phoneProof == "" {
			apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("phone", "phone is required to view this order"), middleware.GetRequestID(r.Context()))
			return
		}
		if phoneProof != order.UserPhone {
			apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
			return
		}
	}

	// UUID lookup without proof, or non-owner: masked view only.
	view := publicOrderView{
		ID: order.ID, OrderNumber: order.OrderNumber, OrderType: order.OrderType,
		ListingID: order.ListingID, ProductID: order.ProductID, AmountIDR: order.AmountIDR,
		Status: order.Status, Channel: order.Channel, CreatedAt: order.CreatedAt, UpdatedAt: order.UpdatedAt,
	}
	if order.Status == constants.StatusPending {
		exp := order.CreatedAt.Add(30 * time.Minute)
		view.PaymentExpires = &exp
	}
	apperrors.WriteSuccess(w, http.StatusOK, view, middleware.GetRequestID(r.Context()))
}

func (h *OrderHandler) calculateCouponDiscount(ctx context.Context, code, game string, subtotal int) (int, string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return 0, "", nil
	}
	if h.pool == nil {
		return 0, "", nil
	}

	var discountType, couponGame string
	var discountValue, minOrder, maxDiscount, maxUses, usedCount int
	err := h.pool.QueryRow(ctx, `
		SELECT discount_type, discount_value, min_order_idr, max_discount_idr, max_uses, used_count, game
		FROM coupons
		WHERE code = $1 AND is_active = true
		  AND (starts_at IS NULL OR starts_at <= NOW())
		  AND (expires_at IS NULL OR expires_at >= NOW())
	`, code).Scan(&discountType, &discountValue, &minOrder, &maxDiscount, &maxUses, &usedCount, &couponGame)
	if err != nil {
		if err == pgx.ErrNoRows {
			return h.calculateReferralDiscount(ctx, code, subtotal)
		}
		return 0, "", fmt.Errorf("coupon check failed")
	}
	if couponGame != "" && couponGame != game {
		return 0, "", fmt.Errorf("coupon is not valid for this game")
	}
	if subtotal < minOrder {
		return 0, "", fmt.Errorf("minimum order for coupon is Rp %s", formatIDR(minOrder))
	}
	if maxUses > 0 && usedCount >= maxUses {
		return 0, "", fmt.Errorf("coupon usage limit reached")
	}

	discount := discountValue
	if discountType == "percent" {
		discount = subtotal * discountValue / 100
		if maxDiscount > 0 && discount > maxDiscount {
			discount = maxDiscount
		}
	}
	if discount <= 0 {
		return 0, "", fmt.Errorf("coupon discount is invalid")
	}
	if discount >= subtotal {
		discount = subtotal - 1000
	}
	return discount, code, nil
}

func (h *OrderHandler) calculateReferralDiscount(ctx context.Context, code string, subtotal int) (int, string, error) {
	if h.referralCodeRepo == nil {
		return 0, "", fmt.Errorf("coupon not found or inactive")
	}
	referral, err := h.referralCodeRepo.GetByCode(ctx, code)
	if err != nil {
		return 0, "", fmt.Errorf("referral code check failed")
	}
	if referral == nil {
		return 0, "", fmt.Errorf("coupon not found or inactive")
	}
	if referral.MaxUses > 0 && referral.UsedCount >= referral.MaxUses {
		return 0, "", fmt.Errorf("referral code usage limit reached")
	}
	if subtotal < referral.MinOrderIDR {
		return 0, "", fmt.Errorf("minimum order for referral code is Rp %s", formatIDR(referral.MinOrderIDR))
	}
	discount := referral.DiscountIDR
	if discount <= 0 {
		return 0, "", fmt.Errorf("referral code discount is invalid")
	}
	if discount >= subtotal {
		discount = subtotal - 1000
	}
	return discount, code, nil
}

// claimCouponOrReferral atomically increments usage only while under quota.
// Returns false when the code is exhausted/invalid at claim time.
func (h *OrderHandler) claimCouponOrReferral(ctx context.Context, code string) (bool, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if h.pool == nil || code == "" {
		return true, nil
	}
	tag, err := h.pool.Exec(ctx, `
		UPDATE coupons SET used_count = used_count + 1, updated_at = NOW()
		WHERE code = $1 AND is_active = true
		  AND (max_uses = 0 OR max_uses IS NULL OR used_count < max_uses)
	`, code)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}
	if h.referralCodeRepo == nil {
		return false, nil
	}
	if ref, err := h.referralCodeRepo.GetByCode(ctx, code); err != nil {
		return false, err
	} else if ref == nil {
		return false, nil
	}
	tag2, err := h.pool.Exec(ctx, `
		UPDATE referral_codes SET used_count = used_count + 1
		WHERE code = $1 AND is_active = true
		  AND (max_uses = 0 OR max_uses IS NULL OR used_count < max_uses)
	`, code)
	if err != nil {
		return false, err
	}
	return tag2.RowsAffected() > 0, nil
}

func (h *OrderHandler) recordCouponUsage(ctx context.Context, orderID, code string, subtotal, discount int) error {
	if h.pool == nil || code == "" {
		return nil
	}
	_, err := h.pool.Exec(ctx, `
		UPDATE orders SET subtotal_idr = $1, discount_idr = $2, coupon_code = $3 WHERE id = $4
	`, subtotal, discount, code, orderID)
	if err != nil {
		return err
	}
	if h.referralCodeRepo != nil {
		referral, err := h.referralCodeRepo.GetByCode(ctx, code)
		if err != nil {
			return err
		}
		if referral != nil {
			// Usage already claimed atomically by claimCouponOrReferral.
			return h.referralCodeRepo.ApplyToOrder(ctx, orderID, referral.ID, discount)
		}
	}
	return nil
}

func formatIDR(amount int) string {
	s := strconv.FormatInt(int64(amount), 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func (h *OrderHandler) LookupOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GameUID string `json:"game_uid"`
		Phone   string `json:"phone"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		drainBody(r)
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}

	if req.GameUID == "" || req.Phone == "" {
		drainBody(r)
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("input", "game_uid and phone are required"), middleware.GetRequestID(r.Context()))
		return
	}

	order, err := h.paymentSvc.GetOrderByUIDAndPhone(r.Context(), req.GameUID, req.Phone)
	if err != nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}

	// UID+phone is ownership proof, but never echo back raw serial/supplier refs.
	response := map[string]any{
		"id": order.ID, "order_number": order.OrderNumber, "order_type": order.OrderType,
		"listing_id": order.ListingID, "product_id": order.ProductID,
		"user_phone": maskPhone(order.UserPhone), "game_uid": order.GameUID,
		"game_server": order.GameServer, "amount_idr": order.AmountIDR, "status": order.Status,
		"channel": order.Channel, "created_at": order.CreatedAt, "updated_at": order.UpdatedAt,
		"payment_expires_at": nil, "snap_token": "", "snap_redirect_url": "",
	}
	if order.Status == constants.StatusPending {
		response["payment_expires_at"] = order.CreatedAt.Add(30 * time.Minute)
		if snapData, err := h.paymentSvc.GetOrderSnap(r.Context(), order.ID); err == nil && snapData != nil {
			response["snap_token"] = snapData.SnapToken
			response["snap_redirect_url"] = snapData.SnapRedirectURL
		}
	}
	apperrors.WriteSuccess(w, http.StatusOK, response, middleware.GetRequestID(r.Context()))
}

func (h *OrderHandler) RecentOrders(w http.ResponseWriter, r *http.Request) {
	phone := r.URL.Query().Get("phone")
	if phone == "" {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("phone", "phone is required"), middleware.GetRequestID(r.Context()))
		return
	}

	limit := 3
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 10 {
			limit = n
		}
	}

	orders, err := h.paymentSvc.GetRecentOrdersByPhone(r.Context(), phone, limit)
	if err != nil {
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}

	out := make([]publicOrderView, 0, len(orders))
	for i := range orders {
		o := &orders[i]
		view := publicOrderView{
			ID: o.ID, OrderNumber: o.OrderNumber, OrderType: o.OrderType,
			ListingID: o.ListingID, ProductID: o.ProductID, AmountIDR: o.AmountIDR,
			Status: o.Status, Channel: o.Channel, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt,
		}
		if o.Status == constants.StatusPending {
			exp := o.CreatedAt.Add(30 * time.Minute)
			view.PaymentExpires = &exp
		}
		out = append(out, view)
	}
	apperrors.WriteSuccess(w, http.StatusOK, out, middleware.GetRequestID(r.Context()))
}

// PublicLoyalty returns the caller's own referral codes + point balance for
// ?phone=. Phone is the only credential (same proof level as RecentOrders);
// rate-limited at route. Never echoes owner_phone back.
func (h *OrderHandler) PublicLoyalty(w http.ResponseWriter, r *http.Request) {
	phone := strings.TrimSpace(r.URL.Query().Get("phone"))
	if phone == "" || !rePhone.MatchString(phone) {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("phone", "phone is required"), middleware.GetRequestID(r.Context()))
		return
	}
	if h.referralCodeRepo == nil {
		apperrors.WriteSuccess(w, http.StatusOK, map[string]any{"points": 0, "codes": []any{}}, middleware.GetRequestID(r.Context()))
		return
	}
	balance, err := h.referralCodeRepo.PointBalanceByPhone(r.Context(), phone)
	if err != nil {
		h.logger.Error("public loyalty balance", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	codes, err := h.referralCodeRepo.GetByOwnerPhone(r.Context(), phone)
	if err != nil {
		h.logger.Error("public loyalty codes", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	type codeView struct {
		Code          string `json:"code"`
		DiscountIDR   int    `json:"discount_idr"`
		RewardPoints  int    `json:"reward_points"`
		MinOrderIDR   int    `json:"min_order_idr"`
		MaxUses       int    `json:"max_uses"`
		UsedCount     int    `json:"used_count"`
		IsActive      bool   `json:"is_active"`
	}
	views := make([]codeView, 0, len(codes))
	for _, c := range codes {
		views = append(views, codeView{c.Code, c.DiscountIDR, c.RewardPoints, c.MinOrderIDR, c.MaxUses, c.UsedCount, c.IsActive})
	}
	apperrors.WriteSuccess(w, http.StatusOK, map[string]any{"points": balance, "codes": views}, middleware.GetRequestID(r.Context()))
}

// ValidateCustomer is the public "Cek ID" helper: same shape rules as order
// create, then a supplier inquiry. Advisory only — order create still validates
// on its own, so a supplier outage here never blocks checkout.
func (h *OrderHandler) ValidateCustomer(w http.ResponseWriter, r *http.Request) {
	game := strings.TrimSpace(r.URL.Query().Get("game"))
	uid := strings.TrimSpace(r.URL.Query().Get("game_uid"))
	server := strings.TrimSpace(r.URL.Query().Get("game_server"))

	if err := validateGameTarget(game, uid, server); err != nil {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("input", err.Error()), middleware.GetRequestID(r.Context()))
		return
	}
	if h.topupSvc == nil {
		apperrors.WriteError(w, http.StatusServiceUnavailable, apperrors.NewError("SERVICE_UNAVAILABLE", "gagal mengecek ID"), middleware.GetRequestID(r.Context()))
		return
	}

	key := game + "|" + uid + "|" + server
	if cached := h.getValidateCache(key); cached != nil {
		apperrors.WriteSuccess(w, http.StatusOK, validationView(cached), middleware.GetRequestID(r.Context()))
		return
	}

	result, err := h.topupSvc.ValidateCustomer(r.Context(), game, uid, server)
	if err != nil && result == nil {
		h.logger.Warn("validate customer: supplier check failed",
			slog.String("game", game),
			slog.String("error", err.Error()),
		)
		apperrors.WriteError(w, http.StatusBadGateway, apperrors.NewError("SUPPLIER_ERROR", "gagal mengecek ID"), middleware.GetRequestID(r.Context()))
		return
	}
	if result == nil {
		result = &services.CustomerValidationResult{Checked: false, Valid: true}
	}
	h.setValidateCache(key, result)
	apperrors.WriteSuccess(w, http.StatusOK, validationView(result), middleware.GetRequestID(r.Context()))
}

// validationView never leaks anything beyond the four supplier fields.
func validationView(v *services.CustomerValidationResult) map[string]any {
	return map[string]any{
		"checked": v.Checked,
		"valid":   v.Valid,
		"message": v.Message,
		"sn":      v.SN,
	}
}

func (h *OrderHandler) getValidateCache(key string) *services.CustomerValidationResult {
	h.validateCacheMu.Lock()
	defer h.validateCacheMu.Unlock()
	entry, ok := h.validateCache[key]
	if !ok || time.Now().After(entry.expiresAt) {
		delete(h.validateCache, key)
		return nil
	}
	return entry.result
}

func (h *OrderHandler) setValidateCache(key string, result *services.CustomerValidationResult) {
	h.validateCacheMu.Lock()
	defer h.validateCacheMu.Unlock()
	if h.validateCache == nil {
		h.validateCache = make(map[string]validateCacheEntry)
	}
	now := time.Now()
	for k, entry := range h.validateCache {
		if now.After(entry.expiresAt) {
			delete(h.validateCache, k)
		}
	}
	if len(h.validateCache) >= validateCacheMaxSize {
		return
	}
	h.validateCache[key] = validateCacheEntry{result: result, expiresAt: now.Add(validateCacheTTL)}
}

func (h *OrderHandler) CancelOrder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	order, err := h.paymentSvc.GetOrder(r.Context(), id)
	if err != nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}

	// Require phone proof when caller did not use the UUID, or supplied ?phone=.
	phoneProof := strings.TrimSpace(r.URL.Query().Get("phone"))
	if phoneProof != "" && phoneProof != order.UserPhone {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}
	if !isUUID(id) && phoneProof == "" {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("phone", "phone is required to cancel this order"), middleware.GetRequestID(r.Context()))
		return
	}

	if order.Status != constants.StatusPending {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("status", "only pending orders can be cancelled"), middleware.GetRequestID(r.Context()))
		return
	}

	if err := h.paymentSvc.CancelTransaction(order.ID); err != nil {
		h.logger.Warn("cancel order: midtrans cancel failed (may be already expired)", slog.String("order_id", order.ID), slog.String("error", err.Error()))
	}

	claimed, err := h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, constants.StatusCancelled, constants.StatusPending)
	if err != nil {
		h.logger.Error("cancel order: update status failed", slog.String("order_id", order.ID), slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if !claimed {
		apperrors.WriteError(w, http.StatusConflict, apperrors.FieldError("status", "order already changed"), middleware.GetRequestID(r.Context()))
		return
	}

	if order.OrderType == constants.OrderTypeJBAccount && h.listingRepo != nil && order.ListingID != "" {
		if err := h.listingRepo.ReleaseReservation(r.Context(), order.ListingID, order.ID); err != nil {
			h.logger.Warn("cancel order: failed to release JB reservation", slog.String("order_id", id), slog.String("listing_id", order.ListingID), slog.String("error", err.Error()))
		}
	}
	if order.StockReserved && h.topupSvc != nil {
		if err := h.topupSvc.IncrementProductStock(r.Context(), order.ProductID); err != nil {
			h.logger.Warn("cancel order: failed to restore stock", slog.String("order_id", id), slog.String("product_id", order.ProductID), slog.String("error", err.Error()))
		}
	}

	h.paymentSvc.RecordStatusChange(r.Context(), order.ID, order.Status, constants.StatusCancelled, "user cancelled")

	orderCopy := *order
	go func() {
		defer func() {
			if r := recover(); r != nil {
				h.logger.Error("cancel notification panicked", slog.String("order_id", orderCopy.ID), slog.Any("panic", r))
			}
		}()
		msg := "Order " + orderCopy.ID + " telah dibatalkan. Jika sudah terlanjur bayar, hubungi admin untuk refund."
		if err := h.notifySvc.SendNotification(orderCopy.UserPhone, msg); err != nil {
			h.logger.Error("cancel order: failed to notify user", slog.String("order_id", orderCopy.ID), slog.String("error", err.Error()))
		}
	}()

	apperrors.WriteSuccess(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "order cancelled",
	}, middleware.GetRequestID(r.Context()))
}

func (h *OrderHandler) findIdempotentOrder(ctx context.Context, key string) *models.Order {
	if h.pool == nil || key == "" {
		return nil
	}
	var order models.Order
	err := h.pool.QueryRow(ctx, `
		SELECT id, order_number, COALESCE(order_type,'topup'), COALESCE(listing_id::text,''), COALESCE(product_id::text,''),
		       user_phone, game_uid, game_server, amount_idr, status, channel, digiflazz_ref_id, created_at, updated_at
		FROM orders
		WHERE digiflazz_ref_id = $1 AND status IN ('pending','paid','processing')
		ORDER BY created_at DESC LIMIT 1
	`, "idem:"+key).Scan(&order.ID, &order.OrderNumber, &order.OrderType, &order.ListingID, &order.ProductID,
		&order.UserPhone, &order.GameUID, &order.GameServer, &order.AmountIDR, &order.Status, &order.Channel,
		&order.DigiflazzRefID, &order.CreatedAt, &order.UpdatedAt)
	if err != nil {
		return nil
	}
	return &order
}

func (h *OrderHandler) expirePendingOrderIfNeeded(ctx context.Context, order *models.Order) {
	if order == nil || order.Status != constants.StatusPending || order.CreatedAt.IsZero() {
		return
	}
	if time.Since(order.CreatedAt) < 30*time.Minute {
		return
	}

	updated, err := h.paymentSvc.UpdateOrderStatusIf(ctx, order.ID, constants.StatusExpired, constants.StatusPending)
	if err != nil {
		h.logger.Warn("get order: failed to expire stale pending order", slog.String("order_id", order.ID), slog.String("error", err.Error()))
		return
	}
	if !updated {
		return
	}

	if order.OrderType == constants.OrderTypeJBAccount && h.listingRepo != nil && order.ListingID != "" {
		if err := h.listingRepo.ReleaseReservation(ctx, order.ListingID, order.ID); err != nil {
			h.logger.Warn("get order: failed to release JB reservation for expired order", slog.String("order_id", order.ID), slog.String("listing_id", order.ListingID), slog.String("error", err.Error()))
		}
	}
	if order.StockReserved {
		if err := h.topupSvc.IncrementProductStock(ctx, order.ProductID); err != nil {
			h.logger.Warn("get order: failed to restore stock for expired order", slog.String("order_id", order.ID), slog.String("product_id", order.ProductID), slog.String("error", err.Error()))
		}
	}
	if err := h.paymentSvc.CancelTransaction(order.ID); err != nil {
		h.logger.Warn("get order: midtrans cancel failed for expired order", slog.String("order_id", order.ID), slog.String("error", err.Error()))
	}
	h.paymentSvc.RecordStatusChange(ctx, order.ID, constants.StatusPending, constants.StatusExpired, "expired during status check")
	order.Status = constants.StatusExpired
}

var (
	reNumeric     = regexp.MustCompile(`^\d{4,20}$`)
	reNumericPair = regexp.MustCompile(`^\d+\|\d+$`)
	reServerCode  = regexp.MustCompile(`^[A-Za-z0-9_-]{2,32}$`)
	rePhone       = regexp.MustCompile(`^(0|62)\d{8,13}$`)
)

// validateGameTarget checks game + UID + server shape. Shared by order create
// and the public "Cek ID" endpoint so both apply identical rules.
func validateGameTarget(game, uid, server string) error {
	if !constants.ValidGames[game] {
		return &validationError{field: "game", message: "unsupported game"}
	}
	if uid == "" {
		return &validationError{field: "game_uid", message: "is required"}
	}
	if constants.ServerRequiredGames[game] {
		if server == "" {
			return &validationError{field: "game_server", message: "is required for this game"}
		}
		if game == constants.GameMobileLegends {
			if !reNumericPair.MatchString(uid + "|" + server) {
				return &validationError{field: "game_uid", message: "must be numeric|numeric format (e.g. 12345|1234)"}
			}
		} else {
			if !reNumeric.MatchString(uid) {
				return &validationError{field: "game_uid", message: "must be numeric"}
			}
			if !reServerCode.MatchString(server) {
				return &validationError{field: "game_server", message: "must be 2-32 letters, numbers, underscore, or dash"}
			}
		}
	} else if game == constants.GamePulsa || game == constants.GameGopay {
		if !rePhone.MatchString(uid) {
			return &validationError{field: "game_uid", message: "must be valid Indonesian phone (08xxx or 628xxx, 10-15 digits)"}
		}
	} else {
		if !reNumeric.MatchString(uid) {
			return &validationError{field: "game_uid", message: "must be numeric"}
		}
	}
	return nil
}

func validateOrderInput(req struct {
	Game       string `json:"game"`
	GameUID    string `json:"game_uid"`
	GameServer string `json:"game_server"`
	ProductID  string `json:"product_id"`
	ItemQty    int    `json:"item_qty"`
	Phone      string `json:"phone"`
}) error {
	if err := validateGameTarget(req.Game, req.GameUID, req.GameServer); err != nil {
		return err
	}
	if !rePhone.MatchString(req.Phone) {
		return &validationError{field: "phone", message: "must be valid Indonesian number (08xxx or 628xxx, 10-15 digits)"}
	}
	if req.ProductID == "" && req.ItemQty <= 0 {
		return &validationError{field: "product_id", message: "either product_id or item_qty is required"}
	}
	return nil
}

type validationError struct {
	field   string
	message string
}

func (e *validationError) Error() string {
	return e.field + ": " + e.message
}

func drainBody(r *http.Request) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
}
