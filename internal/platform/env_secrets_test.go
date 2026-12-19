package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestEnvSecretManagerReadsProcessEnv(t *testing.T) {
	t.Setenv("TEST_STR", "hello")
	t.Setenv("TEST_BOOL", "true")
	t.Setenv("TEST_INT", "42")
	t.Setenv("TEST_FLOAT", "3.14")
	t.Setenv("TEST_EMPTY", "")

	sm, err := NewEnvSecretManager("")
	if err != nil {
		t.Fatalf("NewEnvSecretManager: %v", err)
	}

	gotStr, err := sm.GetSecretStringFromConfig("TEST_STR")
	if err != nil || gotStr != "hello" {
		t.Fatalf("string = (%q, %v), want (\"hello\", nil)", gotStr, err)
	}

	gotBool, err := sm.GetSecretBoolFromConfig("TEST_BOOL")
	if err != nil || !gotBool {
		t.Fatalf("bool = (%v, %v), want (true, nil)", gotBool, err)
	}

	gotInt, err := sm.GetSecretIntFromConfig("TEST_INT")
	if err != nil || gotInt != 42 {
		t.Fatalf("int = (%d, %v), want (42, nil)", gotInt, err)
	}

	gotFloat, err := sm.GetSecretFloat64FromConfig("TEST_FLOAT")
	if err != nil || gotFloat != 3.14 {
		t.Fatalf("float = (%v, %v), want (3.14, nil)", gotFloat, err)
	}

	gotEmpty, err := sm.GetSecretStringFromConfig("TEST_EMPTY")
	if err != nil || gotEmpty != "" {
		t.Fatalf("empty = (%q, %v), want (\"\", nil)", gotEmpty, err)
	}

	_, err = sm.GetSecretStringFromConfig("TEST_DOES_NOT_EXIST_12345")
	if !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("missing key err = %v, want ErrSecretNotFound", err)
	}
}

func TestEnvSecretManagerFileAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.env")

	content := `# comment line
FILE_ONLY=from-file
SHARED_KEY=from-file
QUOTED_KEY="quoted value"
BOOL_KEY=false
INT_KEY=7
FLOAT_KEY=2.5
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write secrets file: %v", err)
	}

	t.Setenv("SHARED_KEY", "from-env")

	sm, err := NewEnvSecretManager(path)
	if err != nil {
		t.Fatalf("NewEnvSecretManager: %v", err)
	}

	if v, err := sm.GetSecretStringFromConfig("FILE_ONLY"); err != nil || v != "from-file" {
		t.Fatalf("FILE_ONLY = (%q, %v), want (\"from-file\", nil)", v, err)
	}

	if v, err := sm.GetSecretStringFromConfig("SHARED_KEY"); err != nil || v != "from-env" {
		t.Fatalf("SHARED_KEY = (%q, %v), want (\"from-env\", nil)", v, err)
	}

	if v, err := sm.GetSecretStringFromConfig("QUOTED_KEY"); err != nil || v != "quoted value" {
		t.Fatalf("QUOTED_KEY = (%q, %v), want (\"quoted value\", nil)", v, err)
	}

	if v, err := sm.GetSecretBoolFromConfig("BOOL_KEY"); err != nil || v {
		t.Fatalf("BOOL_KEY = (%v, %v), want (false, nil)", v, err)
	}

	if v, err := sm.GetSecretIntFromConfig("INT_KEY"); err != nil || v != 7 {
		t.Fatalf("INT_KEY = (%d, %v), want (7, nil)", v, err)
	}

	if v, err := sm.GetSecretFloat64FromConfig("FLOAT_KEY"); err != nil || v != 2.5 {
		t.Fatalf("FLOAT_KEY = (%v, %v), want (2.5, nil)", v, err)
	}
}

func TestEnvSecretManagerParseErrorsAndMissingFile(t *testing.T) {
	if _, err := NewEnvSecretManager(filepath.Join(t.TempDir(), "missing.env")); err == nil {
		t.Fatal("expected error for missing secrets file")
	}

	t.Setenv("BAD_BOOL", "notabool")
	t.Setenv("BAD_INT", "abc")
	t.Setenv("BAD_FLOAT", "xyz")

	sm, err := NewEnvSecretManager("")
	if err != nil {
		t.Fatalf("NewEnvSecretManager: %v", err)
	}

	if _, err := sm.GetSecretBoolFromConfig("BAD_BOOL"); err == nil {
		t.Error("expected parse error for BAD_BOOL")
	}

	if _, err := sm.GetSecretIntFromConfig("BAD_INT"); err == nil {
		t.Error("expected parse error for BAD_INT")
	}

	if _, err := sm.GetSecretFloat64FromConfig("BAD_FLOAT"); err == nil {
		t.Error("expected parse error for BAD_FLOAT")
	}

	if _, err := sm.GetSecretBoolFromConfig("MISSING_BOOL_999"); !errors.Is(err, ErrSecretNotFound) {
		t.Errorf("missing bool err = %v, want ErrSecretNotFound", err)
	}

	if _, err := sm.GetSecretIntFromConfig("MISSING_INT_999"); !errors.Is(err, ErrSecretNotFound) {
		t.Errorf("missing int err = %v, want ErrSecretNotFound", err)
	}

	if _, err := sm.GetSecretFloat64FromConfig("MISSING_FLOAT_999"); !errors.Is(err, ErrSecretNotFound) {
		t.Errorf("missing float err = %v, want ErrSecretNotFound", err)
	}
}

func TestEnvSecretManagerReloadAndNoOpMethods(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "reload.env")

	if err := os.WriteFile(path, []byte("ROTATING_KEY=v1\n"), 0o600); err != nil {
		t.Fatalf("write initial file: %v", err)
	}

	sm, err := NewEnvSecretManager(path)
	if err != nil {
		t.Fatalf("NewEnvSecretManager: %v", err)
	}

	sm.StartConfigUpdater(time.Second)
	sm.UnsealVault([]string{"ignored"})

	if err := sm.StopUpdater(); err != nil {
		t.Fatalf("StopUpdater: %v", err)
	}

	if err := os.WriteFile(path, []byte("ROTATING_KEY=v2\n"), 0o600); err != nil {
		t.Fatalf("write updated file: %v", err)
	}

	if err := sm.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}

	select {
	case <-sm.GetNotifierChannel():
	default:
		t.Fatal("expected notifier signal after ReloadConfig")
	}

	if v, err := sm.GetSecretStringFromConfig("ROTATING_KEY"); err != nil || v != "v2" {
		t.Fatalf("ROTATING_KEY after reload = (%q, %v), want (\"v2\", nil)", v, err)
	}

	if err := os.WriteFile(path, []byte("ROTATING_KEY=v3\n"), 0o600); err != nil {
		t.Fatalf("write v3 file: %v", err)
	}

	got, err := sm.UpdateSpecificSecret("main/app", "ROTATING_KEY")
	if err != nil || got != "v3" {
		t.Fatalf("UpdateSpecificSecret = (%v, %v), want (\"v3\", nil)", got, err)
	}

	if err := sm.ResetConfig(); err != nil {
		t.Fatalf("ResetConfig: %v", err)
	}

	if err := sm.UpdateConfigByPath("main/"); err != nil {
		t.Fatalf("UpdateConfigByPath: %v", err)
	}
}

func TestEnvSecretManagerConcurrentReadsAndReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.env")

	if err := os.WriteFile(path, []byte("CONCURRENT_KEY=ok\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	sm, err := NewEnvSecretManager(path)
	if err != nil {
		t.Fatalf("NewEnvSecretManager: %v", err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				v, err := sm.GetSecretStringFromConfig("CONCURRENT_KEY")
				if err != nil || v != "ok" {
					t.Errorf("got (%q, %v), want (\"ok\", nil)", v, err)
					return
				}
			}
		}()
	}

	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if err := sm.ReloadConfig(); err != nil {
					t.Errorf("ReloadConfig: %v", err)
					return
				}
			}
		}()
	}

	wg.Wait()
}

func TestNewSecretManagerSelectsEnvBackend(t *testing.T) {
	logger := zap.NewNop().Sugar()

	t.Run("empty VAULT_ADDRESS selects env", func(t *testing.T) {
		t.Setenv("VAULT_ADDRESS", "")
		t.Setenv("SECRETS_BACKEND", "")
		t.Setenv("SECRETS_FILE", "")

		sm := NewSecretManager(logger)
		if _, ok := sm.(*EnvSecretManager); !ok {
			t.Fatalf("got %T, want *EnvSecretManager", sm)
		}
	})

	t.Run("SECRETS_BACKEND=env overrides VAULT_ADDRESS", func(t *testing.T) {
		t.Setenv("VAULT_ADDRESS", "http://127.0.0.1:8200")
		t.Setenv("SECRETS_BACKEND", "env")
		t.Setenv("SECRETS_FILE", "")

		sm := NewSecretManager(logger)
		if _, ok := sm.(*EnvSecretManager); !ok {
			t.Fatalf("got %T, want *EnvSecretManager", sm)
		}
	})

	t.Run("SECRETS_BACKEND=env loads SECRETS_FILE", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "lite.env")
		if err := os.WriteFile(path, []byte("FROM_SECRETS_FILE=yes\n"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		t.Setenv("VAULT_ADDRESS", "")
		t.Setenv("SECRETS_BACKEND", "env")
		t.Setenv("SECRETS_FILE", path)

		sm := NewSecretManager(logger)
		val, err := sm.GetSecretStringFromConfig("FROM_SECRETS_FILE")
		if err != nil || val != "yes" {
			t.Fatalf("FROM_SECRETS_FILE = (%q, %v), want (\"yes\", nil)", val, err)
		}
	})
}

func TestNewTracingReturnsNoOpWithoutOTLPEndpoint(t *testing.T) {
	t.Run("missing OTLP_ENDPOINT", func(t *testing.T) {
		t.Setenv("OTLP_ENDPOINT", "")
		sm, err := NewEnvSecretManager("")
		if err != nil {
			t.Fatalf("NewEnvSecretManager: %v", err)
		}

		tp := NewTracing(sm, "test-service")
		if tp == nil {
			t.Fatal("expected non-nil TracerProvider")
		}

		_, span := tp.Tracer("test").Start(context.Background(), "op")
		span.End()

		if err := tp.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	})

	t.Run("absent OTLP_ENDPOINT", func(t *testing.T) {
		// Unset OTLP_ENDPOINT for this subtest.
		orig, had := os.LookupEnv("OTLP_ENDPOINT")
		_ = os.Unsetenv("OTLP_ENDPOINT")
		t.Cleanup(func() {
			if had {
				_ = os.Setenv("OTLP_ENDPOINT", orig)
			}
		})

		sm, err := NewEnvSecretManager("")
		if err != nil {
			t.Fatalf("NewEnvSecretManager: %v", err)
		}

		tp := NewTracing(sm, "test-service")
		if tp == nil {
			t.Fatal("expected non-nil TracerProvider")
		}

		if err := tp.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	})
}
