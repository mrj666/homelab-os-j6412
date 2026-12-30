package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"homelab-agent/internal/config"
)

func TestSecurityMiddleware_TunnelHosts(t *testing.T) {
	prev := activeSite()
	site := &config.SiteConfig{
		GatewayIP:    "192.0.2.1",
		LANSubnet:    "192.0.2.0/24",
		AllowedHosts: []string{"console.example.test"},
		TunnelHosts:  []string{"tunnel.example.test"},
	}
	site.Normalize()
	setActiveSite(site)
	t.Cleanup(func() { setActiveSite(prev) })

	handler := securityMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Loopback + public XFF + host in tunnelHosts => allowed
	req := httptest.NewRequest(http.MethodGet, "http://tunnel.example.test/api/v1/health", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "tunnel.example.test"
	req.Header.Set("X-Forwarded-For", "198.51.100.10")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for loopback tunnelHost, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Non-loopback public peer + host in tunnelHosts => forbidden
	req2 := httptest.NewRequest(http.MethodGet, "http://tunnel.example.test/api/v1/health", nil)
	req2.RemoteAddr = "198.51.100.10:54321"
	req2.Host = "tunnel.example.test"
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for direct public peer on tunnelHost, got %d", rec2.Code)
	}

	// 3. Loopback + public XFF + host only in allowedHosts (not tunnelHosts) => forbidden
	req3 := httptest.NewRequest(http.MethodGet, "http://console.example.test/api/v1/health", nil)
	req3.RemoteAddr = "127.0.0.1:54321"
	req3.Host = "console.example.test"
	req3.Header.Set("X-Forwarded-For", "198.51.100.10")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-tunnelHost with public XFF, got %d", rec3.Code)
	}
}
