package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Config contains validated per-request settings; FileConfig defines the YAML layout.
type Config struct {
	EncryptPayload bool
	Token          string
	Secret         string
	Topic          string
	Environment    string
	KeyFile        string
	KeyID          string
	TeamID         string
	CallerURI      string
	CallerName     string
	CallID         *string
	Message        *MessageConfig
}

type IncomingCall struct {
	Version    int     `json:"version"`
	Timestamp  int64   `json:"timestamp"`
	Nonce      string  `json:"nonce"`
	CallerURI  string  `json:"caller_uri"`
	CallerName string  `json:"caller_name"`
	CallID     *string `json:"call_id,omitempty"`
}

type PushPayload struct {
	APS       struct{} `json:"aps"`
	Direct    string   `json:"yak_direct"`
	Signature string   `json:"signature"`
}

type JWTHeader struct {
	Algorithm string `json:"alg"`
	KeyID     string `json:"kid"`
}

type JWTClaims struct {
	Issuer   string `json:"iss"`
	IssuedAt int64  `json:"iat"`
}

type APNsResult struct {
	Status int    `json:"status"`
	Reason string `json:"reason"`
	APNsID string `json:"apns_id"`
}

type commandError struct {
	stage string
	cause error
	hint  string
}

func (e *commandError) Error() string {
	return e.cause.Error()
}

func (e *commandError) Unwrap() error {
	return e.cause
}

type errorResult struct {
	Error string `json:"error"`
	Stage string `json:"stage"`
	Hint  string `json:"hint,omitempty"`
}

func writeError(output io.Writer, err error) error {
	result := errorResult{Error: "Unexpected error", Stage: "internal"}
	var detail *commandError
	if errors.As(err, &detail) {
		result.Error = detail.Error()
		result.Stage = detail.stage
		result.Hint = detail.hint
	}
	return json.NewEncoder(output).Encode(result)
}

// Decoder errors can include YAML scalar values; expose locations, not credentials.
var yamlLinePattern = regexp.MustCompile(`line [0-9]+`)

func yamlError(err error) error {
	locations := yamlLinePattern.FindAllString(err.Error(), -1)
	message := "invalid YAML syntax, unknown field or incorrect field type"
	if len(locations) > 0 {
		message += " (" + strings.Join(locations, ", ") + ")"
	}
	return errors.New(message)
}

func redactError(err error, c Config, jwt string) string {
	message := err.Error()
	secrets := []string{c.Token, c.Secret, jwt, c.CallerURI, c.CallerName}
	if c.Message != nil {
		secrets = append(secrets, c.Message.AlertToken, c.Message.Secret, c.Message.SenderURI, c.Message.SenderName, c.Message.Body)
	}
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "<redacted>")
			message = strings.ReplaceAll(message, url.PathEscape(secret), "<redacted>")
			message = strings.ReplaceAll(message, url.QueryEscape(secret), "<redacted>")
		}
	}
	return message
}

func apnsHint(reason string) string {
	switch reason {
	case "BadDeviceToken", "BadCertificateEnvironment", "BadEnvironmentKeyIdInToken":
		return "Check environment against the app's exported configuration and the APNs key environment. Development tokens use sandbox; App Store tokens use production."
	case "DeviceTokenNotForTopic", "BadTopic", "TopicDisallowed":
		return "Use the app's VoIP token and topic com.yakteam.phone.voip; verify that the APNs key is authorized for YakPhone."
	case "InvalidProviderToken", "MissingProviderToken", "Forbidden":
		return "Check common.key_file, common.key_id, common.team_id, key authorization and the server clock. Never print the P8 key or JWT."
	case "ExpiredProviderToken":
		return "Check the server clock and generate a fresh provider JWT."
	case "Unregistered", "ExpiredToken":
		return "Stop using this device token and obtain the current VoIP token from YakPhone."
	case "TooManyRequests", "TooManyProviderTokenUpdates", "InternalServerError", "ServiceUnavailable", "Shutdown":
		return "Check APNs availability and rate limits. This example does not retry automatically."
	default:
		return "Check the APNs status and reason. Do not blindly resend a real incoming-call notification."
	}
}

func payload(secret []byte, uri, name string, callID *string) (PushPayload, error) {
	if uri == "" || len(uri) > 1024 || !utf8.ValidString(uri) {
		return PushPayload{}, errors.New("caller_uri must be non-empty UTF-8 text of at most 1024 bytes")
	}
	if len(name) > 256 || !utf8.ValidString(name) {
		return PushPayload{}, errors.New("caller_name must be valid UTF-8 text of at most 256 bytes")
	}
	if callID != nil {
		if *callID == "" || len(*callID) > 256 || !utf8.ValidString(*callID) {
			return PushPayload{}, errors.New("call_id must be non-empty UTF-8 text of at most 256 bytes when provided")
		}
		for _, r := range *callID {
			if unicode.IsControl(r) {
				return PushPayload{}, errors.New("call_id must not contain control characters")
			}
		}
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return PushPayload{}, err
	}
	call := IncomingCall{Version: 1, Timestamp: time.Now().Unix(), Nonce: id.String(), CallerURI: uri, CallerName: name, CallID: callID}
	body, err := json.Marshal(call)
	if err != nil {
		return PushPayload{}, err
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return PushPayload{Direct: string(body), Signature: base64.StdEncoding.EncodeToString(mac.Sum(nil))}, nil
}

func loadProviderKey(c Config) (*ecdsa.PrivateKey, error) {
	data := []byte(publicAPNsPrivateKey)
	if c.KeyFile == "" {
		if c.Environment != "production" || c.KeyID != publicKeyID || c.TeamID != publicTeamID {
			return nil, errors.New("embedded APNs credential requires production and the dedicated public key metadata")
		}
	} else {
		var err error
		data, err = os.ReadFile(c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("read key_file %s: %w", c.KeyFile, err)
		}
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("key_file must contain a PEM-encoded PKCS#8 PRIVATE KEY (.p8)")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse PKCS#8 key_file: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("key_file must contain an ECDSA P-256 private key")
	}
	return key, nil
}

func providerJWT(c Config) (string, error) {
	key, err := loadProviderKey(c)
	if err != nil {
		return "", err
	}
	return signProviderJWT(c, key, time.Now())
}

func signProviderJWT(c Config, key *ecdsa.PrivateKey, now time.Time) (string, error) {
	header, err := json.Marshal(JWTHeader{Algorithm: "ES256", KeyID: c.KeyID})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(JWTClaims{Issuer: c.TeamID, IssuedAt: now.Unix()})
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func loadConfig(path string) (Config, error) {
	file, err := loadFileConfig(path)
	if err != nil {
		return Config{}, err
	}
	if file.Call == nil {
		return Config{}, errors.New("call configuration is required")
	}
	c := file.runtime()
	c.Token = file.Call.Token
	c.Secret = file.Call.Secret
	c.CallerURI = file.Call.CallerURI
	c.CallerName = file.Call.CallerName
	c.CallID = file.Call.CallID
	c.Topic = file.Call.Topic
	if c.Topic != "com.yakteam.phone.voip" {
		return Config{}, errors.New("call.topic must be com.yakteam.phone.voip")
	}
	token, err := hex.DecodeString(c.Token)
	if err != nil || len(token) == 0 {
		return Config{}, errors.New("call.token must be a non-empty hexadecimal VoIP device token, without spaces or angle brackets")
	}
	secret, err := base64.StdEncoding.Strict().DecodeString(c.Secret)
	if err != nil || len(secret) != 32 {
		return Config{}, errors.New("call.push_secret must be valid Base64 encoding exactly 32 bytes; copy it from YakPhone's push configuration")
	}
	return c, nil
}

func send(c Config, output io.Writer, client *http.Client) error {
	secret, err := base64.StdEncoding.Strict().DecodeString(c.Secret)
	if err != nil || len(secret) != 32 {
		return &commandError{stage: "configuration", cause: errors.New("push_secret must be valid Base64 encoding exactly 32 bytes")}
	}
	body, err := payload(secret, c.CallerURI, c.CallerName, c.CallID)
	if err != nil {
		return &commandError{stage: "payload", cause: err, hint: "Check call.caller_uri, call.caller_name and optional call.call_id."}
	}
	encoded, err := encodeCall(c, body)
	if err != nil {
		return &commandError{stage: "payload", cause: err}
	}
	if len(encoded) > 5120 {
		return &commandError{stage: "payload", cause: errors.New("VoIP payload exceeds 5120 bytes")}
	}
	return sendEncoded(c, encoded, "voip", output, client)
}

func sendEncoded(c Config, encoded []byte, pushType string, output io.Writer, client *http.Client) error {
	jwt, err := providerJWT(c)
	if err != nil {
		return &commandError{stage: "signing", cause: errors.New(redactError(err, c, "")), hint: "Check common.key_file, common.key_id, common.team_id and the APNs key format."}
	}
	return sendAuthorized(context.Background(), c, encoded, pushType, jwt, output, client)
}

func sendAuthorized(ctx context.Context, c Config, encoded []byte, pushType, jwt string, output io.Writer, client *http.Client) error {
	host := "https://api.push.apple.com"
	if c.Environment == "development" {
		host = "https://api.sandbox.push.apple.com"
	}
	request, err := http.NewRequestWithContext(ctx, "POST", host+"/3/device/"+c.Token, bytes.NewReader(encoded))
	if err != nil {
		return &commandError{stage: "request", cause: errors.New(redactError(err, c, jwt))}
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return &commandError{stage: "request", cause: err}
	}
	request.Header.Set("authorization", "bearer "+jwt)
	request.Header.Set("apns-topic", c.Topic)
	request.Header.Set("apns-push-type", pushType)
	request.Header.Set("apns-priority", "10")
	if pushType == "voip" {
		request.Header.Set("apns-expiration", "0")
	}
	request.Header.Set("apns-id", id.String())
	request.Header.Set("content-type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		// net/http includes the token-bearing request URL in url.Error.Error().
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		return &commandError{
			stage: "network",
			cause: fmt.Errorf("POST %s failed: %s", host, redactError(err, c, jwt)),
			hint:  "Check DNS, proxy, TLS and HTTP/2 connectivity to APNs on port 443. A timeout does not prove non-delivery; do not blindly resend.",
		}
	}
	defer response.Body.Close()
	reason := "accepted"
	var responseError error
	if response.StatusCode != 200 {
		var detail struct {
			Reason string `json:"reason"`
		}
		if err = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&detail); err != nil {
			reason = "InvalidAPNsResponse"
			responseError = fmt.Errorf("HTTP %d: response body is not a valid APNs error JSON", response.StatusCode)
		} else if detail.Reason == "" {
			reason = "MissingAPNsReason"
			responseError = fmt.Errorf("HTTP %d: APNs error response is missing reason", response.StatusCode)
		} else {
			reason = redactError(errors.New(detail.Reason), c, jwt)
		}
	}
	apnsID := redactError(errors.New(response.Header.Get("apns-id")), c, jwt)
	if err := json.NewEncoder(output).Encode(APNsResult{Status: response.StatusCode, Reason: reason, APNsID: apnsID}); err != nil {
		return &commandError{stage: "output", cause: err}
	}
	if response.StatusCode != 200 {
		if responseError == nil {
			responseError = fmt.Errorf("APNs rejected push: HTTP %d, reason=%s, apns_id=%s", response.StatusCode, reason, apnsID)
		}
		hint := apnsHint(reason)
		if pushType == "alert" {
			hint = messageHint
		}
		return &commandError{stage: "apns", cause: responseError, hint: hint}
	}
	return nil
}

func run() error {
	if len(os.Args) != 1 {
		return &commandError{stage: "arguments", cause: errors.New("arguments are not supported; edit conf/config.yml")}
	}
	executable, err := os.Executable()
	if err != nil {
		return &commandError{stage: "configuration", cause: err}
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return &commandError{stage: "configuration", cause: err}
	}
	c, err := loadConfig(filepath.Join(filepath.Dir(executable), "..", "conf", "config.yml"))
	if err != nil {
		return &commandError{stage: "configuration", cause: err, hint: "Edit conf/config.yml using the current token and push_secret exported by YakPhone. Quote string values in YAML."}
	}
	client, err := newAPNsClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return send(c, os.Stdout, client)
}

func RunCall() int {
	return runCommand(run)
}

func runCommand(command func() error) int {
	if err := command(); err != nil {
		if err := writeError(os.Stderr, err); err != nil {
			fmt.Fprintln(os.Stderr, `{"error":"Unable to write error details","stage":"output"}`)
		}
		return 1
	}
	return 0
}
