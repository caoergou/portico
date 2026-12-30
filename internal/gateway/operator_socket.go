package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/seal"
)

const (
	operatorActor         = "operator-cli"
	operatorAuthMethod    = "operator_socket"
	operatorDefaultExpiry = 24 * time.Hour
	operatorMaxExpiry     = 30 * 24 * time.Hour
)

// OperatorKeyRequest is the body of a key creation on the operator socket.
type OperatorKeyRequest struct {
	User              string   `json:"user"`
	Name              string   `json:"name,omitempty"`
	ExpiresIn         string   `json:"expires_in,omitempty"`
	AllowedModels     []string `json:"allowed_models,omitempty"`
	SubBudgetMicros   *int64   `json:"sub_budget_micros,omitempty"`
	SubBudgetCurrency string   `json:"sub_budget_currency,omitempty"`
}

// OperatorResealResponse reports the result of POST /v1/vault/reseal on the operator socket.
type OperatorResealResponse struct {
	Resealed   int    `json:"resealed"`
	KeyVersion string `json:"key_version"`
	RequestID  string `json:"request_id"`
}

// OperatorSocketPath is where the operator socket listens. TOLLARCH_OPERATOR_SOCKET
// overrides it and "off" disables it; by default it sits next to a local SQLite
// database and is off for other databases.
func OperatorSocketPath(cfg *config.Config) string {
	if v := strings.TrimSpace(os.Getenv("TOLLARCH_OPERATOR_SOCKET")); v != "" {
		if v == "off" {
			return ""
		}
		return v
	}
	if db := config.LocalDatabasePath(cfg.Database); db != "" {
		return filepath.Join(filepath.Dir(db), "operator.sock")
	}
	return ""
}

// StartOperatorSocket serves key management, credential resealing, and request
// records on a 0600 Unix socket for `tollarch-server keys`, `tollarch-server reseal`,
// and `tollarch-server requests`. Whoever can open the socket already runs as
// the server's user and can read its data volume; every write is audited as
// operator-cli. The returned function stops the listener and removes the socket.
func (g *Gateway) StartOperatorSocket(path string) (func(), error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("operator socket path %s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/keys", g.handleOperatorCreateKey)
	mux.HandleFunc("GET /v1/keys", g.handleOperatorListKeys)
	mux.HandleFunc("DELETE /v1/keys/{id}", g.handleOperatorRevokeKey)
	mux.HandleFunc("GET /v1/requests", g.handleOperatorRequests)
	mux.HandleFunc("POST /v1/vault/reseal", g.handleOperatorReseal)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("operator socket stopped", "err", err)
		}
	}()
	slog.Info("operator socket listening", "path", path)
	return func() {
		_ = srv.Close()
		_ = os.Remove(path)
	}, nil
}

func operatorError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": msg}})
}

func (g *Gateway) handleOperatorReseal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	reqID := newID()
	w.Header().Set("X-Tollarch-Request-Id", reqID)
	if g.PublicDemo != nil || !g.servesControlPlane() {
		operatorError(w, http.StatusForbidden, "reseal is only available on a control-plane server")
		return
	}
	if r.Body != nil && r.Body != http.NoBody {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err != nil {
			if isMaxBytesError(err) {
				operatorError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			operatorError(w, http.StatusBadRequest, "could not read request body")
			return
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 {
			if trimmed[0] != '{' {
				operatorError(w, http.StatusBadRequest, "body must be empty or {}")
				return
			}
			var empty struct{}
			dec := json.NewDecoder(bytes.NewReader(trimmed))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&empty); err != nil {
				operatorError(w, http.StatusBadRequest, "body must be empty or {}")
				return
			}
			var trailing any
			if err := dec.Decode(&trailing); err != io.EOF {
				operatorError(w, http.StatusBadRequest, "body must be empty or {}")
				return
			}
		}
	}
	n, keyVersion, err := g.resealAllCredentials(r.Context(), auditActorContext{
		requestID:  reqID,
		actor:      operatorActor,
		authMethod: operatorAuthMethod,
	})
	if err != nil {
		switch {
		case errors.Is(err, seal.ErrUnavailable):
			operatorError(w, http.StatusServiceUnavailable, "credential sealing key is missing or invalid")
		case errors.Is(err, seal.ErrOpen):
			operatorError(w, http.StatusConflict, "could not open one or more stored credentials with the active keyring; verify previous sealing keys are configured")
		case errors.Is(err, channelConflict):
			operatorError(w, http.StatusConflict, "provider or proxy settings changed while resealing; retry")
		default:
			slog.Error("reseal credentials", "request_id", reqID, "err", err)
			operatorError(w, http.StatusInternalServerError, "could not reseal credentials and write the audit record; see the server log")
		}
		return
	}
	writeJSON(w, http.StatusOK, OperatorResealResponse{
		Resealed:   n,
		KeyVersion: keyVersion,
		RequestID:  reqID,
	})
}

func (g *Gateway) handleOperatorCreateKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in OperatorKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		operatorError(w, http.StatusBadRequest, "body must be a JSON key request")
		return
	}
	in.User = strings.TrimSpace(in.User)
	if in.User == "" {
		operatorError(w, http.StatusBadRequest, "user is required")
		return
	}
	if _, err := g.Access.PrincipalFor(in.User); errors.Is(err, access.ErrStoreUnreadable) {
		operatorError(w, http.StatusServiceUnavailable, err.Error())
		return
	} else if err != nil {
		operatorError(w, http.StatusNotFound, "no such active user: "+in.User)
		return
	}
	ttl := operatorDefaultExpiry
	if in.ExpiresIn != "" {
		d, err := time.ParseDuration(in.ExpiresIn)
		if err != nil || d <= 0 || d > operatorMaxExpiry {
			operatorError(w, http.StatusBadRequest, "expires_in must be a duration between 1s and 720h")
			return
		}
		ttl = d
	}
	if in.SubBudgetMicros != nil && *in.SubBudgetMicros < 0 {
		operatorError(w, http.StatusBadRequest, "sub_budget_micros must be zero or positive")
		return
	}
	currency := ""
	if in.SubBudgetMicros != nil {
		c, err := g.validateLimitCurrency(r.Context(), in.SubBudgetCurrency, errors.New("no exchange rate for this currency"))
		if err != nil {
			operatorError(w, http.StatusBadRequest, err.Error())
			return
		}
		currency = c
	}
	if in.Name == "" {
		in.Name = "operator-" + time.Now().UTC().Format("0102-1504")
	}
	expires := time.Now().UTC().Add(ttl)
	plain, k, err := g.Access.CreateScopedKey(r.Context(), in.User, in.Name, access.ScopedKeyOptions{
		ExpiresAt: &expires, AllowedModels: in.AllowedModels, SubBudgetMicros: in.SubBudgetMicros, SubBudgetCurrency: currency,
	}, access.AuditEvent{Actor: operatorActor, AuthMethod: operatorAuthMethod})
	if errors.Is(err, access.ErrKeyOptions) || errors.Is(err, access.ErrUnauthenticated) || errors.Is(err, access.ErrKeysDisabled) {
		operatorError(w, http.StatusBadRequest, "could not create the key: "+err.Error())
		return
	}
	if err != nil {
		slog.Error("save operator key", "err", err)
		operatorError(w, http.StatusInternalServerError, "could not save the key and its audit record; see the log of the gateway")
		return
	}
	k.Hash = ""
	writeJSON(w, http.StatusCreated, map[string]any{"key": plain, "meta": k})
}

func (g *Gateway) handleOperatorListKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := strings.TrimSpace(r.URL.Query().Get("user"))
	if user == "" {
		operatorError(w, http.StatusBadRequest, "user is required")
		return
	}
	keys, err := g.Access.ListMemberKeysForAdmin(r.Context(), user)
	if err != nil {
		operatorError(w, http.StatusNotFound, "no such user: "+user)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": nonNil(keys)})
}

func (g *Gateway) handleOperatorRevokeKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, id := strings.TrimSpace(r.URL.Query().Get("user")), r.PathValue("id")
	if user == "" {
		operatorError(w, http.StatusBadRequest, "user is required")
		return
	}
	if err := g.Access.RevokeMemberKeyForAdmin(r.Context(), user, id,
		access.AuditEvent{Actor: operatorActor, AuthMethod: operatorAuthMethod}); err != nil {
		if errors.Is(err, access.ErrNotFound) {
			operatorError(w, http.StatusNotFound, "no such user or active key")
			return
		}
		operatorError(w, http.StatusInternalServerError, "could not revoke the key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": id})
}
