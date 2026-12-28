package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestMessageConfigurationDoesNotRequireVoIPCredentials(t *testing.T) {
	c := Config{Topic: "com.yakteam.phone", Environment: "production", KeyFile: "test.p8", KeyID: "KEY", TeamID: "TEAM",
		Message: &MessageConfig{Topic: "com.yakteam.phone", AlertToken: strings.Repeat("01", 32), SenderURI: "sip:81@example.com", SenderName: "Alice", Body: "Hello"}}
	path := filepath.Join(t.TempDir(), "config.yml")
	data, err := yaml.Marshal(groupedTestConfig(c))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadMessageConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Token != c.Message.AlertToken || loaded.Topic != "com.yakteam.phone" || loaded.Secret != "" {
		t.Fatal("message must use ordinary APNs credentials, not VoIP credentials")
	}
	loaded.Message.AlertToken = ""
	data, _ = yaml.Marshal(groupedTestConfig(loaded))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMessageConfig(path); err == nil || !strings.Contains(err.Error(), "message.alert_token") {
		t.Fatal("missing ordinary APNs token accepted")
	}
}

func TestMessagePayloadAndRequest(t *testing.T) {
	c := validConfig()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	c.KeyFile = filepath.Join(t.TempDir(), "test.p8")
	if err := os.WriteFile(c.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	c.Token = strings.Repeat("01", 32)
	c.Topic = "com.yakteam.phone"
	c.Message = &MessageConfig{AlertToken: c.Token, SenderURI: "sip:81@example.com", SenderName: "来信 İpek", Body: "Hello 你好"}
	body, err := messagePayload(*c.Message)
	if err != nil {
		t.Fatal(err)
	}
	var payload MessagePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Type != "message" || payload.APS.Alert.Title != c.Message.SenderName || payload.MessageBody != c.Message.Body || payload.APS.ContentAvailable != 1 {
		t.Fatal("wrong message fields")
	}
	client := &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != "https://api.push.apple.com/3/device/"+c.Token || request.Header.Get("apns-topic") != "com.yakteam.phone" || request.Header.Get("apns-push-type") != "alert" {
			t.Fatal("message request used VoIP endpoint, token or headers")
		}
		if request.Header.Get("apns-expiration") != "" {
			t.Fatal("message must not inherit call expiration")
		}
		actual, _ := io.ReadAll(request.Body)
		if !bytes.Equal(actual, body) || strings.Contains(string(actual), "yak_direct") || strings.Contains(string(actual), "push_secret") {
			t.Fatal("wrong message body")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if err := sendEncoded(c, body, "alert", io.Discard, client); err != nil {
		t.Fatal(err)
	}
	c.Message.SenderName = ""
	body, _ = messagePayload(*c.Message)
	if err := json.Unmarshal(body, &payload); err != nil || payload.APS.Alert.Title != c.Message.SenderURI {
		t.Fatal("empty sender name must fall back to sender URI")
	}
	for _, message := range []MessageConfig{
		{SenderURI: "", Body: "hello"},
		{SenderURI: "sip:81@example.com", Body: ""},
		{SenderURI: "sip:81@example.com", SenderName: strings.Repeat("名", 86), Body: "hello"},
		{SenderURI: "sip:81@example.com", Body: strings.Repeat("好", 1000)},
	} {
		if _, err := messagePayload(message); err == nil {
			t.Fatal("invalid or oversized message accepted")
		}
	}
	redacted := redactError(errors.New(c.Token+" "+c.Message.Body), c, "")
	if strings.Contains(redacted, c.Token) || strings.Contains(redacted, c.Message.Body) {
		t.Fatal("message diagnostics must redact token and body")
	}
}
