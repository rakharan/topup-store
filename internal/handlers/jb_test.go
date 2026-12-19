package handlers

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/topup-store/internal/apperrors"
	"github.com/topup-store/internal/constants"
	"github.com/topup-store/internal/models"
)

// --- fakes for JB ---

type fakeListingRepo struct {
	listing       *models.AccountListing
	listPublic    []models.AccountListing
	reserveOK     bool
	reserveCalls  int
	releaseCalls  int
	paidCalls     int
	lastPhone     string
	createdOrders int
}

func (m *fakeListingRepo) Create(ctx context.Context, l *models.AccountListing) error { return nil }
func (m *fakeListingRepo) Update(ctx context.Context, l *models.AccountListing) error { return nil }
func (m *fakeListingRepo) Delete(ctx context.Context, id string) error                 { return nil }
func (m *fakeListingRepo) GetByID(ctx context.Context, id string) (*models.AccountListing, error) {
	if m.listing != nil && m.listing.ID == id {
		return m.listing, nil
	}
	return nil, nil
}
func (m *fakeListingRepo) GetBySlug(ctx context.Context, slug string) (*models.AccountListing, error) {
	if m.listing != nil && m.listing.Slug == slug {
		return m.listing, nil
	}
	return nil, nil
}
func (m *fakeListingRepo) ListPublic(ctx context.Context, search, rank string, minPrice, maxPrice int) ([]models.AccountListing, error) {
	return m.listPublic, nil
}
func (m *fakeListingRepo) ListAdmin(ctx context.Context, status string) ([]models.AccountListing, error) {
	return m.listPublic, nil
}
func (m *fakeListingRepo) Reserve(ctx context.Context, id, orderID string, until time.Time) (bool, error) {
	m.reserveCalls++
	return m.reserveOK, nil
}
func (m *fakeListingRepo) ReleaseReservation(ctx context.Context, id, ownerOrderID string) error {
	m.releaseCalls++
	return nil
}
func (m *fakeListingRepo) ReleaseExpiredReservations(ctx context.Context) (int64, error) {
	return 0, nil
}
func (m *fakeListingRepo) MarkPaidHandover(ctx context.Context, id string) error {
	m.paidCalls++
	return nil
}
func (m *fakeListingRepo) MarkSold(ctx context.Context, id string, garansiUntil time.Time) error {
	return nil
}
func (m *fakeListingRepo) MarkStatus(ctx context.Context, id, status string) error { return nil }

// --- helpers ---

func jbTestListing() *models.AccountListing {
	return &models.AccountListing{
		ID: "listing-1", Game: "free_fire", Slug: "akun-mythic-1", Title: "Akun Mythic 1",
		FFUID: "123456789", Nickname: "Hero", Level: 60, RankCurrent: "Master", RankPeak: "Mythic",
		PriceIDR: 250000, CompareAtIDR: 350000, Status: constants.ListingAvailable,
		PurchasePriceIDR: 100000, SupplierName: "Seller X", SupplierPhone: "081200000000",
		SourceNote: "secret-note", HandoverRef: "vault/item-1",
		EvoGuns: []string{"AK Dragon"}, RareBundles: []string{}, BindSummary: []string{"FB"},
		Description: "akun bagus", CoverURL: "https://example.com/c.jpg",
		Gallery: []string{"https://example.com/1.jpg"},
	}
}

func decodeData(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var resp apperrors.APIResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Success {
		t.Fatalf("expected success, got %+v", resp.Error)
	}
	raw, _ := json.Marshal(resp.Data)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		// data may be a slice
		return map[string]any{"_raw": string(raw)}
	}
	return out
}

func midtransSig(orderID, code, gross, key string) string {
	h := sha512.New()
	h.Write([]byte(orderID + code + gross + key))
	return hex.EncodeToString(h.Sum(nil))
}

// JB paid webhook must never call Digiflazz topup processing.
func TestJBWebhook_PaidNeverCallsTopup(t *testing.T) {
	key := "test-key"
	order := &models.Order{
		ID: "jb-order-1", OrderNumber: "JB-1", OrderType: constants.OrderTypeJBAccount,
		ListingID: "listing-1", UserPhone: "081234567890", GameUID: "123456789",
		AmountIDR: 250000, Status: constants.StatusPending,
	}
	topup := &mockTopupService{}
	notify := &mockNotifyService{}
	listings := &fakeListingRepo{listing: jbTestListing()}
	wh := &WebhookHandler{
		paymentSvc:  &mockPaymentService{getOrderResult: order},
		topupSvc:    topup,
		notifySvc:   notify,
		listingRepo: listings,
		webhookRepo: &mockWebhookRepo{},
		midtransKey: key,
		rootCtx:     context.Background(),
		logger:      testLogger,
	}
	body := `{"order_id":"jb-order-1","status_code":"200","gross_amount":"250000.00","signature_key":"` +
		midtransSig("jb-order-1", "200", "250000.00", key) +
		`","transaction_status":"settlement","fraud_status":"accept"}`
	req := httptest.NewRequest(http.MethodPost, "/webhook/midtrans", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	wh.Midtrans(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", w.Code, w.Body.String())
	}
	if topup.processOrderCalls != 0 {
		t.Errorf("JB paid must not call ProcessOrder (Digiflazz), calls=%d", topup.processOrderCalls)
	}
	if listings.paidCalls != 1 {
		t.Errorf("expected MarkPaidHandover once, got %d", listings.paidCalls)
	}
}

// JB expire webhook must release reservation.
func TestJBWebhook_ExpireReleasesReservation(t *testing.T) {
	key := "test-key"
	order := &models.Order{
		ID: "jb-order-2", OrderNumber: "JB-2", OrderType: constants.OrderTypeJBAccount,
		ListingID: "listing-1", UserPhone: "081234567890", GameUID: "123456789",
		AmountIDR: 250000, Status: constants.StatusPending,
	}
	listings := &fakeListingRepo{listing: jbTestListing()}
	wh := &WebhookHandler{
		paymentSvc:  &mockPaymentService{getOrderResult: order},
		topupSvc:    &mockTopupService{},
		notifySvc:   &mockNotifyService{},
		listingRepo: listings,
		webhookRepo: &mockWebhookRepo{},
		midtransKey: key,
		rootCtx:     context.Background(),
		logger:      testLogger,
	}
	body := `{"order_id":"jb-order-2","status_code":"200","gross_amount":"250000.00","signature_key":"` +
		midtransSig("jb-order-2", "200", "250000.00", key) +
		`","transaction_status":"expire"}`
	req := httptest.NewRequest(http.MethodPost, "/webhook/midtrans", strings.NewReader(body))
	w := httptest.NewRecorder()
	wh.Midtrans(w, req)
	if listings.releaseCalls != 1 {
		t.Errorf("expected ReleaseReservation once on expire, got %d", listings.releaseCalls)
	}
}

// Public API must strip cost/supplier/vault fields.
func TestJBPublicAPI_StripsPrivateFields(t *testing.T) {
	l := jbTestListing()
	h := &JBOrderHandler{
		listingRepo: &fakeListingRepo{listing: l, listPublic: []models.AccountListing{*l}},
		logger:      testLogger,
		rootCtx:     context.Background(),
	}
	// list
	req := httptest.NewRequest(http.MethodGet, "/api/jb-accounts", nil)
	w := httptest.NewRecorder()
	h.ListPublicAccounts(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list: expected 200 got %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, leak := range []string{"purchase_price_idr", "supplier_name", "supplier_phone", "handover_ref", "source_note", "Seller X", "081200000000", "vault/item-1", "secret-note"} {
		if strings.Contains(body, leak) {
			t.Errorf("public list leaked %q: %s", leak, body)
		}
	}
	// detail via slug path value
	req2 := httptest.NewRequest(http.MethodGet, "/api/jb-accounts/akun-mythic-1", nil)
	req2.SetPathValue("slug", "akun-mythic-1")
	w2 := httptest.NewRecorder()
	h.GetPublicAccount(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("detail: expected 200 got %d %s", w2.Code, w2.Body.String())
	}
	body2 := w2.Body.String()
	for _, leak := range []string{"purchase_price_idr", "supplier_name", "supplier_phone", "handover_ref", "source_note", "Seller X", "vault/item-1"} {
		if strings.Contains(body2, leak) {
			t.Errorf("public detail leaked %q: %s", leak, body2)
		}
	}
	// must show UID (buyer needs it)
	if !strings.Contains(body2, "123456789") {
		t.Errorf("public detail must show full FF UID: %s", body2)
	}
}

// CreateAccountOrder: reserved listing -> 409, no order created.
func TestJBCreateOrder_ReservedListingConflict(t *testing.T) {
	l := jbTestListing()
	l.Status = constants.ListingReserved
	pay := &mockPaymentService{}
	h := &JBOrderHandler{
		paymentSvc:  pay,
		notifySvc:   &mockNotifyService{},
		listingRepo: &fakeListingRepo{listing: l},
		logger:      testLogger,
		rootCtx:     context.Background(),
	}
	body := `{"listing_id":"listing-1","phone":"081234567890"}`
	req := httptest.NewRequest(http.MethodPost, "/api/account-orders", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.CreateAccountOrder(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 got %d %s", w.Code, w.Body.String())
	}
	if pay.createOrderCalls != 0 {
		t.Errorf("reserved listing must not create order")
	}
}

// CreateAccountOrder happy path: reserve ok, order_type jb, amount = price, no referral fields.
func TestJBCreateOrder_HappyPath(t *testing.T) {
	l := jbTestListing()
	pay := &mockPaymentService{
		createSnapToken:       "tok-1",
		createSnapRedirectURL: "https://pay.example/1",
		createQRISString:      "qrstr",
		createQRISURL:         "https://pay.example/qris",
		createQRISExpiry:      time.Now().Add(30 * time.Minute).Format(time.RFC3339),
	}
	listings := &fakeListingRepo{listing: l, reserveOK: true}
	h := &JBOrderHandler{
		paymentSvc:  pay,
		notifySvc:   &mockNotifyService{},
		listingRepo: listings,
		logger:      testLogger,
		rootCtx:     context.Background(),
	}
	body := `{"listing_id":"listing-1","phone":"081234567890"}`
	req := httptest.NewRequest(http.MethodPost, "/api/account-orders", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.CreateAccountOrder(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 got %d %s", w.Code, w.Body.String())
	}
	data := decodeData(t, w)
	if data["order_type"] != constants.OrderTypeJBAccount {
		t.Errorf("order_type = %v want jb_account", data["order_type"])
	}
	if data["amount_idr"] != float64(250000) {
		t.Errorf("amount_idr = %v want 250000 (full listing price, no discount)", data["amount_idr"])
	}
	if pay.createdOrder == nil {
		t.Fatal("paymentSvc.CreateOrder not called")
	}
	if pay.createdOrder.OrderType != constants.OrderTypeJBAccount || pay.createdOrder.ListingID != l.ID {
		t.Errorf("created order wrong type/listing: %+v", pay.createdOrder)
	}
	if listings.reserveCalls != 1 {
		t.Errorf("expected Reserve once, got %d", listings.reserveCalls)
	}
}

// Reserve race lost -> 409 when no existing pending (pool nil => findPending errors, treated as none).
func TestJBCreateOrder_ReserveRaceLost(t *testing.T) {
	l := jbTestListing()
	pay := &mockPaymentService{}
	listings := &fakeListingRepo{listing: l, reserveOK: false}
	h := &JBOrderHandler{
		paymentSvc:  pay,
		notifySvc:   &mockNotifyService{},
		listingRepo: listings,
		logger:      testLogger,
		rootCtx:     context.Background(),
	}
	body := `{"listing_id":"listing-1","phone":"081234567890"}`
	req := httptest.NewRequest(http.MethodPost, "/api/account-orders", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.CreateAccountOrder(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 got %d %s", w.Code, w.Body.String())
	}
	if pay.createOrderCalls != 0 {
		t.Error("lost race must not create order")
	}
}

// GetOrder must expose order_type/listing_id for JB status page.
func TestGetOrder_ExposesJBFields(t *testing.T) {
	h := &OrderHandler{
		paymentSvc: &mockPaymentService{getOrderResult: &models.Order{
			ID: "jb-1", OrderNumber: "JB-1", OrderType: constants.OrderTypeJBAccount,
			ListingID: "listing-1", UserPhone: "081234567890", GameUID: "123456789",
			AmountIDR: 250000, Status: constants.StatusPending,
			CreatedAt: time.Now(),
		}},
		logger: testLogger,
	}
	req := httptest.NewRequest(http.MethodGet, "/api/orders/jb-1?phone=081234567890", nil)
	req.SetPathValue("id", "jb-1")
	w := httptest.NewRecorder()
	h.GetOrder(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 got %d %s", w.Code, w.Body.String())
	}
	data := decodeData(t, w)
	if data["order_type"] != constants.OrderTypeJBAccount {
		t.Errorf("order_type = %v", data["order_type"])
	}
	if data["listing_id"] != "listing-1" {
		t.Errorf("listing_id = %v", data["listing_id"])
	}
}

// CancelOrder on JB pending must release reservation.
func TestCancelOrder_JBReleasesReservation(t *testing.T) {
	listings := &fakeListingRepo{listing: jbTestListing()}
	h := &OrderHandler{
		paymentSvc: &mockPaymentService{getOrderResult: &models.Order{
			ID: "jb-1", OrderType: constants.OrderTypeJBAccount, ListingID: "listing-1",
			ProductID: "", UserPhone: "081234567890", Status: constants.StatusPending,
		}},
		topupSvc:    &mockTopupService{},
		notifySvc:   &mockNotifyService{},
		listingRepo: listings,
		logger:      testLogger,
	}
	req := httptest.NewRequest(http.MethodPost, "/api/orders/jb-1/cancel?phone=081234567890", nil)
	req.SetPathValue("id", "jb-1")
	w := httptest.NewRecorder()
	h.CancelOrder(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 got %d %s", w.Code, w.Body.String())
	}
	if listings.releaseCalls != 1 {
		t.Errorf("expected JB reservation release on cancel, got %d", listings.releaseCalls)
	}
}

func TestValidImageURLAndSanitizeGallery(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", true},
		{"https://example.com/a.jpg", true},
		{"http://example.com/a.jpg", false},
		{"javascript:alert(1)", false},
		{"/static/uploads/jb/abc123.jpg", true},
		{"/static/uploads/jb/nested/x.jpg", false},
		{"/static/uploads/jb/../secret.jpg", false},
		{"/static/uploads/jb/", false},
		{"/etc/passwd", false},
		{"data:image/png;base64,AAAA", false},
	}
	for _, tc := range cases {
		if got := validImageURL(tc.in); got != tc.want {
			t.Errorf("validImageURL(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	got := sanitizeGallery([]string{
		"https://a.com/1.jpg", "http://bad.com/2.jpg", "/static/uploads/jb/x.png", "  ",
	})
	if len(got) != 2 || got[0] != "https://a.com/1.jpg" || got[1] != "/static/uploads/jb/x.png" {
		t.Errorf("sanitizeGallery unexpected: %v", got)
	}
	// cap at 12
	many := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		many = append(many, "https://a.com/x.jpg")
	}
	if len(sanitizeGallery(many)) != 12 {
		t.Errorf("sanitizeGallery should cap at 12, got %d", len(sanitizeGallery(many)))
	}
}

func jbUploadReq(t *testing.T, filename string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestUploadJBImage_RejectsNonImageAndBadExt(t *testing.T) {
	h := &AdminHandler{listingRepo: &fakeListingRepo{}, logger: testLogger}

	w := httptest.NewRecorder()
	h.UploadJBImage(w, jbUploadReq(t, "x.jpg", []byte("not an image at all")))
	if w.Code != http.StatusBadRequest {
		t.Errorf("fake jpg: expected 400 got %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.UploadJBImage(w, jbUploadReq(t, "x.gif", []byte{0x47, 0x49, 0x46, 0x38}))
	if w.Code != http.StatusBadRequest {
		t.Errorf("gif ext: expected 400 got %d %s", w.Code, w.Body.String())
	}
}

// 1x1 PNG.
var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89, 0x00, 0x00, 0x00, 0x0A,
	0x49, 0x44, 0x41, 0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00,
	0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44,
	0xAE, 0x42, 0x60, 0x82,
}

func TestUploadJBImage_AcceptsPNG(t *testing.T) {
	dir := t.TempDir()
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(orig)

	h := &AdminHandler{listingRepo: &fakeListingRepo{}, logger: testLogger}
	w := httptest.NewRecorder()
	h.UploadJBImage(w, jbUploadReq(t, "shot.png", tinyPNG))
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 got %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp.Data.URL, "/static/uploads/jb/") || !strings.HasSuffix(resp.Data.URL, ".png") {
		t.Errorf("unexpected url %q", resp.Data.URL)
	}
	if !validImageURL(resp.Data.URL) {
		t.Errorf("uploaded url should pass validImageURL")
	}
	name := strings.TrimPrefix(resp.Data.URL, "/static/uploads/jb/")
	if _, err := os.Stat("web/static/uploads/jb/" + name); err != nil {
		t.Errorf("uploaded file missing: %v", err)
	}
}
