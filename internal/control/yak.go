package control

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kanoqwq/e5-sip-gateway/internal/config"
	"github.com/kanoqwq/e5-sip-gateway/internal/provision"
)

const (
	yakPushListen   = "127.0.0.1:8787"
	yakPushCallURL  = "http://127.0.0.1:8787/v1/call"
	yakPushHealthz  = "http://127.0.0.1:8787/healthz"
	yakVoIPTopic    = "com.yakteam.phone.voip"
	yakAlertTopic   = "com.yakteam.phone"
	yakMaxPayload   = 64 * 1024
	defaultCallerID = "sip:unknown@invalid"
)

var (
	yakPayloadInvalid      = errors.New("invalid_yak_push_payload")
	yakTokenInvalid        = errors.New("invalid_yak_token")
	yakAlertTokenInvalid   = errors.New("invalid_yak_alert_token")
	yakSecretInvalid       = errors.New("invalid_yak_push_secret")
	yakEnvironmentInvalid  = errors.New("invalid_yak_environment")
	yakTopicInvalid        = errors.New("invalid_yak_topic")
	yakEndpointInvalid     = errors.New("invalid_yak_endpoint")
	yakDevelopmentRequired = errors.New("yak_development_keys_required")
	yakPushUnavailable     = errors.New("yak_push_unavailable")
	yakPushRestartFailed   = errors.New("yak_push_restart_failed")
	yakPushNotConfigured   = errors.New("yak_push_not_configured")
	yakPushFailed          = errors.New("yak_push_failed")
	yakPushRejected        = errors.New("yak_push_rejected")
	gatewayRestartFailed   = errors.New("gateway_restart_failed")
	yakPushHealthClient    = &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}
	yakPushTestClient      = func() *http.Client {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		return &http.Client{
			Timeout:   12 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}()
)

type YakPushStatus struct {
	OK             bool   `json:"ok,omitempty"`
	Configured     bool   `json:"configured"`
	Enabled        bool   `json:"enabled"`
	Running        bool   `json:"running"`
	Environment    string `json:"environment,omitempty"`
	TokenTail      string `json:"token_tail,omitempty"`
	AlertTokenTail string `json:"alert_token_tail,omitempty"`
	HasPushSecret  bool   `json:"has_push_secret"`
}

type yakPushExport struct {
	AlertToken  string `json:"alert_token"`
	Endpoint    string `json:"endpoint"`
	Environment string `json:"environment"`
	PushSecret  string `json:"push_secret"`
	Token       string `json:"token"`
	Topic       string `json:"topic"`
}

type gatewayPushConfig struct {
	Enabled      bool   `json:"enabled"`
	URL          string `json:"url"`
	APIKey       string `json:"api_key"`
	CallerDomain string `json:"caller_domain"`
	SMSURL       string `json:"sms_url,omitempty"`
}

type privateFileWrite struct {
	path string
	data []byte
}

type fileSnapshot struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

func (s Service) yakProvision(cfg config.Config, raw json.RawMessage) (any, error) {
	var request struct {
		Username  string `json:"username"`
		Transport string `json:"transport"`
	}
	if json.Unmarshal(raw, &request) != nil || strings.TrimSpace(request.Username) == "" {
		return nil, errors.New("invalid_request")
	}
	binding, err := provision.YakProvision(cfg, strings.TrimSpace(request.Username), request.Transport)
	if errors.Is(err, provision.ErrUnavailable) {
		return nil, errors.New("provisioning_unavailable")
	}
	if errors.Is(err, provision.ErrInvalidTransport) {
		return nil, errors.New("invalid_yak_transport")
	}
	if err != nil {
		return nil, err
	}
	return binding, nil
}

func validYakGatewayPushURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/v1/call" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

func (s Service) yakPushTest() (any, error) {
	_, _, _, pushPath := s.yakPaths()
	push, exists, err := readGatewayPush(pushPath)
	if err != nil || !exists || !push.Enabled || !validYakGatewayPushURL(push.URL) || !validYakAPIKey(push.APIKey) {
		return nil, yakPushNotConfigured
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, yakPushFailed
	}
	body, err := json.Marshal(map[string]string{
		"call_id":     "test-" + hex.EncodeToString(id),
		"caller_uri":  "sip:test@local.invalid",
		"caller_name": "YakPhone test",
	})
	if err != nil {
		return nil, yakPushFailed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, push.URL, bytes.NewReader(body))
	if err != nil {
		return nil, yakPushNotConfigured
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+push.APIKey)
	response, err := yakPushTestClient.Do(request)
	if err != nil {
		return nil, yakPushFailed
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode >= 400 && response.StatusCode < 500 {
		return nil, yakPushRejected
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, yakPushFailed
	}
	return map[string]any{"ok": true, "provider": "self_hosted"}, nil
}

func (s Service) yakPaths() (dir, configPath, serverPath, pushPath string) {
	dir = s.YakDir
	if dir == "" {
		dir = "/etc/yakphone-push"
	}
	pushPath = s.YakPushPath
	if pushPath == "" {
		if s.ConfigPath != "" {
			pushPath = filepath.Join(filepath.Dir(s.ConfigPath), "push.json")
		} else {
			pushPath = "/etc/e5-sip/push.json"
		}
	}
	return dir, filepath.Join(dir, "config.yml"), filepath.Join(dir, "server.yml"), pushPath
}

func (s Service) yakPushGet() YakPushStatus {
	_, configPath, serverPath, pushPath := s.yakPaths()
	status := YakPushStatus{Running: s.yakPushHealthy(500 * time.Millisecond)}

	configRaw, configErr := os.ReadFile(configPath)
	fields := parseSimpleYAML(configRaw)
	token := fields["call.token"]
	alertToken := fields["message.alert_token"]
	secret := fields["call.push_secret"]
	environment := fields["common.environment"]
	status.TokenTail = tail(token, 4)
	status.AlertTokenTail = tail(alertToken, 4)
	status.HasPushSecret = validYakSecret(secret)
	if environment == "production" || environment == "development" {
		status.Environment = environment
	}
	if configErr != nil {
		fields = map[string]string{}
	}

	serverRaw, serverErr := os.ReadFile(serverPath)
	serverFields := parseSimpleYAML(serverRaw)
	maxConcurrent, concurrencyErr := strconv.Atoi(serverFields["max_concurrent"])
	serverConfigured := serverErr == nil && validYakAPIKey(serverFields["api_key"]) &&
		serverFields["listen"] == yakPushListen && concurrencyErr == nil && maxConcurrent >= 1 && maxConcurrent <= 128
	developmentConfigured := status.Environment != "development" ||
		(fields["common.key_file"] != "" && fields["common.key_id"] != "" && fields["common.team_id"] != "")
	status.Configured = configErr == nil && serverConfigured &&
		validYakHexToken(token) && validYakHexToken(alertToken) &&
		validYakSecret(secret) && status.Environment != "" && developmentConfigured

	gatewayPush, _, pushErr := readGatewayPush(pushPath)
	status.Enabled = pushErr == nil && gatewayPush.Enabled
	return status
}

func (s Service) yakPushSave(raw json.RawMessage) (any, error) {
	var request struct {
		Payload string `json:"payload"`
	}
	if json.Unmarshal(raw, &request) != nil || strings.TrimSpace(request.Payload) == "" || len(request.Payload) > yakMaxPayload {
		return nil, errors.New("invalid_request")
	}
	export, err := parseYakPushExport(request.Payload)
	if err != nil {
		return nil, err
	}
	yakDir, configPath, serverPath, pushPath := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(pushPath), 0700); err != nil {
		return nil, yakPushUnavailable
	}
	err = withPrivateLock(pushPath+".lock", func() error {
		previousConfig, configErr := os.ReadFile(configPath)
		if configErr != nil && !os.IsNotExist(configErr) {
			return yakPushUnavailable
		}
		previousFields := parseSimpleYAML(previousConfig)
		configData, renderErr := renderYakConfig(export, previousFields)
		if renderErr != nil {
			return renderErr
		}

		existingPush, _, pushErr := readGatewayPush(pushPath)
		if pushErr != nil {
			existingPush = gatewayPushConfig{CallerDomain: "e5.local"}
		}
		apiKey, keyErr := s.yakAPIKey(serverPath, existingPush.APIKey)
		if keyErr != nil {
			return yakPushUnavailable
		}
		serverData := renderYakServer(apiKey)
		gatewayPush := gatewayPushConfig{
			Enabled:      true,
			URL:          yakPushCallURL,
			APIKey:       apiKey,
			CallerDomain: strings.TrimSpace(existingPush.CallerDomain),
			SMSURL:       strings.TrimSpace(existingPush.SMSURL),
		}
		if gatewayPush.CallerDomain == "" {
			gatewayPush.CallerDomain = "e5.local"
		}
		pushData, marshalErr := prettyJSON(gatewayPush)
		if marshalErr != nil {
			return yakPushUnavailable
		}
		if err := os.MkdirAll(yakDir, 0700); err != nil {
			return yakPushUnavailable
		}
		if err := os.Chmod(yakDir, 0700); err != nil {
			return yakPushUnavailable
		}
		snapshots, writeErr := writePrivateFiles([]privateFileWrite{
			{path: configPath, data: configData},
			{path: serverPath, data: serverData},
			{path: pushPath, data: pushData},
		})
		if writeErr != nil {
			return yakPushUnavailable
		}
		if restartErr := s.restartYakPush(); restartErr != nil {
			restoreSnapshots(snapshots)
			if snapshots[0].exists && snapshots[1].exists {
				_ = s.restartYakPush()
			}
			return yakPushRestartFailed
		}
		if restartErr := s.restartGateway(); restartErr != nil {
			restoreSnapshots(snapshots)
			if snapshots[0].exists && snapshots[1].exists {
				_ = s.restartYakPush()
			}
			_ = s.restartGateway()
			return gatewayRestartFailed
		}
		return nil
	})
	if err != nil {
		return nil, normalizeYakPushError(err)
	}
	status := s.yakPushGet()
	status.OK = true
	return status, nil
}

func (s Service) yakPushClear() (any, error) {
	_, _, serverPath, pushPath := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(pushPath), 0700); err != nil {
		return nil, yakPushUnavailable
	}
	err := withPrivateLock(pushPath+".lock", func() error {
		current, exists, readErr := readGatewayPush(pushPath)
		if readErr != nil {
			current = gatewayPushConfig{URL: yakPushCallURL, CallerDomain: "e5.local"}
		}
		if !exists && readErr == nil {
			return nil
		}
		if current.Enabled == false && readErr == nil {
			return nil
		}
		current.Enabled = false
		if current.URL == "" {
			current.URL = yakPushCallURL
		}
		if current.CallerDomain == "" {
			current.CallerDomain = "e5.local"
		}
		if current.APIKey == "" {
			current.APIKey, _ = s.yakAPIKey(serverPath, "")
		}
		data, err := prettyJSON(current)
		if err != nil {
			return yakPushUnavailable
		}
		snapshot, snapshotErr := takeSnapshot(pushPath)
		if snapshotErr != nil {
			return yakPushUnavailable
		}
		if err := writePrivateFile(pushPath, data); err != nil {
			return yakPushUnavailable
		}
		if err := s.restartGateway(); err != nil {
			restoreSnapshot(snapshot)
			_ = s.restartGateway()
			return gatewayRestartFailed
		}
		return nil
	})
	if err != nil {
		return nil, normalizeYakPushError(err)
	}
	status := s.yakPushGet()
	status.OK = true
	return status, nil
}

func parseYakPushExport(payload string) (yakPushExport, error) {
	payload = strings.TrimSpace(payload)
	if payload == "" || len(payload) > yakMaxPayload || !json.Valid([]byte(payload)) {
		return yakPushExport{}, yakPayloadInvalid
	}
	var export yakPushExport
	decoder := json.NewDecoder(strings.NewReader(payload))
	if err := decoder.Decode(&export); err != nil {
		return yakPushExport{}, yakPayloadInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return yakPushExport{}, yakPayloadInvalid
	}
	export.Token = strings.TrimSpace(export.Token)
	export.AlertToken = strings.TrimSpace(export.AlertToken)
	export.PushSecret = strings.TrimSpace(export.PushSecret)
	export.Environment = strings.TrimSpace(export.Environment)
	export.Topic = strings.TrimSpace(export.Topic)
	export.Endpoint = strings.TrimRight(strings.TrimSpace(export.Endpoint), "/")
	if !validYakHexToken(export.Token) {
		return yakPushExport{}, yakTokenInvalid
	}
	if !validYakHexToken(export.AlertToken) {
		return yakPushExport{}, yakAlertTokenInvalid
	}
	if !validYakSecret(export.PushSecret) {
		return yakPushExport{}, yakSecretInvalid
	}
	expectedEndpoint := ""
	switch export.Environment {
	case "production":
		expectedEndpoint = "https://api.push.apple.com"
	case "development":
		expectedEndpoint = "https://api.sandbox.push.apple.com"
	default:
		return yakPushExport{}, yakEnvironmentInvalid
	}
	if export.Topic != "" && export.Topic != yakVoIPTopic {
		return yakPushExport{}, yakTopicInvalid
	}
	if export.Endpoint != "" && export.Endpoint != expectedEndpoint {
		return yakPushExport{}, yakEndpointInvalid
	}
	return export, nil
}

func renderYakConfig(export yakPushExport, previous map[string]string) ([]byte, error) {
	encrypt := false
	if value, ok := previous["common.encrypt_payload"]; ok {
		encrypt, _ = strconv.ParseBool(value)
	}
	callerURI := previous["call.caller_uri"]
	if callerURI == "" {
		callerURI = defaultCallerID
	}
	callerName := previous["call.caller_name"]
	senderURI := previous["message.sender_uri"]
	if senderURI == "" {
		senderURI = defaultCallerID
	}
	senderName := previous["message.sender_name"]
	body := previous["message.body"]
	if body == "" {
		body = "New message"
	}

	var out strings.Builder
	out.WriteString("common:\n")
	fmt.Fprintf(&out, "  encrypt_payload: %t\n", encrypt)
	fmt.Fprintf(&out, "  environment: %s\n", strconv.Quote(export.Environment))
	if export.Environment == "development" {
		keyFile := strings.TrimSpace(previous["common.key_file"])
		keyID := strings.TrimSpace(previous["common.key_id"])
		teamID := strings.TrimSpace(previous["common.team_id"])
		if keyFile == "" || keyID == "" || teamID == "" {
			return nil, yakDevelopmentRequired
		}
		fmt.Fprintf(&out, "  key_file: %s\n", strconv.Quote(keyFile))
		fmt.Fprintf(&out, "  key_id: %s\n", strconv.Quote(keyID))
		fmt.Fprintf(&out, "  team_id: %s\n", strconv.Quote(teamID))
	}
	out.WriteString("call:\n")
	fmt.Fprintf(&out, "  topic: %s\n", strconv.Quote(yakVoIPTopic))
	fmt.Fprintf(&out, "  token: %s\n", strconv.Quote(export.Token))
	fmt.Fprintf(&out, "  push_secret: %s\n", strconv.Quote(export.PushSecret))
	fmt.Fprintf(&out, "  caller_uri: %s\n", strconv.Quote(callerURI))
	fmt.Fprintf(&out, "  caller_name: %s\n", strconv.Quote(callerName))
	out.WriteString("message:\n")
	fmt.Fprintf(&out, "  topic: %s\n", strconv.Quote(yakAlertTopic))
	fmt.Fprintf(&out, "  alert_token: %s\n", strconv.Quote(export.AlertToken))
	fmt.Fprintf(&out, "  push_secret: %s\n", strconv.Quote(export.PushSecret))
	fmt.Fprintf(&out, "  sender_uri: %s\n", strconv.Quote(senderURI))
	fmt.Fprintf(&out, "  sender_name: %s\n", strconv.Quote(senderName))
	fmt.Fprintf(&out, "  body: %s\n", strconv.Quote(body))
	return []byte(out.String()), nil
}

func renderYakServer(apiKey string) []byte {
	return []byte("listen: " + strconv.Quote(yakPushListen) + "\n" +
		"api_key: " + strconv.Quote(apiKey) + "\n" +
		"max_concurrent: 8\n")
}

func (s Service) yakAPIKey(serverPath, existing string) (string, error) {
	if validYakAPIKey(existing) {
		return strings.TrimSpace(existing), nil
	}
	if raw, err := os.ReadFile(serverPath); err == nil {
		current := strings.TrimSpace(parseSimpleYAML(raw)["api_key"])
		if validYakAPIKey(current) {
			return current, nil
		}
	}
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func readGatewayPush(path string) (gatewayPushConfig, bool, error) {
	var cfg gatewayPushConfig
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, false, nil
		}
		return cfg, false, err
	}
	if len(raw) > 64*1024 || json.Unmarshal(raw, &cfg) != nil {
		return gatewayPushConfig{}, true, yakPushUnavailable
	}
	return cfg, true, nil
}

func prettyJSON(value any) ([]byte, error) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func validYakHexToken(value string) bool {
	if value == "" || len(value) > 512 || len(value)%2 != 0 {
		return false
	}
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) > 0
}

func validYakSecret(value string) bool {
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(raw) == 32
}

func validYakAPIKey(value string) bool {
	return len(value) >= 32 && len(value) <= 256 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n")
}

func normalizeYakPushError(err error) error {
	for _, known := range []error{
		yakDevelopmentRequired, yakPushUnavailable, yakPushRestartFailed, gatewayRestartFailed,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return yakPushUnavailable
}

func tail(value string, n int) string {
	if len(value) <= n {
		return value
	}
	return value[len(value)-n:]
}

func parseSimpleYAML(raw []byte) map[string]string {
	result := map[string]string{}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		value := strings.TrimSpace(trimmed[colon+1:])
		indented := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if value == "" && !indented {
			section = key
			continue
		}
		fullKey := key
		if indented && section != "" {
			fullKey = section + "." + key
		}
		result[fullKey] = unquoteYAML(value)
	}
	return result
}

func unquoteYAML(value string) string {
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return value
}

func withPrivateLock(path string, action func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return action()
}

func writePrivateFiles(writes []privateFileWrite) ([]fileSnapshot, error) {
	snapshots := make([]fileSnapshot, 0, len(writes))
	for _, write := range writes {
		snapshot, err := takeSnapshot(write.path)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, snapshot)
	}
	for index, write := range writes {
		if err := writePrivateFile(write.path, write.data); err != nil {
			restoreSnapshots(snapshots[:index+1])
			return nil, err
		}
	}
	return snapshots, nil
}

func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return yakPushUnavailable
	}
	file, err := os.CreateTemp(dir, ".yak-*")
	if err != nil {
		return err
	}
	tempName := file.Name()
	defer os.Remove(tempName)
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func takeSnapshot(path string) (fileSnapshot, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fileSnapshot{path: path}, nil
		}
		return fileSnapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fileSnapshot{}, yakPushUnavailable
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileSnapshot{}, err
	}
	return fileSnapshot{path: path, data: data, mode: info.Mode().Perm(), exists: true}, nil
}

func restoreSnapshots(snapshots []fileSnapshot) {
	for index := len(snapshots) - 1; index >= 0; index-- {
		restoreSnapshot(snapshots[index])
	}
}

func restoreSnapshot(snapshot fileSnapshot) {
	if snapshot.path == "" {
		return
	}
	if !snapshot.exists {
		_ = os.Remove(snapshot.path)
		return
	}
	_ = writePrivateFile(snapshot.path, snapshot.data)
	if snapshot.mode != 0 {
		_ = os.Chmod(snapshot.path, snapshot.mode)
	}
}

func (s Service) restartYakPush() error {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	action := s.YakAction
	if action == nil {
		action = func(ctx context.Context, name string) error {
			return exec.CommandContext(ctx, "/etc/init.d/yakphone-push", name).Run()
		}
	}
	if err := action(ctx, "enable"); err != nil {
		return err
	}
	if err := action(ctx, "restart"); err != nil {
		return err
	}
	if s.YakAction == nil {
		return waitYakPushHealthy(ctx)
	}
	return nil
}

func (s Service) restartGateway() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if s.Action != nil {
		return s.Action(ctx, "restart")
	}
	return exec.CommandContext(ctx, "/etc/init.d/e5-sip-gateway", "restart").Run()
}

func (s Service) yakPushHealthy(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return yakPushHealthy(ctx)
}

func waitYakPushHealthy(ctx context.Context) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if yakPushHealthy(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func yakPushHealthy(ctx context.Context) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, yakPushHealthz, nil)
	if err != nil {
		return false
	}
	response, err := yakPushHealthClient.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 256))
	if err != nil {
		return false
	}
	var health struct {
		OK bool `json:"ok"`
	}
	return json.NewDecoder(bytes.NewReader(body)).Decode(&health) == nil && health.OK
}
