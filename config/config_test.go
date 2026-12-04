package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	// Set test environment variables
	os.Setenv("PORT", "9999")
	os.Setenv("DB_TYPE", "sqlite")
	os.Setenv("DB_PATH", "custom_test.db")
	defer func() {
		os.Unsetenv("PORT")
		os.Unsetenv("DB_TYPE")
		os.Unsetenv("DB_PATH")
	}()

	cfg := LoadConfig()
	if cfg.Port != "9999" {
		t.Errorf("Expected port 9999, got %s", cfg.Port)
	}
	if cfg.DBPath != "custom_test.db" {
		t.Errorf("Expected DBPath custom_test.db, got %s", cfg.DBPath)
	}
}

func TestLoadConfigAppDataFallback(t *testing.T) {
	// Create a temporary directory structure mimicking /app/data
	tmpDir := t.TempDir()
	appDataDir := filepath.Join(tmpDir, "app", "data")
	if err := os.MkdirAll(appDataDir, 0755); err != nil {
		t.Fatalf("Failed to create mock /app/data: %v", err)
	}

	// Unset DB_PATH to check default fallback
	os.Unsetenv("DB_PATH")
	cfg := LoadConfig()

	// In non-container local environments, defaults to "quiniela.db"
	if _, err := os.Stat("/app/data"); os.IsNotExist(err) {
		if cfg.DBPath != "quiniela.db" {
			t.Errorf("Expected quiniela.db in non-container local env, got %s", cfg.DBPath)
		}
	}
}

func TestNetworkConfiguration(t *testing.T) {
	for _, tc := range []struct {
		behind  bool
		proxies []string
		base    string
		prod    bool
		valid   bool
	}{
		{false, nil, "http://localhost:8080", false, true},
		{true, nil, "https://example.com", false, false},
		{true, []string{"bad"}, "https://example.com", false, false},
		{true, []string{"172.18.0.2", "2001:db8::/32"}, "https://example.com", false, true},
		{false, nil, "https://user:pass@example.com", false, false},
		{false, nil, "file:///tmp/app", false, false},
		// Production requires the real public HTTPS origin
		{false, nil, "http://localhost:8080", true, false},
		{false, nil, "https://localhost", true, false},
		{false, nil, "https://127.0.0.1", true, false},
		{false, nil, "https://[::1]:8443", true, false},
		{false, nil, "http://quiniela.example.com", true, false},
		{false, nil, "https://quiniela.midominio.com", true, true},
		{false, nil, "https://quiniela.midominio.com/", true, true},
		// Origin only: no path, query or fragment (they would break email links)
		{false, nil, "https://quiniela.midominio.com/app", true, false},
		{false, nil, "https://quiniela.midominio.com/?x=1", true, false},
		{false, nil, "https://quiniela.midominio.com/#frag", true, false},
		{false, nil, "http://localhost:8080/sub", false, false},
		// Production rejects private / local / reserved hosts
		{false, nil, "https://10.0.0.5", true, false},
		{false, nil, "https://192.168.1.20:8443", true, false},
		{false, nil, "https://[fe80::1]", true, false},
		{false, nil, "https://quiniela", true, false},
		{false, nil, "https://quiniela.local", true, false},
		{false, nil, "https://app.internal", true, false},
	} {
		err := validateNetworkConfig(tc.behind, tc.proxies, tc.base, tc.prod)
		if (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestNormalizeAppBaseURL(t *testing.T) {
	got, err := normalizeAppBaseURL("  HTTPS://Quiniela.MiDominio.com/  ", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "https://quiniela.midominio.com" {
		t.Fatalf("expected bare lowercase origin, got %q", got)
	}
	if got, _ := normalizeAppBaseURL("http://localhost:8080", false); got != "http://localhost:8080" {
		t.Fatalf("development origin should be kept, got %q", got)
	}
}
