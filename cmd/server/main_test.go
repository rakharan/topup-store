package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStaticFileHandler_Allowlist(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := newStaticFileHandler(next)

	cases := map[string]int{
		"/static/manifest.webmanifest": http.StatusOK,
		"/static/sw.js":                http.StatusOK,
		"/static/icons/icon-192.png":   http.StatusOK,
		"/static/uploads/jb/a.jpg":     http.StatusOK,
		"/static/.env":                 http.StatusNotFound,
		"/static/secrets.sql":          http.StatusNotFound,
		"/static/uploads/jb/a.php":     http.StatusNotFound,
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", path, w.Code, want)
		}
	}
}
