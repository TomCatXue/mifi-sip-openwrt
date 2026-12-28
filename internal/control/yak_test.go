package control

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kanoqwq/e5-sip-gateway/internal/config"
	"github.com/kanoqwq/e5-sip-gateway/internal/provision"
)

func yakPushPayload(token, alert, secret, environment, endpoint, topic string) string {
	raw, _ := json.Marshal(map[string]string{
		"token":       token,
		"alert_token": alert,
		"push_secret": secret,
		"environment": environment,
		"endpoint":    endpoint,
		"topic":       topic,
	})
	return string(raw)
}

func yakSaveRequest(payload string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"payload": payload})
	return raw
}

func yakTestService(t *testing.T) (Service, *[]string) {
	t.Helper()
	dir := t.TempDir()
	actions := []string{}
	s := Service{
		ConfigPath:  filepath.Join(dir, "e5", "config.json"),
		StatusPath:  filepath.Join(dir, "status.json"),
		YakDir:      filepath.Join(dir, "yakphone-push"),
		YakPushPath: filepath.Join(dir, "e5", "push.json"),
		YakAction: func(_ context.Context, name string) error {
			actions = append(actions, "yak:"+name)
			return nil
		},
		Action: func(_ context.Context, name string) error {
			actions = append(actions, "gateway:"+name)
			return nil
		},
	}
	c := config.Default()
	c.Enabled = true
	c.Listen = "192.168.77.1:5060"
	c.Accounts = []config.Account{{
		Username: "phone",
		Password: "test-fixture-account-value",
		Enabled:  true,
		SIM:      0,
		Incoming: true,
	}}
	if err := config.Save(s.ConfigPath, c); err != nil {
		t.Fatal(err)
	}
	return s, &actions
}

func TestYakProvisionRPCReturnsAccountAndQR(t *testing.T) {
	s, _ := yakTestService(t)
	result, err := s.Invoke("yak_provision", json.RawMessage(`{"username":"phone","transport":"TCP","ubus_rpc_session":"fixture"}`))
	if err != nil {
		t.Fatal(err)
	}
	binding, ok := result.(provision.YakBinding)
	if !ok {
		t.Fatalf("result type = %T", result)
	}
	if binding.Server != "192.168.77.1" || binding.Port != 5060 || binding.Transport != "TCP" || binding.Username != "phone" {
		t.Fatalf("unexpected binding: %+v", binding)
	}
	var document struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
		Account struct {
			Username              string   `json:"username"`
			Password              string   `json:"password"`
			Server                string   `json:"server"`
			Port                  int      `json:"port"`
			Transport             string   `json:"transport"`
			RandomContactUsername bool     `json:"randomContactUsername"`
			DTMFMode              string   `json:"dtmfMode"`
			CustomSIPHeaders      []string `json:"customSIPHeaders"`
			SRTPMode              string   `json:"srtpMode"`
			MediaNATMode          string   `json:"mediaNATMode"`
			CallerIDMode          string   `json:"callerIDMode"`
			CallerIDHeader        string   `json:"callerIDHeader"`
			OutboundProxy         *string  `json:"outboundProxy"`
		} `json:"account"`
	}
	if err := json.Unmarshal([]byte(binding.JSON), &document); err != nil {
		t.Fatal(err)
	}
	if document.Type != "yakphone.sip-account" || document.Version != 1 ||
		document.Account.Username != "phone" || document.Account.Password == "" ||
		document.Account.Server != "192.168.77.1" || document.Account.Port != 5060 ||
		document.Account.Transport != "TCP" || document.Account.RandomContactUsername ||
		document.Account.DTMFMode != "auto" || document.Account.CustomSIPHeaders == nil ||
		document.Account.SRTPMode != "none" || document.Account.MediaNATMode != "auto" ||
		document.Account.CallerIDMode != "default" || document.Account.CallerIDHeader != "p_preferred_identity" ||
		document.Account.OutboundProxy != nil {
		t.Fatalf("unexpected account document: %+v", document)
	}
	if !strings.HasPrefix(binding.PNG, "data:image/png;base64,") {
		t.Fatal("missing YakPhone QR image")
	}
	if _, err := s.Invoke("yak_provision", json.RawMessage(`{"username":"missing"}`)); err == nil || err.Error() != "provisioning_unavailable" {
		t.Fatalf("missing account error = %v", err)
	}
	if _, err := s.Invoke("yak_provision", json.RawMessage(`{"username":"phone","transport":"SCTP"}`)); err == nil || err.Error() != "invalid_yak_transport" {
		t.Fatalf("invalid transport error = %v", err)
	}
}

func TestYakPushSavePersistsRedactedStateAndDisablesWithoutDeleting(t *testing.T) {
	s, actions := yakTestService(t)
	_, configPath, serverPath, pushPath := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	previousConfig := []byte("common:\n  encrypt_payload: true\n  environment: \"production\"\ncall:\n  caller_uri: \"sip:custom@example.test\"\n  caller_name: \"Custom\"\nmessage:\n  sender_uri: \"sip:sender@example.test\"\n  sender_name: \"Sender\"\n  body: \"Body\"\n")
	if err := os.WriteFile(configPath, previousConfig, 0600); err != nil {
		t.Fatal(err)
	}
	apiKey := strings.Repeat("a9", 32)
	if err := os.WriteFile(serverPath, []byte("listen: \"127.0.0.1:8787\"\napi_key: \""+apiKey+"\"\nmax_concurrent: 8\n"), 0600); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("1a", 32)
	alert := strings.Repeat("2b", 32)
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	payload := yakPushPayload(token, alert, secret, "production", "https://api.push.apple.com", yakVoIPTopic)
	result, err := s.Invoke("yak_push_save", yakSaveRequest(payload))
	if err != nil {
		t.Fatal(err)
	}
	status, ok := result.(YakPushStatus)
	if !ok || !status.OK || !status.Configured || !status.Enabled || status.Environment != "production" ||
		status.TokenTail != token[len(token)-4:] || status.AlertTokenTail != alert[len(alert)-4:] || !status.HasPushSecret {
		t.Fatalf("unexpected save status: %+v", status)
	}
	if strings.Join(*actions, ",") != "yak:enable,yak:restart,gateway:restart" {
		t.Fatalf("unexpected actions: %v", *actions)
	}
	for _, path := range []string{configPath, serverPath, pushPath} {
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("file %s mode = %v, err = %v", path, info.Mode().Perm(), statErr)
		}
	}
	configRaw, _ := os.ReadFile(configPath)
	fields := parseSimpleYAML(configRaw)
	if fields["common.encrypt_payload"] != "true" || fields["call.caller_uri"] != "sip:custom@example.test" ||
		fields["call.token"] != token || fields["message.alert_token"] != alert ||
		fields["call.push_secret"] != secret || fields["message.push_secret"] != secret ||
		fields["call.topic"] != yakVoIPTopic || fields["message.topic"] != yakAlertTopic {
		t.Fatalf("unexpected rendered config fields: %+v", fields)
	}
	serverRaw, _ := os.ReadFile(serverPath)
	if got := parseSimpleYAML(serverRaw)["api_key"]; got != apiKey {
		t.Fatalf("existing API key was not preserved: %v", got)
	}
	push, exists, readErr := readGatewayPush(pushPath)
	if readErr != nil || !exists || !push.Enabled || push.URL != yakPushCallURL || push.APIKey != apiKey || push.CallerDomain != "e5.local" {
		t.Fatalf("unexpected gateway push config: %+v exists=%v err=%v", push, exists, readErr)
	}
	redacted, err := s.Invoke("yak_push_get", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	rawStatus, _ := json.Marshal(redacted)
	for _, secretValue := range []string{token, alert, secret, apiKey} {
		if strings.Contains(string(rawStatus), secretValue) {
			t.Fatal("secret escaped from yak_push_get")
		}
	}
	beforeActions := len(*actions)
	cleared, err := s.Invoke("yak_push_clear", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	clearedStatus := cleared.(YakPushStatus)
	if !clearedStatus.OK || !clearedStatus.Configured || clearedStatus.Enabled {
		t.Fatalf("unexpected clear status: %+v", clearedStatus)
	}
	if len(*actions) != beforeActions+1 || (*actions)[len(*actions)-1] != "gateway:restart" {
		t.Fatalf("unexpected clear actions: %v", *actions)
	}
	push, _, readErr = readGatewayPush(pushPath)
	if readErr != nil || push.Enabled {
		t.Fatalf("push was not disabled: %+v err=%v", push, readErr)
	}
	if raw, err := os.ReadFile(configPath); err != nil || !bytes.Contains(raw, []byte(token)) || !bytes.Contains(raw, []byte(secret)) {
		t.Fatal("clear deleted the stored YaK credentials")
	}
	beforeActions = len(*actions)
	if _, err := s.Invoke("yak_push_clear", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if len(*actions) != beforeActions {
		t.Fatal("idempotent clear restarted services again")
	}
}

func TestYakPushRejectsInvalidExportWithoutWriting(t *testing.T) {
	token := strings.Repeat("1a", 32)
	alert := strings.Repeat("2b", 32)
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	tests := []struct {
		name    string
		payload string
		code    string
	}{
		{name: "json", payload: "{", code: "invalid_yak_push_payload"},
		{name: "token", payload: yakPushPayload("xyz", alert, secret, "production", "", yakVoIPTopic), code: "invalid_yak_token"},
		{name: "alert", payload: yakPushPayload(token, "12xz", secret, "production", "", yakVoIPTopic), code: "invalid_yak_alert_token"},
		{name: "secret", payload: yakPushPayload(token, alert, "bm90LWEtMzItYnl0ZS1zZWNyZXQ=", "production", "", yakVoIPTopic), code: "invalid_yak_push_secret"},
		{name: "environment", payload: yakPushPayload(token, alert, secret, "staging", "", yakVoIPTopic), code: "invalid_yak_environment"},
		{name: "topic", payload: yakPushPayload(token, alert, secret, "production", "", "wrong.topic"), code: "invalid_yak_topic"},
		{name: "endpoint", payload: yakPushPayload(token, alert, secret, "production", "https://api.sandbox.push.apple.com", yakVoIPTopic), code: "invalid_yak_endpoint"},
		{name: "development", payload: yakPushPayload(token, alert, secret, "development", "https://api.sandbox.push.apple.com", yakVoIPTopic), code: "yak_development_keys_required"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, actions := yakTestService(t)
			_, configPath, serverPath, pushPath := s.yakPaths()
			_, err := s.Invoke("yak_push_save", yakSaveRequest(test.payload))
			if err == nil || err.Error() != test.code {
				t.Fatalf("error = %v, want %s", err, test.code)
			}
			for _, path := range []string{configPath, serverPath, pushPath} {
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("invalid save created %s", path)
				}
			}
			if len(*actions) != 0 {
				t.Fatalf("invalid save restarted services: %v", *actions)
			}
		})
	}
}

func TestYakPushAllowsDevelopmentWithExistingSigningKeys(t *testing.T) {
	s, _ := yakTestService(t)
	_, configPath, _, _ := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	previous := []byte("common:\n  encrypt_payload: false\n  environment: \"development\"\n  key_file: \"apns.p8\"\n  key_id: \"KEYID\"\n  team_id: \"TEAMID\"\n")
	if err := os.WriteFile(configPath, previous, 0600); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("3c", 32)
	alert := strings.Repeat("4d", 32)
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	payload := yakPushPayload(token, alert, secret, "development", "https://api.sandbox.push.apple.com", yakVoIPTopic)
	if _, err := s.Invoke("yak_push_save", yakSaveRequest(payload)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(configPath)
	fields := parseSimpleYAML(raw)
	if fields["common.environment"] != "development" || fields["common.key_file"] != "apns.p8" ||
		fields["common.key_id"] != "KEYID" || fields["common.team_id"] != "TEAMID" {
		t.Fatalf("development signing fields were lost: %+v", fields)
	}
}

func TestYakPushRestartFailureRollsBackFiles(t *testing.T) {
	s, actions := yakTestService(t)
	_, configPath, serverPath, pushPath := s.yakPaths()
	old := map[string][]byte{
		configPath: []byte("old-config\n"),
		serverPath: []byte("old-server\n"),
		pushPath:   []byte("{\"enabled\":false}\n"),
	}
	for path, data := range old {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	restart := 0
	s.YakAction = func(_ context.Context, name string) error {
		*actions = append(*actions, "yak:"+name)
		if name == "restart" {
			restart++
			if restart == 1 {
				return errors.New("restart failed")
			}
		}
		return nil
	}
	token := strings.Repeat("5e", 32)
	alert := strings.Repeat("6f", 32)
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	payload := yakPushPayload(token, alert, secret, "production", "https://api.push.apple.com", yakVoIPTopic)
	if _, err := s.Invoke("yak_push_save", yakSaveRequest(payload)); err == nil || err.Error() != "yak_push_restart_failed" {
		t.Fatalf("restart error = %v", err)
	}
	for path, want := range old {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("rollback mismatch for %s: %q err=%v", path, got, err)
		}
	}
}

func TestYakPushTestUsesSavedLocalServer(t *testing.T) {
	s, _ := yakTestService(t)
	_, _, _, pushPath := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(pushPath), 0700); err != nil {
		t.Fatal(err)
	}
	type capturedRequest struct {
		path, authorization string
		body                map[string]string
	}
	requests := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]string{}
		_ = json.Unmarshal(raw, &body)
		requests <- capturedRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: body}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":200,"reason":"accepted"}`))
	}))
	defer server.Close()
	apiKey := strings.Repeat("ab", 32)
	push := gatewayPushConfig{Enabled: true, URL: server.URL + "/v1/call", APIKey: apiKey, CallerDomain: "e5.local"}
	raw, _ := json.Marshal(push)
	if err := os.WriteFile(pushPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := s.Invoke("yak_push_test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	value, ok := result.(map[string]any)
	if !ok || value["ok"] != true || value["provider"] != "self_hosted" {
		t.Fatalf("unexpected test result: %#v", result)
	}
	captured := <-requests
	if captured.path != "/v1/call" || captured.authorization != "Bearer "+apiKey ||
		captured.body["caller_uri"] != "sip:test@local.invalid" || captured.body["caller_name"] != "YakPhone test" ||
		!strings.HasPrefix(captured.body["call_id"], "test-") {
		t.Fatalf("unexpected push request: path=%q auth=%q body=%v", captured.path, captured.authorization, captured.body)
	}
}

func TestYakPushTestReportsConfigurationAndUpstreamFailures(t *testing.T) {
	s, _ := yakTestService(t)
	_, _, _, pushPath := s.yakPaths()
	if err := os.MkdirAll(filepath.Dir(pushPath), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invoke("yak_push_test", json.RawMessage(`{}`)); err == nil || err.Error() != "yak_push_not_configured" {
		t.Fatalf("missing config error = %v", err)
	}
	var status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	push := gatewayPushConfig{Enabled: true, URL: server.URL + "/v1/call", APIKey: strings.Repeat("cd", 32), CallerDomain: "e5.local"}
	raw, _ := json.Marshal(push)
	if err := os.WriteFile(pushPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invoke("yak_push_test", json.RawMessage(`{}`)); err == nil || err.Error() != "yak_push_failed" {
		t.Fatalf("upstream failure error = %v", err)
	}
	status.Store(http.StatusBadRequest)
	if _, err := s.Invoke("yak_push_test", json.RawMessage(`{}`)); err == nil || err.Error() != "yak_push_rejected" {
		t.Fatalf("upstream rejection error = %v", err)
	}
}
