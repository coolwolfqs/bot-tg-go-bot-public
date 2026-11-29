package controlapi

import "sync"

// TelegramNetworkMethodSnapshot is the control-plane DTO for one Telegram API
// method. The source of truth stays in tgapi; cmd/bot injects a read-only copy
// so controlapi does not depend on the Telegram implementation layer.
type TelegramNetworkMethodSnapshot struct {
	State               string `json:"state"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	LastSuccessAt       string `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string `json:"lastFailureAt,omitempty"`
	LastError           string `json:"lastError,omitempty"`
}

// TelegramNetworkSnapshot is a transport-health projection, not a moderation
// verdict. It is deliberately injected at the composition root and remains a
// non-blocking health component in the control API.
type TelegramNetworkSnapshot struct {
	State               string                                   `json:"state"`
	ConsecutiveFailures int                                      `json:"consecutiveFailures"`
	LastMethod          string                                   `json:"lastMethod,omitempty"`
	LastFailureMethod   string                                   `json:"lastFailureMethod,omitempty"`
	LastSuccessAt       string                                   `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string                                   `json:"lastFailureAt,omitempty"`
	LastError           string                                   `json:"lastError,omitempty"`
	Methods             map[string]TelegramNetworkMethodSnapshot `json:"methods,omitempty"`
}

var telegramNetworkProvider struct {
	sync.RWMutex
	provider func() TelegramNetworkSnapshot
}

// SetTelegramNetworkProvider injects the transport-owned snapshot provider.
// Passing nil clears it, which is useful for isolated Control API tests and
// leaves the endpoint in an explicit unknown state.
func SetTelegramNetworkProvider(provider func() TelegramNetworkSnapshot) {
	telegramNetworkProvider.Lock()
	telegramNetworkProvider.provider = provider
	telegramNetworkProvider.Unlock()
}

func telegramNetworkSnapshot() TelegramNetworkSnapshot {
	telegramNetworkProvider.RLock()
	provider := telegramNetworkProvider.provider
	telegramNetworkProvider.RUnlock()
	if provider == nil {
		return TelegramNetworkSnapshot{State: "unknown", Methods: map[string]TelegramNetworkMethodSnapshot{}}
	}
	snapshot := provider()
	if snapshot.Methods == nil {
		snapshot.Methods = map[string]TelegramNetworkMethodSnapshot{}
	} else {
		methods := make(map[string]TelegramNetworkMethodSnapshot, len(snapshot.Methods))
		for method, item := range snapshot.Methods {
			methods[method] = item
		}
		snapshot.Methods = methods
	}
	return snapshot
}
