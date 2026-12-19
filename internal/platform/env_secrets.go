package platform

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
	"github.com/lein3000zzz/vault-config-manager/pkg/manager"
)

var ErrSecretNotFound = errors.New("secret not found")

var _ manager.SecretManager = (*EnvSecretManager)(nil)

// EnvSecretManager implements manager.SecretManager using process environment
// variables with optional fallback to a key=value (.env) file.
type EnvSecretManager struct {
	mu         sync.RWMutex
	filePath   string
	fileValues map[string]string
	notifier   chan struct{}
}

func NewEnvSecretManager(filePath string) (*EnvSecretManager, error) {
	m := &EnvSecretManager{
		filePath:   strings.TrimSpace(filePath),
		fileValues: make(map[string]string),
		notifier:   make(chan struct{}, 1),
	}

	if m.filePath != "" {
		if err := m.loadFile(); err != nil {
			return nil, err
		}
	}

	return m, nil
}

func (m *EnvSecretManager) loadFile() error {
	values, err := godotenv.Read(m.filePath)
	if err != nil {
		return fmt.Errorf("reading secrets file %s: %w", m.filePath, err)
	}

	m.mu.Lock()
	m.fileValues = values
	m.mu.Unlock()

	return nil
}

func (m *EnvSecretManager) lookup(key string) (string, error) {
	if val, ok := os.LookupEnv(key); ok {
		return val, nil
	}

	m.mu.RLock()
	val, ok := m.fileValues[key]
	m.mu.RUnlock()

	if ok {
		return val, nil
	}

	return "", fmt.Errorf("%w: %s", ErrSecretNotFound, key)
}

func (m *EnvSecretManager) GetSecretStringFromConfig(key string) (string, error) {
	return m.lookup(key)
}

func (m *EnvSecretManager) GetSecretBoolFromConfig(key string) (bool, error) {
	raw, err := m.lookup(key)
	if err != nil {
		return false, err
	}

	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("parsing bool secret %s: %w", key, err)
	}

	return v, nil
}

func (m *EnvSecretManager) GetSecretIntFromConfig(key string) (int, error) {
	raw, err := m.lookup(key)
	if err != nil {
		return 0, err
	}

	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("parsing int secret %s: %w", key, err)
	}

	return v, nil
}

func (m *EnvSecretManager) GetSecretFloat64FromConfig(key string) (float64, error) {
	raw, err := m.lookup(key)
	if err != nil {
		return 0, err
	}

	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, fmt.Errorf("parsing float64 secret %s: %w", key, err)
	}

	return v, nil
}

func (m *EnvSecretManager) ReloadConfig() error {
	if m.filePath == "" {
		return nil
	}

	if err := m.loadFile(); err != nil {
		return err
	}

	select {
	case m.notifier <- struct{}{}:
	default:
	}

	return nil
}

func (m *EnvSecretManager) ResetConfig() error {
	return m.ReloadConfig()
}

func (m *EnvSecretManager) UpdateConfigByPath(_ string) error {
	return m.ReloadConfig()
}

func (m *EnvSecretManager) UpdateSpecificSecret(_, varName string) (any, error) {
	if err := m.ReloadConfig(); err != nil {
		return nil, err
	}

	return m.GetSecretStringFromConfig(varName)
}

func (m *EnvSecretManager) StartConfigUpdater(_ time.Duration) {}

func (m *EnvSecretManager) GetNotifierChannel() <-chan struct{} {
	return m.notifier
}

func (m *EnvSecretManager) UnsealVault(_ []string) {}

func (m *EnvSecretManager) StopUpdater() error {
	return nil
}

func useEnvSecrets() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("SECRETS_BACKEND")), "env") ||
		strings.TrimSpace(os.Getenv("VAULT_ADDRESS")) == ""
}
