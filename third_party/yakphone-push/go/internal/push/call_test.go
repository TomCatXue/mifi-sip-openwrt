package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"
)

func TestPayloadAndJWT(t *testing.T) {
	secret := make([]byte, 32)
	callID := "pbx-shared-call@host"
	body, err := payload(secret, "sip:81@example.com", "来电 İpek", &callID)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := base64.StdEncoding.DecodeString(body.Signature)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body.Direct))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		t.Fatal("invalid HMAC")
	}
	var call IncomingCall
	if err := json.Unmarshal([]byte(body.Direct), &call); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(call.Nonce)
	if err != nil || id.Version() != 4 || call.CallerName != "来电 İpek" || call.CallID == nil || *call.CallID != callID {
		t.Fatal("invalid call fields or nonce")
	}
	other, err := payload(secret, "sip:81@example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other.Direct, "call_id") || other.Direct == body.Direct {
		t.Fatal("optional call ID or nonce incorrect")
	}
	repeated, err := payload(secret, "sip:81@example.com", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var withoutID, repeatedWithoutID IncomingCall
	if err := json.Unmarshal([]byte(other.Direct), &withoutID); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(repeated.Direct), &repeatedWithoutID); err != nil {
		t.Fatal(err)
	}
	if withoutID.CallID != nil || repeatedWithoutID.CallID != nil || withoutID.Nonce == repeatedWithoutID.Nonce {
		t.Fatal("independent calls without a configured ID must have fresh nonces and no fixed call ID")
	}
	if _, err = payload(secret, "", "", nil); err == nil {
		t.Fatal("empty caller accepted")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.p8")
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	jwt, err := providerJWT(Config{KeyFile: path, KeyID: "TESTKEY", TeamID: "TESTTEAM"})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(raw) != 64 {
		t.Fatal("invalid ES256 signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:])) {
		t.Fatal("JWT verification failed")
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var h JWTHeader
	if json.Unmarshal(header, &h) != nil || h.Algorithm != "ES256" || h.KeyID != "TESTKEY" {
		t.Fatal("invalid JWT header")
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	var c JWTClaims
	if err != nil || json.Unmarshal(claims, &c) != nil || c.Issuer != "TESTTEAM" || c.IssuedAt == 0 {
		t.Fatal("invalid JWT claims")
	}
}

func TestPayloadValidation(t *testing.T) {
	for _, id := range []string{"", strings.Repeat("x", 257), "bad\nheader", string([]byte{0xff})} {
		if _, err := payload(make([]byte, 32), "sip:81@example.com", "", &id); err == nil {
			t.Fatal("invalid call ID accepted")
		}
	}
	if _, err := payload(make([]byte, 32), strings.Repeat("x", 1025), "", nil); err == nil {
		t.Fatal("oversized caller accepted")
	}
	if _, err := payload(make([]byte, 32), "sip:81@example.com", strings.Repeat("x", 257), nil); err == nil {
		t.Fatal("oversized caller name accepted")
	}
}

func validConfig() Config {
	return Config{
		Token: strings.Repeat("01", 32), Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Topic: "com.yakteam.phone.voip", Environment: "production", KeyFile: "test.p8",
		KeyID: "TESTKEY", TeamID: "TESTTEAM", CallerURI: "sip:81@example.com", CallerName: "来电 İpek",
	}
}

func groupedTestConfig(c Config) FileConfig {
	return FileConfig{
		Common: &CommonConfig{Environment: c.Environment,
			KeyFile: c.KeyFile, KeyID: c.KeyID, TeamID: c.TeamID},
		Call:    &CallConfig{Topic: c.Topic, Token: c.Token, Secret: c.Secret, CallerURI: c.CallerURI, CallerName: c.CallerName, CallID: c.CallID},
		Message: c.Message,
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yml")
	config := validConfig()
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := yaml.Marshal(groupedTestConfig(config))
	if err != nil {
		t.Fatal(err)
	}
	write(data)
	loaded, err := loadConfig(path)
	if err != nil || loaded.CallerName != config.CallerName || loaded.KeyFile != filepath.Join(dir, "test.p8") {
		t.Fatalf("configuration not loaded correctly: %v", err)
	}
	for _, test := range []struct {
		name string
		edit func(*Config)
	}{
		{"token", func(c *Config) { c.Token = "bad-token" }},
		{"secret", func(c *Config) { c.Secret = "AA==" }},
		{"topic", func(c *Config) { c.Topic = "other.app.voip" }},
		{"environment", func(c *Config) { c.Environment = "other" }},
		{"key", func(c *Config) { c.KeyFile = "" }},
		{"key ID", func(c *Config) { c.KeyID = "" }},
		{"team ID", func(c *Config) { c.TeamID = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := validConfig()
			test.edit(&c)
			data, err := yaml.Marshal(groupedTestConfig(c))
			if err != nil {
				t.Fatal(err)
			}
			write(data)
			if _, err := loadConfig(path); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
	for _, invalid := range [][]byte{[]byte("token: ["), []byte("caller_uri: [true]"), append(data, []byte("---\n{}\n")...), {0xff}} {
		write(invalid)
		if _, err := loadConfig(path); err == nil {
			t.Fatal("malformed configuration accepted")
		}
	}
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSend(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "test.p8")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		environment string
		status      int
	}{
		{"production", "production", 200},
		{"sandbox", "development", 200},
		{"rejected", "production", 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := validConfig()
			c.KeyFile, c.Environment = keyPath, test.environment
			requests := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				host := "api.push.apple.com"
				if c.Environment == "development" {
					host = "api.sandbox.push.apple.com"
				}
				if r.Method != "POST" || r.URL.Scheme != "https" || r.URL.Host != host || r.URL.Path != "/3/device/"+c.Token {
					t.Fatal("incorrect APNs endpoint")
				}
				if r.Header.Get("apns-topic") != c.Topic || r.Header.Get("apns-push-type") != "voip" || r.Header.Get("apns-priority") != "10" || r.Header.Get("apns-expiration") != "0" || r.Header.Get("content-type") != "application/json" {
					t.Fatal("incorrect APNs headers")
				}
				if _, err := uuid.Parse(r.Header.Get("apns-id")); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(r.Header.Get("authorization"), "bearer ") {
					t.Fatal("missing JWT")
				}
				var body PushPayload
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Direct == "" || body.Signature == "" {
					t.Fatal("invalid request payload")
				}
				response := &http.Response{StatusCode: test.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"reason":"BadDeviceToken"}`))}
				response.Header.Set("apns-id", "response-id")
				return response, nil
			})}
			var output bytes.Buffer
			err := send(c, &output, client)
			if (err != nil) != (test.status == 400) {
				t.Fatalf("unexpected send result: %v", err)
			}
			if strings.Contains(output.String(), c.Token) || strings.Contains(output.String(), c.Secret) || strings.Contains(output.String(), "bearer ") {
				t.Fatal("credential leaked")
			}
			var result APNsResult
			if json.Unmarshal(output.Bytes(), &result) != nil || result.Status != test.status || result.APNsID != "response-id" || requests != 1 {
				t.Fatal("invalid APNs result")
			}
			if (test.status == 200 && result.Reason != "accepted") || (test.status == 400 && result.Reason != "BadDeviceToken") {
				t.Fatal("incorrect APNs reason")
			}
		})
	}
}

func testKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.p8")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func diagnostic(t *testing.T, err error) errorResult {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	var output bytes.Buffer
	if err := writeError(&output, err); err != nil {
		t.Fatal(err)
	}
	var result errorResult
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestConfigurationDiagnosticsIdentifyFields(t *testing.T) {
	for _, test := range []struct {
		field string
		edit  func(*Config)
	}{
		{"token", func(c *Config) { c.Token = "not-a-token" }},
		{"push_secret", func(c *Config) { c.Secret = "not-base64" }},
		{"environment", func(c *Config) { c.Environment = "other" }},
		{"topic", func(c *Config) { c.Topic = "other" }},
		{"key_file", func(c *Config) { c.KeyFile = "" }},
		{"key_id", func(c *Config) { c.KeyID = "" }},
		{"team_id", func(c *Config) { c.TeamID = "" }},
	} {
		t.Run(test.field, func(t *testing.T) {
			c := validConfig()
			test.edit(&c)
			data, err := yaml.Marshal(groupedTestConfig(c))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = loadConfig(path)
			if err == nil || !strings.Contains(err.Error(), test.field) {
				t.Fatalf("missing field-specific diagnosis: %v", err)
			}
		})
	}
}

func TestYAMLDiagnosticsDoNotEchoSensitiveScalars(t *testing.T) {
	c := validConfig()
	for _, data := range []string{
		"caller_uri: [\"" + c.Token + "\"]\n",
		"caller_name: [\"" + c.Secret + "\"]\n",
		"token: [\n",
		"unexpected_field: secret-value\n",
	} {
		path := filepath.Join(t.TempDir(), "config.yml")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := loadConfig(path)
		if err == nil {
			t.Fatal("malformed YAML accepted")
		}
		message := err.Error()
		if !strings.Contains(message, "YAML") || !strings.Contains(message, "line ") {
			t.Fatalf("missing YAML error location: %s", message)
		}
		for _, secret := range []string{c.Token, c.Secret, "secret-value"} {
			if strings.Contains(message, secret) {
				t.Fatal("YAML diagnosis leaked scalar values")
			}
		}
	}
}

func TestNetworkDiagnosticsAreDetailedAndRedacted(t *testing.T) {
	c := validConfig()
	c.KeyFile = testKey(t)
	for _, name := range []string{"dns", "timeout", "url-and-jwt"} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			var jwt string
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				jwt = strings.TrimPrefix(r.Header.Get("authorization"), "bearer ")
				switch name {
				case "dns":
					return nil, &net.DNSError{Name: r.URL.Host, Err: "no such host"}
				case "timeout":
					return nil, &net.DNSError{Name: r.URL.Host, Err: "i/o timeout", IsTimeout: true}
				default:
					return nil, errors.New(r.URL.String() + " secret=" + c.Secret + " JWT=" + jwt)
				}
			})}
			var output bytes.Buffer
			result := diagnostic(t, send(c, &output, client))
			if result.Stage != "network" || result.Hint == "" || !strings.Contains(result.Error, "api.push.apple.com") || requests != 1 {
				t.Fatalf("incorrect network diagnosis: %+v", result)
			}
			if name == "dns" && !strings.Contains(result.Error, "no such host") {
				t.Fatal("DNS cause missing")
			}
			if name == "timeout" && !strings.Contains(result.Error, "timeout") {
				t.Fatal("timeout cause missing")
			}
			for _, secret := range []string{c.Token, c.Secret, jwt} {
				if strings.Contains(result.Error, secret) || strings.Contains(output.String(), secret) {
					t.Fatal("network diagnosis leaked credentials")
				}
			}
		})
	}
}

func TestDiagnosticsRedactBothCallAndMessageSecrets(t *testing.T) {
	c := validConfig()
	c.Message = &MessageConfig{Secret: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))}
	for _, value := range []string{c.Secret, c.Message.Secret} {
		message := redactError(errors.New("upstream error secret="+value), c, "")
		if strings.Contains(message, value) {
			t.Fatal("device secret leaked in diagnostic")
		}
	}
}

func TestSigningAndPayloadDiagnostics(t *testing.T) {
	c := validConfig()
	c.KeyFile = filepath.Join(t.TempDir(), "missing-key.p8")
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatal("invalid configuration must not send a request")
		return nil, errors.New("unexpected request")
	})}
	var output bytes.Buffer
	result := diagnostic(t, send(c, &output, client))
	if result.Stage != "signing" || !strings.Contains(result.Error, "missing-key.p8") || !strings.Contains(result.Error, "no such file") {
		t.Fatalf("missing key diagnosis: %+v", result)
	}
	c.CallerURI = ""
	result = diagnostic(t, send(c, &output, client))
	if result.Stage != "payload" || !strings.Contains(result.Hint, "caller_uri") {
		t.Fatalf("missing payload diagnosis: %+v", result)
	}
}

func TestAPNsDiagnosticsPreserveStatusAndReason(t *testing.T) {
	c := validConfig()
	c.KeyFile = testKey(t)
	for _, test := range []struct {
		name   string
		body   string
		status int
		reason string
	}{
		{"bad-token", `{"reason":"BadDeviceToken"}`, 400, "BadDeviceToken"},
		{"bad-key", `{"reason":"InvalidProviderToken"}`, 403, "InvalidProviderToken"},
		{"html-error", "<html>" + c.Token + c.Secret + "</html>", 502, "InvalidAPNsResponse"},
		{"missing-reason", `{}`, 503, "MissingAPNsReason"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				return &http.Response{StatusCode: test.status, Header: http.Header{"Apns-Id": []string{"request-id"}}, Body: io.NopCloser(strings.NewReader(test.body))}, nil
			})}
			var output bytes.Buffer
			result := diagnostic(t, send(c, &output, client))
			var response APNsResult
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if result.Stage != "apns" || result.Hint == "" || response.Status != test.status || response.Reason != test.reason || response.APNsID != "request-id" || requests != 1 {
				t.Fatalf("APNs details lost: %+v %+v", result, response)
			}
			for _, secret := range []string{c.Token, c.Secret} {
				if strings.Contains(result.Error+output.String(), secret) {
					t.Fatal("APNs diagnosis leaked credentials")
				}
			}
		})
	}
}
