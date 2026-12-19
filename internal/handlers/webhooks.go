package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // required by Digiflazz webhook signature scheme
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/topup-store/internal/apperrors"
	"github.com/topup-store/internal/constants"
	"github.com/topup-store/internal/middleware"
	"github.com/topup-store/internal/models"
	"github.com/topup-store/internal/repositories"
	"github.com/topup-store/internal/services"
)

type WebhookHandler struct {
	paymentSvc             services.PaymentServiceInterface
	topupSvc               services.TopupServiceInterface
	notifySvc              services.NotifyServiceInterface
	listingRepo            repositories.AccountListingRepository
	webhookRepo            repositories.WebhookRepository
	midtransKey            string
	digiflazzUser          string
	digiflazzAPIKey        string
	digiflazzWebhookSecret string
	rootCtx                context.Context
	logger                 *slog.Logger
}

func NewWebhookHandler(paymentSvc services.PaymentServiceInterface, topupSvc services.TopupServiceInterface, notifySvc services.NotifyServiceInterface, listingRepo repositories.AccountListingRepository, webhookRepo repositories.WebhookRepository, midtransKey, digiflazzUser, digiflazzAPIKey, digiflazzWebhookSecret string, rootCtx context.Context, logger *slog.Logger) *WebhookHandler {
	return &WebhookHandler{
		paymentSvc:             paymentSvc,
		topupSvc:               topupSvc,
		notifySvc:              notifySvc,
		listingRepo:            listingRepo,
		webhookRepo:            webhookRepo,
		midtransKey:            midtransKey,
		digiflazzUser:          digiflazzUser,
		digiflazzAPIKey:        digiflazzAPIKey,
		digiflazzWebhookSecret: digiflazzWebhookSecret,
		rootCtx:                rootCtx,
		logger:                 logger,
	}
}

func (h *WebhookHandler) Midtrans(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Error("midtrans webhook: failed to read body", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("body", "failed to read request body"), middleware.GetRequestID(r.Context()))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(rawBody))

	var payload struct {
		OrderID           string `json:"order_id"`
		StatusCode        string `json:"status_code"`
		GrossAmount       string `json:"gross_amount"`
		SignatureKey      string `json:"signature_key"`
		TransactionStatus string `json:"transaction_status"`
		FraudStatus       string `json:"fraud_status"`
	}

	if err := json.Unmarshal(rawBody, &payload); err != nil {
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), r.Header.Get("X-Signature"), r.UserAgent(), "failed", "invalid json")
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("payload", "invalid payload"), middleware.GetRequestID(r.Context()))
		return
	}

	if !h.verifySignature(payload) {
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "failed", "invalid signature")
		h.logger.Warn("midtrans webhook: invalid signature", slog.String("order_id", payload.OrderID))
		apperrors.WriteError(w, http.StatusUnauthorized, apperrors.FieldError("signature", "invalid signature"), middleware.GetRequestID(r.Context()))
		return
	}

	if processed, err := h.webhookRepo.IsWebhookProcessed(r.Context(), "midtrans", payload.SignatureKey); err != nil {
		h.logger.Error("midtrans webhook: idempotency check failed", slog.String("error", err.Error()))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"status":"error"}`))
		return
	} else if processed {
		h.logger.Info("midtrans webhook: duplicate signature, skipping", slog.String("order_id", payload.OrderID))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	if strings.HasPrefix(payload.OrderID, "payment_notif_test") {
		h.logger.Info("midtrans webhook: test notification received, ignoring")
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "test notification")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	order, err := h.paymentSvc.GetOrder(r.Context(), payload.OrderID)
	if err != nil {
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "order not found")
		h.logger.Warn("midtrans webhook: order not found", slog.String("order_id", payload.OrderID))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"status":"error"}`))
		return
	}

	// Gross amount must match order amount; signature alone is not enough
	// if a stale/replayed notification carries a different amount.
	if gross, perr := strconv.ParseFloat(strings.TrimSpace(payload.GrossAmount), 64); perr == nil {
		if int64(gross) != int64(order.AmountIDR) {
			h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "failed", "gross_amount mismatch")
			h.logger.Warn("midtrans webhook: gross_amount mismatch", slog.String("order_id", payload.OrderID), slog.Int("expected", order.AmountIDR), slog.String("got", payload.GrossAmount))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"status":"error"}`))
			return
		}
	}

	newStatus := h.mapTransactionStatus(payload.TransactionStatus, payload.FraudStatus)
	if newStatus == "" {
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "unmapped status")
		h.logger.Warn("midtrans webhook: unmapped status", slog.String("status", payload.TransactionStatus), slog.String("order_id", payload.OrderID))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	if order.Status == newStatus {
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "already in status")
		h.logger.Info("midtrans webhook: order already in status", slog.String("order_id", order.ID), slog.String("order_number", order.OrderNumber), slog.String("status", newStatus))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	oldStatus := order.Status
	transitioned := false
	if order.Status == constants.StatusPending || order.Status == constants.StatusPaid || order.Status == constants.StatusProcessing {
		claimed, cerr := h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, newStatus, oldStatus)
		if cerr != nil {
			h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "failed", cerr.Error())
			h.logger.Error("midtrans webhook: failed to update order", slog.String("order_id", order.ID), slog.String("order_number", order.OrderNumber), slog.String("error", cerr.Error()))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"status":"error"}`))
			return
		}
		transitioned = claimed
		if !claimed {
			h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "status changed concurrently")
			h.logger.Info("midtrans webhook: CAS lost, skipping side effects", slog.String("order_id", order.ID), slog.String("from", oldStatus), slog.String("to", newStatus))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok"}`))
			return
		}
	} else {
		// Terminal states (success/failed/expired/cancelled) are never overwritten.
		h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "skipped", "terminal status")
		h.logger.Info("midtrans webhook: terminal order, ignoring", slog.String("order_id", order.ID), slog.String("status", order.Status))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
		return
	}
	_ = transitioned

	h.paymentSvc.RecordStatusChange(r.Context(), order.ID, oldStatus, newStatus, "midtrans webhook")
	h.logWebhook(r.Context(), "midtrans", payload.OrderID, string(rawBody), payload.SignatureKey, r.UserAgent(), "processed", "")

	if err := h.webhookRepo.MarkWebhookProcessed(r.Context(), "midtrans", payload.SignatureKey); err != nil {
		h.logger.Error("midtrans webhook: failed to mark processed", slog.String("error", err.Error()))
	}

	if newStatus == constants.StatusPaid && order.OrderType == constants.OrderTypeJBAccount {
		// JB: payment received -> listing awaits admin handover. Never Digiflazz.
		if h.listingRepo != nil && order.ListingID != "" {
			if err := h.listingRepo.MarkPaidHandover(r.Context(), order.ListingID); err != nil {
				h.logger.Error("jb paid: mark handover failed", slog.String("error", err.Error()))
			}
		}
		orderCopy := *order
		go func() {
			defer func() {
				if rec := recover(); rec != nil {
					h.logger.Error("jb paid notify panicked", slog.Any("panic", rec))
				}
			}()
			ctx, cancel := context.WithTimeout(h.rootCtx, 30*time.Second)
			defer cancel()
			if h.listingRepo != nil && orderCopy.ListingID != "" {
				if listing, err := h.listingRepo.GetByID(ctx, orderCopy.ListingID); err == nil && listing != nil {
					if err := h.notifySvc.SendJBPaid(ctx, &orderCopy, listing, orderCopy.UserPhone); err != nil {
						h.logger.Error("jb paid notify failed", slog.String("error", err.Error()))
					}
				}
			}
		}()
		h.logger.Info("jb order paid, awaiting handover", slog.String("order_id", order.ID), slog.String("listing_id", order.ListingID))
	} else if newStatus == constants.StatusPaid {
		orderCopy := *order
		go func() {
			defer func() {
				if r := recover(); r != nil {
					h.logger.Error("topup process panicked", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.Any("panic", r))
				}
			}()
			ctx, cancel := context.WithTimeout(h.rootCtx, 2*time.Minute)
			defer cancel()
			if err := h.topupSvc.ProcessOrder(ctx, orderCopy.ID); err != nil {
				h.logger.Error("topup process failed", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.String("error", err.Error()))
				return
			}
			h.logger.Info("topup processed successfully", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber))
		}()
	}

	// JB unpaid terminal states release the reservation.
	if order.OrderType == constants.OrderTypeJBAccount && (newStatus == constants.StatusFailed || newStatus == constants.StatusExpired) {
		if h.listingRepo != nil && order.ListingID != "" {
			if err := h.listingRepo.ReleaseReservation(r.Context(), order.ListingID, order.ID); err != nil {
				h.logger.Error("jb webhook: release reservation failed", slog.String("order_id", order.ID), slog.String("error", err.Error()))
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func (h *WebhookHandler) verifySignature(payload struct {
	OrderID           string `json:"order_id"`
	StatusCode        string `json:"status_code"`
	GrossAmount       string `json:"gross_amount"`
	SignatureKey      string `json:"signature_key"`
	TransactionStatus string `json:"transaction_status"`
	FraudStatus       string `json:"fraud_status"`
}) bool {
	hashString := fmt.Sprintf("%s%s%s%s", payload.OrderID, payload.StatusCode, payload.GrossAmount, h.midtransKey)
	hash := sha512.New()
	hash.Write([]byte(hashString))
	expectedSig := hex.EncodeToString(hash.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(payload.SignatureKey), []byte(expectedSig)) == 1
}

func (h *WebhookHandler) mapTransactionStatus(txStatus, fraudStatus string) string {
	switch txStatus {
	case "capture":
		if fraudStatus == "accept" {
			return constants.StatusPaid
		}
	case "settlement":
		return constants.StatusPaid
	case "authorize":
		return constants.StatusPending
	case "pending":
		return constants.StatusPending
	case "deny", "expire", "cancel":
		return constants.StatusFailed
	}
	return ""
}

func (h *WebhookHandler) Digiflazz(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		h.logger.Error("digiflazz webhook: failed to read body", slog.String("error", err.Error()))
		w.WriteHeader(http.StatusOK)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(rawBody))

	h.logger.Info("digiflazz webhook: received",
		slog.String("x_hub_signature", r.Header.Get("X-Hub-Signature")),
		slog.String("user_agent", r.Header.Get("User-Agent")),
		slog.String("x_digiflazz_event", r.Header.Get("X-Digiflazz-Event")),
	)

	var generic map[string]any
	if err := json.Unmarshal(rawBody, &generic); err != nil {
		h.logWebhook(r.Context(), "digiflazz", "", string(rawBody), r.Header.Get("X-Hub-Signature"), r.UserAgent(), "failed", "invalid json")
		h.logger.Warn("digiflazz webhook: invalid JSON", slog.String("error", err.Error()))
		w.WriteHeader(http.StatusOK)
		return
	}

	if _, hasPing := generic["sed"]; hasPing {
		h.logger.Info("digiflazz webhook: ping event received")
		w.WriteHeader(http.StatusOK)
		return
	}

	sigHeader := r.Header.Get("X-Hub-Signature")
	if h.digiflazzWebhookSecret == "" {
		// Fail closed: without a secret any body could forge success.
		h.logger.Error("digiflazz webhook: secret not configured, rejecting")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !h.verifyDigiflazzSignature(rawBody, sigHeader) {
		refID, _ := generic["data"].(map[string]any)["ref_id"].(string)
		h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "failed", "invalid signature")
		h.logger.Warn("digiflazz webhook: invalid signature")
		apperrors.WriteError(w, http.StatusUnauthorized, apperrors.FieldError("signature", "invalid signature"), middleware.GetRequestID(r.Context()))
		return
	}

	data, ok := generic["data"].(map[string]any)
	if !ok {
		h.logWebhook(r.Context(), "digiflazz", "", string(rawBody), sigHeader, r.UserAgent(), "failed", "no data field")
		h.logger.Warn("digiflazz webhook: no data field in payload")
		w.WriteHeader(http.StatusOK)
		return
	}

	refID, _ := data["ref_id"].(string)
	status, _ := data["status"].(string)
	sn, _ := data["sn"].(string)

	idempotencyKey := sigHeader
	if idempotencyKey == "" {
		idempotencyKey = refID + "|" + status
	}
	if processed, err := h.webhookRepo.IsWebhookProcessed(r.Context(), "digiflazz", idempotencyKey); err != nil {
		h.logger.Error("digiflazz webhook: idempotency check failed", slog.String("error", err.Error()))
	} else if processed {
		h.logger.Info("digiflazz webhook: duplicate, skipping", slog.String("ref_id", refID))
		w.WriteHeader(http.StatusOK)
		return
	}

	if refID == "" {
		h.logWebhook(r.Context(), "digiflazz", "", string(rawBody), sigHeader, r.UserAgent(), "skipped", "missing ref_id")
		h.logger.Warn("digiflazz webhook: missing ref_id")
		w.WriteHeader(http.StatusOK)
		return
	}

	order, err := h.paymentSvc.GetOrder(r.Context(), refID)
	if err != nil {
		h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "order not found")
		h.logger.Warn("digiflazz webhook: order not found, skipping",
			slog.String("ref_id", refID),
		)
		w.WriteHeader(http.StatusOK)
		return
	}

	// JB orders never reach Digiflazz; ignore any stray supplier callback for them.
	if order.OrderType == constants.OrderTypeJBAccount {
		h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "jb account order")
		h.logger.Warn("digiflazz webhook: jb account order, skipping", slog.String("order_id", order.ID))
		w.WriteHeader(http.StatusOK)
		return
	}

	if status == "Sukses" {
		if order.Status == constants.StatusSuccess {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "already success")
			h.logger.Info("digiflazz webhook: order already success", slog.String("order_id", order.ID), slog.String("order_number", order.OrderNumber))
			w.WriteHeader(http.StatusOK)
			return
		}
		if order.Status != constants.StatusPaid && order.Status != constants.StatusProcessing {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "not paid/processing")
			h.logger.Info("digiflazz webhook: sukses for non-processing order, ignoring", slog.String("order_id", order.ID), slog.String("status", order.Status))
			w.WriteHeader(http.StatusOK)
			return
		}

		oldStatus := order.Status
		claimed, cerr := h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, constants.StatusSuccess, oldStatus)
		if cerr != nil {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "failed", cerr.Error())
			h.logger.Error("digiflazz webhook: failed to update order",
				slog.String("order_id", order.ID),
				slog.String("order_number", order.OrderNumber),
				slog.String("error", cerr.Error()),
			)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !claimed {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "status changed concurrently")
			w.WriteHeader(http.StatusOK)
			return
		}

		h.paymentSvc.RecordStatusChange(r.Context(), order.ID, oldStatus, constants.StatusSuccess, "digiflazz webhook")

		if sn != "" {
			if err := h.paymentSvc.UpdateOrderSerialNumber(r.Context(), order.ID, sn); err != nil {
				h.logger.Warn("digiflazz webhook: failed to save serial number",
					slog.String("order_id", order.ID),
					slog.String("order_number", order.OrderNumber),
					slog.String("error", err.Error()),
				)
			}
		}

		h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "processed", "")
		if err := h.webhookRepo.MarkWebhookProcessed(r.Context(), "digiflazz", idempotencyKey); err != nil {
			h.logger.Error("digiflazz webhook: failed to mark processed", slog.String("error", err.Error()))
		}

		orderCopy := *order
		snCopy := sn
		go func() {
			defer func() {
				if r := recover(); r != nil {
					h.logger.Error("digiflazz notify panicked", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.Any("panic", r))
				}
			}()
			product, err := h.topupSvc.GetProduct(h.rootCtx, orderCopy.ProductID)
			if err != nil {
				h.logger.Error("digiflazz webhook: failed to get product for notification", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.String("error", err.Error()))
				return
			}
			if err := h.notifySvc.SendTopupSuccess(h.rootCtx, &orderCopy, product, orderCopy.UserPhone, snCopy); err != nil {
				h.logger.Error("digiflazz webhook: failed to send notification",
					slog.String("order_id", orderCopy.ID),
					slog.String("order_number", orderCopy.OrderNumber),
					slog.String("error", err.Error()),
				)
			}
		}()

		h.logger.Info("digiflazz webhook: order marked as success",
			slog.String("order_id", order.ID),
			slog.String("order_number", order.OrderNumber),
			slog.String("sn", sn),
		)
		w.WriteHeader(http.StatusOK)
		return
	}

	if status == "Gagal" || status == "Fail" {
		if order.Status == constants.StatusFailed {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "already failed")
			h.logger.Info("digiflazz webhook: order already failed", slog.String("order_id", order.ID), slog.String("order_number", order.OrderNumber))
			w.WriteHeader(http.StatusOK)
			return
		}
		if order.Status == constants.StatusSuccess || order.Status == constants.StatusCancelled || order.Status == constants.StatusExpired {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "terminal status")
			w.WriteHeader(http.StatusOK)
			return
		}

		oldStatus := order.Status
		claimed, cerr := h.paymentSvc.UpdateOrderStatusIf(r.Context(), order.ID, constants.StatusFailed, oldStatus)
		if cerr != nil {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "failed", cerr.Error())
			h.logger.Error("digiflazz webhook: failed to update order",
				slog.String("order_id", order.ID),
				slog.String("order_number", order.OrderNumber),
				slog.String("error", cerr.Error()),
			)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !claimed {
			h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "status changed concurrently")
			w.WriteHeader(http.StatusOK)
			return
		}

		h.paymentSvc.RecordStatusChange(r.Context(), order.ID, oldStatus, constants.StatusFailed, "digiflazz webhook")
		h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "processed", "")
		if err := h.webhookRepo.MarkWebhookProcessed(r.Context(), "digiflazz", idempotencyKey); err != nil {
			h.logger.Error("digiflazz webhook: failed to mark processed", slog.String("error", err.Error()))
		}

		orderCopy := *order
		go func() {
			defer func() {
				if r := recover(); r != nil {
					h.logger.Error("digiflazz failure notify panicked", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.Any("panic", r))
				}
			}()
			product, err := h.topupSvc.GetProduct(h.rootCtx, orderCopy.ProductID)
			if err != nil {
				h.logger.Error("digiflazz webhook: failed to get product for failure notification", slog.String("order_id", orderCopy.ID), slog.String("order_number", orderCopy.OrderNumber), slog.String("error", err.Error()))
				return
			}
			if err := h.notifySvc.SendTopupFailure(h.rootCtx, &orderCopy, product, orderCopy.UserPhone); err != nil {
				h.logger.Error("digiflazz webhook: failed to send failure notification",
					slog.String("order_id", orderCopy.ID),
					slog.String("order_number", orderCopy.OrderNumber),
					slog.String("error", err.Error()),
				)
			}
		}()

		h.logger.Info("digiflazz webhook: order marked as failed",
			slog.String("order_id", order.ID),
			slog.String("order_number", order.OrderNumber),
			slog.String("status", status),
		)
		w.WriteHeader(http.StatusOK)
		return
	}

	h.logWebhook(r.Context(), "digiflazz", refID, string(rawBody), sigHeader, r.UserAgent(), "skipped", "non-success status")
	h.logger.Info("digiflazz webhook: non-success status",
		slog.String("ref_id", refID),
		slog.String("status", status),
	)
	w.WriteHeader(http.StatusOK)
}

func (h *WebhookHandler) verifyDigiflazzSignature(rawBody []byte, headerSig string) bool {
	if headerSig == "" {
		return false
	}

	expectedMAC := hmac.New(sha1.New, []byte(h.digiflazzWebhookSecret))
	expectedMAC.Write(rawBody)
	expectedSig := "sha1=" + hex.EncodeToString(expectedMAC.Sum(nil))

	return hmac.Equal([]byte(headerSig), []byte(expectedSig))
}

func (h *WebhookHandler) logWebhook(ctx context.Context, source, refID, payload, signature, userAgent, status, errMsg string) {
	log := &models.WebhookLog{
		Source:    source,
		RefID:     nilIfEmpty(refID),
		Payload:   payload,
		Signature: nilIfEmpty(signature),
		UserAgent: nilIfEmpty(userAgent),
		Status:    status,
		Error:     nilIfEmpty(errMsg),
	}
	if h.webhookRepo != nil {
		if err := h.webhookRepo.Log(ctx, log); err != nil {
			h.logger.Error("webhook: failed to log", slog.String("source", source), slog.String("error", err.Error()))
		}
	}
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
