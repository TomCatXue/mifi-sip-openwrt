package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

// APNs provider JWTs expire after one hour. Refresh at 50 minutes, not per push.
const providerJWTLifetime = 50 * time.Minute

type cachedProvider struct {
	mu       sync.Mutex
	key      *ecdsa.PrivateKey
	config   Config
	bearer   string
	issuedAt time.Time
}

func (p *cachedProvider) token(now time.Time) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.issuedAt.IsZero() && now.Before(p.issuedAt) {
		return "", errors.New("system clock moved backwards; synchronize the server clock")
	}
	if p.bearer != "" && now.Sub(p.issuedAt) < providerJWTLifetime {
		return p.bearer, nil
	}
	value, err := signProviderJWT(p.config, p.key, now)
	if err != nil {
		return "", err
	}
	p.bearer, p.issuedAt = value, now
	return value, nil
}

type ServerConfig struct {
	Listen        string `yaml:"listen"`
	APIKey        string `yaml:"api_key"`
	MaxConcurrent int    `yaml:"max_concurrent"`
}

func loadServerConfig(path string) (ServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ServerConfig{}, fmt.Errorf("read server configuration: %w", err)
	}
	var c ServerConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return c, yamlError(err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return c, errors.New("one server YAML document required")
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return c, errors.New("listen must be a host:port address")
	}
	if len(c.APIKey) < 32 || len(c.APIKey) > 256 || strings.TrimSpace(c.APIKey) != c.APIKey || strings.ContainsAny(c.APIKey, "\r\n") {
		return c, errors.New("api_key must contain 32-256 characters without surrounding whitespace or newlines")
	}
	if c.MaxConcurrent < 1 || c.MaxConcurrent > 128 {
		return c, errors.New("max_concurrent must be between 1 and 128")
	}
	return c, nil
}

type service struct {
	apiKey   [32]byte
	slots    chan struct{}
	call     *Config
	message  *Config
	provider *cachedProvider
	client   *http.Client
}

type callRequest struct {
	CallerURI  string  `json:"caller_uri"`
	CallerName string  `json:"caller_name"`
	CallID     *string `json:"call_id,omitempty"`
}

type messageRequest struct {
	SenderURI  string `json:"sender_uri"`
	SenderName string `json:"sender_name"`
	Body       string `json:"body"`
}

func apiError(w http.ResponseWriter, status int, message, stage string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResult{Error: message, Stage: stage})
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		apiError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json", "request")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(target); err != nil {
		apiError(w, http.StatusBadRequest, "invalid JSON, unknown fields or request too large", "request")
		return false
	}
	if err := decoder.Decode(&extra); err != io.EOF {
		apiError(w, http.StatusBadRequest, "one JSON object required", "request")
		return false
	}
	return true
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}
	auth := r.Header.Get("Authorization")
	supplied := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
	if !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare(s.apiKey[:], supplied[:]) != 1 {
		apiError(w, http.StatusUnauthorized, "unauthorized", "authorization")
		return
	}
	if r.URL.Path != "/v1/call" && r.URL.Path != "/v1/message" {
		apiError(w, http.StatusNotFound, "endpoint not found", "request")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		apiError(w, http.StatusMethodNotAllowed, "POST required", "request")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		apiError(w, http.StatusTooManyRequests, "too many concurrent pushes", "capacity")
		return
	}
	var c Config
	var encoded []byte
	var err error
	pushType := "voip"
	if r.URL.Path == "/v1/call" {
		if s.call == nil {
			apiError(w, http.StatusServiceUnavailable, "call target is not configured", "configuration")
			return
		}
		var input callRequest
		if !decodeRequest(w, r, &input) {
			return
		}
		c = *s.call
		c.CallerURI, c.CallerName, c.CallID = input.CallerURI, input.CallerName, input.CallID
		var body PushPayload
		var secret []byte
		secret, err = base64.StdEncoding.Strict().DecodeString(c.Secret)
		if err == nil {
			body, err = payload(secret, c.CallerURI, c.CallerName, c.CallID)
		}
		if err == nil {
			encoded, err = encodeCall(c, body)
		}
	} else {
		if s.message == nil {
			apiError(w, http.StatusServiceUnavailable, "message target is not configured", "configuration")
			return
		}
		var input messageRequest
		if !decodeRequest(w, r, &input) {
			return
		}
		c = *s.message
		value := *c.Message
		value.SenderURI, value.SenderName, value.Body = input.SenderURI, input.SenderName, input.Body
		c.Message = &value
		encoded, err = messagePayload(value)
		if err == nil {
			encoded, err = encodeMessage(c, encoded)
		}
		pushType = "alert"
	}
	if err != nil {
		apiError(w, http.StatusBadRequest, redactError(err, c, ""), "payload")
		return
	}
	limit := 5120
	if pushType == "alert" {
		limit = 4096
	}
	if len(encoded) > limit {
		apiError(w, http.StatusBadRequest, "payload exceeds APNs size limit", "payload")
		return
	}
	jwt, err := s.provider.token(time.Now())
	if err != nil {
		apiError(w, http.StatusBadGateway, "provider JWT unavailable: "+redactError(err, c, ""), "signing")
		return
	}
	var output bytes.Buffer
	err = sendAuthorized(r.Context(), c, encoded, pushType, jwt, &output, s.client)
	var result APNsResult
	if json.Unmarshal(output.Bytes(), &result) == nil && result.Status >= 200 && result.Status < 600 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(result.Status)
		_, _ = w.Write(output.Bytes())
		return
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = writeError(w, err)
		return
	}
	apiError(w, http.StatusBadGateway, "invalid upstream response", "apns")
}

func newService(settings ServerConfig, path string) (*service, error) {
	file, err := loadFileConfig(path)
	if err != nil {
		return nil, err
	}
	base := file.runtime()
	key, err := loadProviderKey(base)
	if err != nil {
		return nil, err
	}
	s := &service{apiKey: sha256.Sum256([]byte(settings.APIKey)), slots: make(chan struct{}, settings.MaxConcurrent), provider: &cachedProvider{key: key, config: base}}
	if file.Call != nil && file.Call.Token != "" {
		c, err := loadConfig(path)
		if err != nil {
			return nil, err
		}
		s.call = &c
	}
	if file.Message != nil && file.Message.AlertToken != "" {
		c, err := loadMessageConfig(path)
		if err != nil {
			return nil, err
		}
		s.message = &c
	}
	if s.call == nil && s.message == nil {
		return nil, errors.New("configure at least one target in conf/config.yml")
	}
	s.client, err = newAPNsClient()
	if err != nil {
		return nil, err
	}
	return s, nil
}

func RunServer() int {
	return runCommand(func() error {
		if len(os.Args) != 1 {
			return &commandError{stage: "arguments", cause: errors.New("arguments are not supported; edit conf/server.yml")}
		}
		executable, err := os.Executable()
		if err != nil {
			return &commandError{stage: "configuration", cause: err}
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return &commandError{stage: "configuration", cause: err}
		}
		folder := "/etc/yakphone-push"
		if _, statErr := os.Stat(filepath.Join(folder, "server.yml")); statErr != nil {
			folder = filepath.Join(filepath.Dir(executable), "..", "conf")
		}
		settings, err := loadServerConfig(filepath.Join(folder, "server.yml"))
		if err != nil {
			return &commandError{stage: "configuration", cause: err}
		}
		handler, err := newService(settings, filepath.Join(folder, "config.yml"))
		if err != nil {
			return &commandError{stage: "configuration", cause: err}
		}
		defer handler.client.CloseIdleConnections()
		server := &http.Server{Addr: settings.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 * 1024}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			if err := server.Shutdown(shutdown); err != nil {
				_ = server.Close()
			}
		}()
		fmt.Fprintln(os.Stderr, "YakPhone direct push HTTP service listening on", settings.Listen)
		err = server.ListenAndServe()
		stop()
		<-done
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return &commandError{stage: "server", cause: err}
		}
		return nil
	})
}
