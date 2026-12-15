package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"cpa-credential-opencode/internal/catalog"
)

type selectedModelKey struct {
	authID    string
	keyDigest [32]byte
	baseURL   string
}

type selectedModelCatalog struct {
	refreshMu sync.Mutex
	snapshot  atomic.Pointer[catalog.Manager]
}

func (m *Manager) handleModels(method string, request []byte) ([]byte, error) {
	m.mu.RLock()
	cfg, providerCatalog := m.cfg, m.mgr
	m.mu.RUnlock()
	if method == pluginabi.MethodModelStatic || len(request) == 0 {
		return okEnvelope(modelResponse(providerCatalog)), nil
	}

	// Keep the additive RPC flags separate from the published v8.0.0 SDK.
	var req struct {
		pluginapi.AuthModelRequest
		Refresh        bool   `json:"refresh"`
		Ensure         bool   `json:"ensure"`
		HostCallbackID string `json:"host_callback_id"`
	}
	if json.Unmarshal(request, &req) != nil {
		return ErrEnvelope("invalid_request", "malformed model request body"), nil
	}
	if req.AuthID == "" && !req.Refresh && !req.Ensure {
		return okEnvelope(modelResponse(providerCatalog)), nil
	}
	key := strings.TrimSpace(req.Attributes["api_key"])
	if req.AuthProvider != ProviderID || req.AuthID == "" || key == "" {
		return ErrEnvelope("unavailable", "selected OpenCode Go credential is unavailable"), nil
	}
	baseURL, err := credentialBaseURL(req.Attributes, req.StorageJSON, cfg)
	if err != nil {
		return ErrEnvelope("unavailable", err.Error()), nil
	}
	selection := selectedModelKey{authID: req.AuthID, keyDigest: sha256.Sum256([]byte(key)), baseURL: baseURL}

	m.mu.Lock()
	if m.mgr != providerCatalog || providerCatalog == nil {
		m.mu.Unlock()
		return ErrEnvelope("unavailable", "OpenCode Go catalog configuration changed"), nil
	}
	entry := m.selected[selection]
	if entry == nil {
		if !req.Refresh && !req.Ensure {
			legacy := m.selected == nil
			m.mu.Unlock()
			if legacy {
				// Older hosts do not send Ensure during registration.
				return okEnvelope(modelResponse(providerCatalog)), nil
			}
			return ErrEnvelope("unavailable", "selected OpenCode Go catalog is unavailable"), nil
		}
		entry = &selectedModelCatalog{}
		if m.selected == nil {
			m.selected = make(map[selectedModelKey]*selectedModelCatalog)
		}
		m.selected[selection] = entry
	}
	m.mu.Unlock()

	if !req.Refresh && !req.Ensure {
		if snapshot := entry.snapshot.Load(); snapshot != nil {
			return okEnvelope(modelResponse(snapshot)), nil
		}
		return ErrEnvelope("unavailable", "selected OpenCode Go catalog is unavailable"), nil
	}

	entry.refreshMu.Lock()
	defer entry.refreshMu.Unlock()
	if snapshot := entry.snapshot.Load(); !req.Refresh && snapshot != nil {
		return okEnvelope(modelResponse(snapshot)), nil
	}
	if m.bridge == nil {
		return ErrEnvelope("unavailable", "OpenCode Go catalog bridge is unavailable"), nil
	}
	if strings.TrimRight(baseURL, "/") != strings.TrimRight(cfg.BaseURL, "/") {
		cfg.CatalogURL = strings.TrimRight(baseURL, "/") + "/models"
	}
	cfg.BaseURL, cfg.APIKeys = baseURL, nil
	next := catalog.New(cfg, m.bridge)
	ctx := context.WithValue(context.Background(), inferenceCallbackContextKey{}, req.HostCallbackID)
	ctx, cancel := context.WithTimeout(ctx, registerRefreshTimeout)
	defer cancel()
	if err := next.RefreshSelected(ctx, key); err != nil {
		return ErrEnvelope("unavailable", err.Error()), nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.mgr != providerCatalog || m.selected[selection] != entry {
		return ErrEnvelope("unavailable", "selected OpenCode Go catalog changed"), nil
	}
	entry.snapshot.Store(next)
	return okEnvelope(modelResponse(next)), nil
}
