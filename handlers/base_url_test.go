package handlers

import (
	"net/http/httptest"
	"testing"
)

// Links sent by email must never be built from client-influenced headers.
func TestGetBaseURLFromRequest_IgnoresRequestHeaders(t *testing.T) {
	req := httptest.NewRequest("POST", "http://evil.example/forgot-password", nil)
	req.Host = "evil.example"
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	req.Header.Set("X-Forwarded-Proto", "http")

	got := getBaseURLFromRequest(req, "https://quiniela.example.com/")
	if got != "https://quiniela.example.com" {
		t.Fatalf("expected configured base URL, got %q", got)
	}
}
