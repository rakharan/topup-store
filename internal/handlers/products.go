package handlers

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/topup-store/internal/apperrors"
	"github.com/topup-store/internal/cache"
	"github.com/topup-store/internal/middleware"
	"github.com/topup-store/internal/models"
	"github.com/topup-store/internal/services"
)

type ProductHandler struct {
	topupSvc services.TopupServiceInterface
	cache    *cache.Cache
	logger   *slog.Logger
}

func NewProductHandler(topupSvc services.TopupServiceInterface, cache *cache.Cache, logger *slog.Logger) *ProductHandler {
	return &ProductHandler{topupSvc: topupSvc, cache: cache, logger: logger}
}

func (h *ProductHandler) ListProducts(w http.ResponseWriter, r *http.Request) {
	game := r.URL.Query().Get("game")
	cacheKey := "products:list:" + game

	if h.cache != nil && h.cache.IsEnabled() {
		var cached []models.PublicProduct
		if h.cache.Get(r.Context(), cacheKey, &cached) {
			apperrors.WriteSuccess(w, http.StatusOK, cached, middleware.GetRequestID(r.Context()))
			return
		}
	}

	var products []models.Product

	var err error
	if game != "" {
		products, err = h.topupSvc.ListProducts(r.Context(), game)
	} else {
		products, err = h.topupSvc.ListAllProducts(r.Context())
	}

	if err != nil {
		h.logger.Error("list products", slog.String("error", err.Error()))
		apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, middleware.GetRequestID(r.Context()))
		return
	}

	out := make([]models.PublicProduct, 0, len(products))
	for i := range products {
		if products[i].IsActive {
			out = append(out, products[i].Public())
		}
	}
	if h.cache != nil && h.cache.IsEnabled() {
		h.cache.Set(r.Context(), cacheKey, out, 60*time.Second)
	}
	apperrors.WriteSuccess(w, http.StatusOK, out, middleware.GetRequestID(r.Context()))
}

func (h *ProductHandler) GetProduct(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var product *models.Product

	product, err := h.topupSvc.GetProduct(r.Context(), id)
	if err != nil || product == nil || !product.IsActive {
		apperrors.WriteError(w, http.StatusNotFound, apperrors.ErrNotFound, middleware.GetRequestID(r.Context()))
		return
	}

	apperrors.WriteSuccess(w, http.StatusOK, product.Public(), middleware.GetRequestID(r.Context()))
}
