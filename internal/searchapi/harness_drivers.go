package searchapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"web-crawler/internal/auth"
	"web-crawler/internal/harness"

	"go.uber.org/zap"
)

const (
	harnessDriverTimeout     = 15 * time.Second
	harnessDriverTestTimeout = 2 * time.Minute
	maxHarnessDriverBody     = 32 << 10
)

type HarnessDriverService interface {
	ListDrivers(ctx context.Context, userID string) ([]harness.Driver, error)
	CreateDriver(ctx context.Context, user auth.User, in harness.DriverInput) (harness.Driver, error)
	UpdateDriver(ctx context.Context, user auth.User, driverID string, in harness.DriverInput) (harness.Driver, error)
	DeleteDriver(ctx context.Context, user auth.User, driverID string) error
	SetDefaultDriver(ctx context.Context, user auth.User, driverID string) (harness.Driver, error)
	TestDriver(ctx context.Context, user auth.User, driverID string) (harness.DriverTestResult, error)
}

type harnessDriversHandler struct {
	logger  *zap.SugaredLogger
	service HarnessDriverService
}

func registerHarnessDriverRoutes(mux *http.ServeMux, signIn *authHandler, logger *zap.SugaredLogger, svc HarnessDriverService) {
	h := &harnessDriversHandler{logger: logger, service: svc}
	mux.Handle("GET /api/harness/drivers", signIn.api(h.list))
	mux.Handle("POST /api/harness/drivers", signIn.api(h.create))
	mux.Handle("PUT /api/harness/drivers/{id}", signIn.api(h.update))
	mux.Handle("DELETE /api/harness/drivers/{id}", signIn.api(h.delete))
	mux.Handle("POST /api/harness/drivers/{id}/default", signIn.api(h.setDefault))
	mux.Handle("POST /api/harness/drivers/{id}/test", signIn.api(h.test))
	mux.Handle("GET /api/harness/connect/{client}", signIn.api(h.connect))
	mux.Handle("GET /api/harness/skill.md", signIn.api(h.skillMarkdown))
}

func (h *harnessDriversHandler) list(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTimeout)
	defer cancel()

	drivers, err := h.service.ListDrivers(ctx, user.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if drivers == nil {
		drivers = []harness.Driver{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"drivers": drivers})
}

func (h *harnessDriversHandler) create(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	var in harness.DriverInput
	if !decodeBodyLimit(w, r, &in, "body must be JSON: {name, kind, base_url?, model?, api_key?, shared?, is_default?}", maxHarnessDriverBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTimeout)
	defer cancel()

	driver, err := h.service.CreateDriver(ctx, user, in)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, driver)
}

func (h *harnessDriversHandler) update(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	var in harness.DriverInput
	if !decodeBodyLimit(w, r, &in, "body must be JSON: {name?, kind?, base_url?, model?, api_key?, shared?, is_default?}", maxHarnessDriverBody) {
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTimeout)
	defer cancel()

	driver, err := h.service.UpdateDriver(ctx, user, id, in)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, driver)
}

func (h *harnessDriversHandler) delete(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTimeout)
	defer cancel()

	if err := h.service.DeleteDriver(ctx, user, id); err != nil {
		h.fail(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *harnessDriversHandler) setDefault(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTimeout)
	defer cancel()

	driver, err := h.service.SetDefaultDriver(ctx, user, id)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, driver)
}

func (h *harnessDriversHandler) test(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "agent drivers are not available"})
		return
	}

	id, ok := parseID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, errorResponse{Error: harness.ErrDriverNotFound.Error()})
		return
	}

	user, _ := auth.UserFrom(r.Context())

	ctx, cancel := context.WithTimeout(r.Context(), harnessDriverTestTimeout)
	defer cancel()

	res, err := h.service.TestDriver(ctx, user, id)
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *harnessDriversHandler) connect(w http.ResponseWriter, r *http.Request) {
	kit, err := harness.BuildConnectKit(r.PathValue("client"), requestOrigin(r))
	if err != nil {
		h.fail(w, err)
		return
	}

	writeJSON(w, http.StatusOK, kit)
}

func (h *harnessDriversHandler) skillMarkdown(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(harness.RenderSkillMarkdown(requestOrigin(r))))
}

func (h *harnessDriversHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, harness.ErrDriverInvalid), errors.Is(err, harness.ErrUnknownClient):
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrDriverForbidden):
		writeJSON(w, http.StatusForbidden, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrDriverNotFound):
		writeJSON(w, http.StatusNotFound, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrSealUnavailable), errors.Is(err, harness.ErrWorkerOffline):
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: err.Error()})
	case errors.Is(err, harness.ErrDriverTest):
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusGatewayTimeout, errorResponse{Error: "the driver request timed out"})
	default:
		h.logger.Errorw("Harness driver request failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "the agent driver request failed"})
	}
}

func requestOrigin(r *http.Request) string {
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.IndexByte(host, ','); idx >= 0 {
		host = strings.TrimSpace(host[:idx])
	}
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return ""
	}

	scheme := "http"
	if secure(r) {
		scheme = "https"
	}

	return scheme + "://" + host
}
