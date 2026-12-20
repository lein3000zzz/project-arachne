package platform

import (
	"encoding/base64"
	"strings"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/harness"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lein3000zzz/vault-config-manager/pkg/manager"
	"go.uber.org/zap"
)

// NewHarnessDrivers initializes the multi-user agent driver registry. Without
// ENDPOINT_KEY, worker and keyless drivers still operate while storing API
// keys returns harness.ErrSealUnavailable.
func NewHarnessDrivers(logger *zap.SugaredLogger, cfg appconfig.Config, sm manager.SecretManager, pool *pgxpool.Pool, serverProvider, serverModel string) *harness.DriverService {
	var sealKey []byte

	if raw := strings.TrimSpace(optionalSecret(sm, "ENDPOINT_KEY")); raw != "" {
		decoded, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			logger.Warnw("ENDPOINT_KEY is not valid base64: driver API keys cannot be sealed", "error", err)
		} else if len(decoded) != 32 {
			logger.Warnw("ENDPOINT_KEY must decode to 32 bytes: driver API keys cannot be sealed", "bytes", len(decoded))
		} else {
			sealKey = decoded
		}
	}

	service, err := harness.NewDriverService(harness.NewPostgresDriverStore(pool), sealKey, harness.DriverServiceConfig{
		AllowPrivate:   cfg.Endpoints.AllowPrivate,
		AllowedHosts:   cfg.Endpoints.AllowedHosts,
		TestTimeout:    cfg.Endpoints.TestTimeout.Std(),
		MaxRetries:     cfg.Chat.MaxRetries,
		ServerProvider: serverProvider,
		ServerModel:    serverModel,
	})
	if err != nil {
		logger.Warnw("Harness driver registry disabled", "error", err)
		return nil
	}

	return service
}
