package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/topup-store/internal/apperrors"
)

type contextKey struct{}

var csrfTokenKey = contextKey{}

func GetCSRFToken(ctx context.Context) string {
	if v, ok := ctx.Value(csrfTokenKey).(string); ok {
		return v
	}
	return ""
}

var ErrCSRFGenerationFailed = errors.New("failed to generate CSRF token")

type CSRFStore struct {
	pool *pgxpool.Pool
}

func NewCSRFStore(pool *pgxpool.Pool) *CSRFStore {
	return &CSRFStore{pool: pool}
}

const csrfCookieName = "csrf_session"

func sessionID(r *http.Request) (string, bool) {
	c, err := r.Cookie(csrfCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	return c.Value, true
}

func newSessionID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *CSRFStore) Generate(sessionID string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", ErrCSRFGenerationFailed
	}
	token := hex.EncodeToString(b)
	expiresAt := time.Now().Add(2 * time.Hour)

	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO csrf_tokens (token, expires_at, session_id) VALUES ($1, $2, $3)`,
		token, expiresAt, sessionID)
	if err != nil {
		return "", err
	}

	s.cleanup()
	return token, nil
}

func (s *CSRFStore) Validate(token, sessionID string) bool {
	var expiresAt time.Time
	var storedSession string
	err := s.pool.QueryRow(context.Background(),
		`SELECT expires_at, COALESCE(session_id,'') FROM csrf_tokens WHERE token = $1`,
		token).Scan(&expiresAt, &storedSession)
	if err != nil {
		return false
	}
	if storedSession == "" || storedSession != sessionID {
		return false
	}
	if time.Now().After(expiresAt) {
		s.pool.Exec(context.Background(), `DELETE FROM csrf_tokens WHERE token = $1`, token)
		return false
	}

	_, err = s.pool.Exec(context.Background(), `DELETE FROM csrf_tokens WHERE token = $1`, token)
	return err == nil
}

func (s *CSRFStore) cleanup() {
	s.pool.Exec(context.Background(), `DELETE FROM csrf_tokens WHERE expires_at < NOW()`)
}

func CSRFMiddleware(store *CSRFStore) func(http.Handler) http.Handler {
	return CSRFMiddlewareWithSecure(store, false)
}

// CSRFMiddlewareWithSecure lets main wire Secure cookies in production.
func CSRFMiddlewareWithSecure(store *CSRFStore, secure bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sid, hasSID := sessionID(r)
			if !hasSID {
				var err error
				sid, err = newSessionID()
				if err != nil {
					apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, GetRequestID(r.Context()))
					return
				}
				secureFlag := secure
				// ponytail: trust scheme from header only behind TLS terminator set by Caddy
				if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
					secureFlag = false
				}
				http.SetCookie(w, &http.Cookie{
					Name:     csrfCookieName,
					Value:    sid,
					Path:     "/",
					HttpOnly: true,
					Secure:   secureFlag,
					SameSite: http.SameSiteLaxMode,
					MaxAge:   2 * 3600,
				})
			}
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				token, err := store.Generate(sid)
				if err != nil {
					apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, GetRequestID(r.Context()))
					return
				}
				w.Header().Set("X-CSRF-Token", token)
				r = r.WithContext(context.WithValue(r.Context(), csrfTokenKey, token))
				next.ServeHTTP(w, r)
				return
			}

			token := r.Header.Get("X-CSRF-Token")
			if token == "" {
				token = r.FormValue("csrf_token")
			}

			if !store.Validate(token, sid) {
				apperrors.WriteError(w, http.StatusForbidden, apperrors.FieldError("csrf", "invalid or expired CSRF token"), GetRequestID(r.Context()))
				return
			}

			newToken, err := store.Generate(sid)
			if err != nil {
				apperrors.WriteError(w, http.StatusInternalServerError, apperrors.ErrInternal, GetRequestID(r.Context()))
				return
			}
			w.Header().Set("X-CSRF-Token", newToken)
			next.ServeHTTP(w, r)
		})
	}
}
