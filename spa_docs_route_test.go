package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TakotsuboChen/ala-mobile-paddock/router"
	"github.com/gin-gonic/gin"
)

func TestDocsSPAFallbackServesEmbeddedHTML(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := router.SetupRouter(nil, nil, embeddedWebDist, "web/dist")

	for _, path := range []string{"/docs", "/docs/", "/docs/getting-started", "/docs/guides/setup/install"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s want 200 got %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("GET %s want text/html Content-Type got %q", path, ct)
		}
		if !strings.Contains(rec.Body.String(), "<div id=\"root\">") && !strings.Contains(rec.Body.String(), "<script") {
			t.Fatalf("GET %s expected SPA index.html body, got %q", path, rec.Body.String())
		}
	}

	// Verify unknown /api routes still return JSON 404.
	req := httptest.NewRequest(http.MethodGet, "/api/unknown-doc-endpoint", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/unknown-doc-endpoint want 404 got %d", rec.Code)
	}
}
