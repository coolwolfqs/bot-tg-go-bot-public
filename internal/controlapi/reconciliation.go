package controlapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"tg-go-bot/internal/common"
)

// ReconciliationRequest is the control-plane contract for inspecting one
// user's appeal/enforcement state. The URL path is the source of truth for
// UserID; POST never accepts a second user ID from the request body.
type ReconciliationRequest struct {
	UserID   int64  `json:"-"`
	ChatID   int64  `json:"chatId,omitempty"`
	Action   string `json:"action,omitempty"`
	FromUnix int64  `json:"fromUnix,omitempty"`
	ToUnix   int64  `json:"toUnix,omitempty"`
	Apply    bool   `json:"apply,omitempty"`
	Confirm  bool   `json:"confirm,omitempty"`
}

// ReconciliationProvider is injected by cmd/bot at the composition root. The
// control API owns validation/authentication and the appeal package owns the
// Telegram read-after-write semantics.
type ReconciliationProvider func(context.Context, ReconciliationRequest) (map[string]any, error)

var reconciliationProviderState struct {
	sync.RWMutex
	provider ReconciliationProvider
}

// SetReconciliationProvider installs or clears the bot-owned reconciliation
// implementation. Clearing it leaves the endpoint explicitly unavailable,
// which also keeps isolated Control API tests deterministic.
func SetReconciliationProvider(provider ReconciliationProvider) {
	reconciliationProviderState.Lock()
	reconciliationProviderState.provider = provider
	reconciliationProviderState.Unlock()
}

func reconciliationProvider() ReconciliationProvider {
	reconciliationProviderState.RLock()
	provider := reconciliationProviderState.provider
	reconciliationProviderState.RUnlock()
	return provider
}

func parseReconciliationUserID(raw string) (int64, error) {
	userID, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || userID <= 0 {
		return 0, errors.New("invalid userId")
	}
	return userID, nil
}

func queryInt64(r *http.Request, keys ...string) (int64, error) {
	var value *int64
	var keyName string
	for _, key := range keys {
		raw := strings.TrimSpace(r.URL.Query().Get(key))
		if raw == "" {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, errors.New("invalid " + key)
		}
		if value != nil && *value != parsed {
			return 0, errors.New("conflicting " + keyName + " and " + key)
		}
		copy := parsed
		value = &copy
		keyName = key
	}
	if value == nil {
		return 0, nil
	}
	return *value, nil
}

func reconciliationRequestFromQuery(r *http.Request, userID int64) (ReconciliationRequest, error) {
	chatID, err := queryInt64(r, "chatId")
	if err != nil {
		return ReconciliationRequest{}, err
	}
	fromUnix, err := queryInt64(r, "fromUnix", "from")
	if err != nil {
		return ReconciliationRequest{}, err
	}
	toUnix, err := queryInt64(r, "toUnix", "to")
	if err != nil {
		return ReconciliationRequest{}, err
	}
	return ReconciliationRequest{UserID: userID, ChatID: chatID, Action: strings.TrimSpace(r.URL.Query().Get("action")), FromUnix: fromUnix, ToUnix: toUnix}, nil
}

func (s *Server) reconciliationAppealGet(w http.ResponseWriter, r *http.Request) {
	userID, err := parseReconciliationUserID(r.PathValue("userId"))
	if err != nil {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
		return
	}
	req, err := reconciliationRequestFromQuery(r, userID)
	if err != nil {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
		return
	}
	// GET is always a dry-run, even if a caller tries to smuggle mutation
	// parameters through the query string.
	req.Apply = false
	req.Confirm = false
	s.runReconciliation(w, r, req)
}

func (s *Server) reconciliationAppealPost(w http.ResponseWriter, r *http.Request) {
	userID, err := parseReconciliationUserID(r.PathValue("userId"))
	if err != nil {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error()})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	var req ReconciliationRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&req); err != nil {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid reconciliation request"})
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid reconciliation request"})
		return
	}
	req.UserID = userID
	if req.Apply && !req.Confirm {
		write(w, http.StatusPreconditionRequired, map[string]any{"error": "apply requires confirm=true"})
		return
	}
	if req.Apply && req.ChatID == 0 {
		write(w, http.StatusUnprocessableEntity, map[string]any{"error": "apply requires an exact chatId"})
		return
	}
	s.runReconciliation(w, r, req)
}

func (s *Server) runReconciliation(w http.ResponseWriter, r *http.Request, req ReconciliationRequest) {
	provider := reconciliationProvider()
	if provider == nil {
		write(w, http.StatusServiceUnavailable, map[string]any{"error": "reconciliation provider unavailable", "code": "reconciliation_unavailable"})
		return
	}
	result, err := provider(r.Context(), req)
	if err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "unavailable") {
			status = http.StatusServiceUnavailable
		}
		write(w, status, map[string]any{"error": err.Error(), "code": "reconciliation_failed"})
		return
	}
	write(w, http.StatusOK, envelope(result, common.GetBotSettings().Version))
}
