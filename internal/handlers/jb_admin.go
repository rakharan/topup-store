package handlers

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/topup-store/internal/apperrors"
	"github.com/topup-store/internal/constants"
	"github.com/topup-store/internal/middleware"
	"github.com/topup-store/internal/models"
)

type jbListingRequest struct {
	Title            string   `json:"title"`
	Slug             string   `json:"slug"`
	FFUID            string   `json:"ff_uid"`
	Nickname         string   `json:"nickname"`
	Level            int      `json:"level"`
	RankCurrent      string   `json:"rank_current"`
	RankPeak         string   `json:"rank_peak"`
	LikedCount       int      `json:"liked_count"`
	VaultCount       int      `json:"vault_count"`
	DiamondBalance   int      `json:"diamond_balance"`
	EvoGuns          []string `json:"evo_guns"`
	RareBundles      []string `json:"rare_bundles"`
	BindSummary      []string `json:"bind_summary"`
	Description      string   `json:"description"`
	CoverURL         string   `json:"cover_url"`
	Gallery          []string `json:"gallery"`
	PriceIDR         int      `json:"price_idr"`
	CompareAtIDR     int      `json:"compare_at_idr"`
	Status           string   `json:"status"`
	PurchasePriceIDR int      `json:"purchase_price_idr"`
	SupplierName     string   `json:"supplier_name"`
	SupplierPhone    string   `json:"supplier_phone"`
	SourceNote       string   `json:"source_note"`
	HandoverRef      string   `json:"handover_ref"`
}

// validImageURL: gallery/cover must be https URLs or own uploads under
// /static/uploads/jb/ (no http, no javascript:, no other paths).
func validImageURL(s string) bool {
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "/static/uploads/jb/") {
		rest := strings.TrimPrefix(s, "/static/uploads/jb/")
		return rest != "" && !strings.Contains(rest, "/") && !strings.Contains(rest, "..")
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func sanitizeGallery(in []string) []string {
	out := make([]string, 0, len(in))
	for _, g := range in {
		g = strings.TrimSpace(g)
		if validImageURL(g) && g != "" {
			out = append(out, g)
		}
		if len(out) >= 12 {
			break
		}
	}
	return out
}

var jbUploadExts = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".webp": "image/webp",
}

// UploadJBImage: admin-only multipart upload -> /static/uploads/jb/<rand><ext>.
// ponytail: local disk. Swap for S3/CDN when single-host volume is a ceiling.
func (h *AdminHandler) UploadJBImage(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	if err := r.ParseMultipartForm(5 << 20); err != nil {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("file", "image max 5MB"), middleware.GetRequestID(r.Context()))
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("file", "file is required"), middleware.GetRequestID(r.Context()))
		return
	}
	defer file.Close()
	ext := strings.ToLower(filepath.Ext(header.Filename))
	wantCT, ok := jbUploadExts[ext]
	if !ok {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("file", "only jpg/png/webp"), middleware.GetRequestID(r.Context()))
		return
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("file", "unreadable image"), middleware.GetRequestID(r.Context()))
		return
	}
	detected := http.DetectContentType(head[:n])
	if detected != wantCT {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("file", "file content is not a valid image"), middleware.GetRequestID(r.Context()))
		return
	}
	dir := filepath.Join("web", "static", "uploads", "jb")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.logger.Error("jb upload dir", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	name := fmt.Sprintf("%x%s", rnd[:], ext)
	tmp := filepath.Join(dir, "."+name+".tmp")
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		h.logger.Error("jb upload create", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if _, err := dst.Write(head[:n]); err != nil {
		dst.Close()
		os.Remove(tmp)
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if _, err := io.Copy(dst, file); err != nil {
		dst.Close()
		os.Remove(tmp)
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if err := dst.Close(); err != nil {
		os.Remove(tmp)
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		os.Remove(tmp)
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	h.logAudit(r.Context(), r, "upload_jb_image", "account_listing", "", "", name)
	apperrors.WriteSuccess(w, http.StatusCreated, map[string]string{"url": "/static/uploads/jb/" + name}, middleware.GetRequestID(r.Context()))
}

// cleanupJBOrphanUploads deletes files under web/static/uploads/jb/ that no
// listing references and that are older than 24h (upload-then-abandoned or
// replaced). Best-effort: listing query / dir errors are logged, never fatal.
// ponytail: local-disk only; swap with object-store lifecycle when multi-host.
func (h *AdminHandler) cleanupJBOrphanUploads(ctx context.Context) {
	listings, err := h.listingRepo.ListAdmin(ctx, "")
	if err != nil {
		h.logger.Warn("jb orphan cleanup: list listings", slog.String("error", err.Error()))
		return
	}
	referenced := make(map[string]bool)
	for _, l := range listings {
		for _, u := range append([]string{l.CoverURL}, l.Gallery...) {
			if strings.HasPrefix(u, "/static/uploads/jb/") {
				referenced[strings.TrimPrefix(u, "/static/uploads/jb/")] = true
			}
		}
	}
	dir := filepath.Join("web", "static", "uploads", "jb")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			h.logger.Warn("jb orphan cleanup: read dir", slog.String("error", err.Error()))
		}
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		if e.IsDir() || referenced[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			h.logger.Warn("jb orphan cleanup: remove", slog.String("file", e.Name()), slog.String("error", err.Error()))
			continue
		}
		h.logger.Info("jb orphan cleanup: removed", slog.String("file", e.Name()))
	}
}

// CleanupJBOrphanUploads is the ticker-facing wrapper (called from main).
func (h *AdminHandler) CleanupJBOrphanUploads(ctx context.Context) {
	if h.listingRepo == nil {
		return
	}
	h.cleanupJBOrphanUploads(ctx)
}

func (h *AdminHandler) requireListingRepo(w http.ResponseWriter, r *http.Request) bool {
	if h.listingRepo == nil {
		apperrors.WriteError(w, http.StatusServiceUnavailable, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return false
	}
	return true
}

func (h *AdminHandler) ListAccountListings(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	list, err := h.listingRepo.ListAdmin(r.Context(), r.URL.Query().Get("status"))
	if err != nil {
		h.logger.Error("list jb listings", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	if list == nil {
		list = []models.AccountListing{}
	}
	apperrors.WriteSuccess(w, http.StatusOK, list, middleware.GetRequestID(r.Context()))
}

func jbSlugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteRune('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 80 {
		out = strings.Trim(out[:80], "-")
	}
	return out
}

func (h *AdminHandler) CreateAccountListing(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	var req jbListingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}
	req.FFUID = strings.TrimSpace(req.FFUID)
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("title", "title is required"), middleware.GetRequestID(r.Context()))
		return
	}
	if !reNumeric.MatchString(req.FFUID) {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("ff_uid", "ff_uid must be numeric"), middleware.GetRequestID(r.Context()))
		return
	}
	if req.PriceIDR <= 0 {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("price_idr", "price must be positive"), middleware.GetRequestID(r.Context()))
		return
	}
	if !validImageURL(req.CoverURL) {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("cover_url", "cover must be an https URL"), middleware.GetRequestID(r.Context()))
		return
	}
	req.Gallery = sanitizeGallery(req.Gallery)
	slug := jbSlugify(req.Slug)
	if slug == "" {
		slug = jbSlugify(req.Title + "-" + req.FFUID)
	}
	status := req.Status
	if status == "" {
		status = constants.ListingAvailable
	}
	l := &models.AccountListing{
		Game: "free_fire", Slug: slug, Title: req.Title, FFUID: req.FFUID,
		Nickname: req.Nickname, Level: req.Level, RankCurrent: req.RankCurrent, RankPeak: req.RankPeak,
		LikedCount: req.LikedCount, VaultCount: req.VaultCount, DiamondBalance: req.DiamondBalance,
		EvoGuns: orEmpty(req.EvoGuns), RareBundles: orEmpty(req.RareBundles), BindSummary: orEmpty(req.BindSummary),
		Description: req.Description, CoverURL: req.CoverURL, Gallery: orEmpty(req.Gallery),
		PriceIDR: req.PriceIDR, CompareAtIDR: req.CompareAtIDR, Status: status,
		PurchasePriceIDR: req.PurchasePriceIDR, SupplierName: req.SupplierName,
		SupplierPhone: req.SupplierPhone, SourceNote: req.SourceNote, HandoverRef: req.HandoverRef,
	}
	if err := h.listingRepo.Create(r.Context(), l); err != nil {
		h.logger.Error("create jb listing", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	h.logAudit(r.Context(), r, "create_jb_listing", "account_listing", l.ID, "", l.Slug)
	apperrors.WriteSuccess(w, http.StatusCreated, l, middleware.GetRequestID(r.Context()))
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (h *AdminHandler) UpdateAccountListing(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	id := r.PathValue("id")
	existing, err := h.listingRepo.GetByID(r.Context(), id)
	if err != nil || existing == nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}
	var req jbListingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}
	if strings.TrimSpace(req.Title) != "" {
		existing.Title = strings.TrimSpace(req.Title)
	}
	if !validImageURL(req.CoverURL) {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("cover_url", "cover must be an https URL"), middleware.GetRequestID(r.Context()))
		return
	}
	req.Gallery = sanitizeGallery(req.Gallery)
	existing.Nickname = req.Nickname
	existing.Level = req.Level
	existing.RankCurrent = req.RankCurrent
	existing.RankPeak = req.RankPeak
	existing.LikedCount = req.LikedCount
	existing.VaultCount = req.VaultCount
	existing.DiamondBalance = req.DiamondBalance
	existing.EvoGuns = orEmpty(req.EvoGuns)
	existing.RareBundles = orEmpty(req.RareBundles)
	existing.BindSummary = orEmpty(req.BindSummary)
	existing.Description = req.Description
	existing.CoverURL = req.CoverURL
	existing.Gallery = orEmpty(req.Gallery)
	if req.PriceIDR > 0 {
		existing.PriceIDR = req.PriceIDR
	}
	existing.CompareAtIDR = req.CompareAtIDR
	if req.Status != "" {
		existing.Status = req.Status
	}
	existing.PurchasePriceIDR = req.PurchasePriceIDR
	existing.SupplierName = req.SupplierName
	existing.SupplierPhone = req.SupplierPhone
	existing.SourceNote = req.SourceNote
	existing.HandoverRef = req.HandoverRef
	if err := h.listingRepo.Update(r.Context(), existing); err != nil {
		h.logger.Error("update jb listing", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	h.cleanupJBOrphanUploads(r.Context())
	h.logAudit(r.Context(), r, "update_jb_listing", "account_listing", id, "", existing.Slug)
	apperrors.WriteSuccess(w, http.StatusOK, existing, middleware.GetRequestID(r.Context()))
}

func (h *AdminHandler) DeleteAccountListing(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	id := r.PathValue("id")
	if err := h.listingRepo.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete jb listing", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	h.cleanupJBOrphanUploads(r.Context())
	h.logAudit(r.Context(), r, "delete_jb_listing", "account_listing", id, "", "")
	apperrors.WriteSuccess(w, http.StatusOK, map[string]string{"status": "ok"}, middleware.GetRequestID(r.Context()))
}

// JBConfirmHandover: admin marks buyer confirmed login -> sold + 3x24h garansi.
// Body: {"listing_id":"..."} or {"order_id":"..."}. Listing must be paid_handover
// (or reserved/disputed resolved back). Credentials themselves never touch DB.
func (h *AdminHandler) JBConfirmHandover(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	var req struct {
		ListingID string `json:"listing_id"`
		OrderID   string `json:"order_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.ErrInvalidInput, middleware.GetRequestID(r.Context()))
		return
	}
	var listingID string
	var order *models.Order
	if req.ListingID != "" {
		listingID = req.ListingID
	} else if req.OrderID != "" {
		o, err := h.paymentSvc.GetOrder(r.Context(), req.OrderID)
		if err != nil || o == nil {
			apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
			return
		}
		order = o
		listingID = o.ListingID
	} else {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("listing_id", "listing_id or order_id is required"), middleware.GetRequestID(r.Context()))
		return
	}
	if listingID == "" {
		apperrors.WriteError(w, http.StatusBadRequest, apperrors.FieldError("listing_id", "order has no listing"), middleware.GetRequestID(r.Context()))
		return
	}
	listing, err := h.listingRepo.GetByID(r.Context(), listingID)
	if err != nil || listing == nil {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}
	garansiUntil := time.Now().Add(72 * time.Hour)
	if err := h.listingRepo.MarkSold(r.Context(), listingID, garansiUntil); err != nil {
		h.logger.Error("jb mark sold failed", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	// Order success only when resolved via order; listing-only confirm still
	// completes its reserved order if present.
	targetOrderID := req.OrderID
	if targetOrderID == "" && listing.ReservedOrderID != nil {
		targetOrderID = *listing.ReservedOrderID
	}
	if targetOrderID != "" {
		if order == nil {
			order, _ = h.paymentSvc.GetOrder(r.Context(), targetOrderID)
		}
		if order != nil && order.Status != constants.StatusSuccess {
			if err := h.paymentSvc.UpdateOrderStatus(r.Context(), order.ID, constants.StatusSuccess); err != nil {
				h.logger.Warn("jb order success failed", slog.String("error", err.Error()))
			} else {
				h.paymentSvc.RecordStatusChange(r.Context(), order.ID, order.Status, constants.StatusSuccess, "jb handover confirmed")
			}
		}
	}
	h.logAudit(r.Context(), r, "jb_handover_confirmed", "account_listing", listingID, listing.Status, constants.ListingSold)
	msg := fmt.Sprintf("Handover JB %s confirmed. Garansi login 3x24 jam sampai %s. Akun sudah milik pembeli.", listing.Title, garansiUntil.Format("2006-01-02 15:04 WIB"))
	_ = msg
	apperrors.WriteSuccess(w, http.StatusOK, map[string]any{
		"status": "ok", "listing_id": listingID, "listing_status": constants.ListingSold,
		"garansi_until": garansiUntil.Format(time.RFC3339),
	}, middleware.GetRequestID(r.Context()))
}

func (h *AdminHandler) JBDispute(w http.ResponseWriter, r *http.Request) {
	if !h.requireListingRepo(w, r) {
		return
	}
	id := r.PathValue("id")
	var req struct {
		Disputed bool `json:"disputed"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	drainBody(r)
	status := constants.ListingDisputed
	if !req.Disputed {
		status = constants.ListingPaidHandover
	}
	if err := h.listingRepo.MarkStatus(r.Context(), id, status); err != nil {
		h.logger.Error("jb dispute failed", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}
	h.logAudit(r.Context(), r, "jb_dispute_toggle", "account_listing", id, "", status)
	apperrors.WriteSuccess(w, http.StatusOK, map[string]any{"status": "ok", "listing_status": status}, middleware.GetRequestID(r.Context()))
}
