package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

const encryptionLabel = "yakphone-push/aes-256-gcm/v1"

type encryptedPayload struct {
	APS        json.RawMessage `json:"aps"`
	Ciphertext string          `json:"yak_encrypted"`
	Algorithm  string          `json:"yak_algorithm"`
	Kind       string          `json:"yak_kind"`
	Version    int             `json:"yak_version"`
}

func encryptionKey(secret string) ([]byte, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(secret)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("encryption requires a 32-byte Base64 push_secret")
	}
	mac := hmac.New(sha256.New, raw)
	mac.Write([]byte(encryptionLabel))
	return mac.Sum(nil), nil
}

func encryptPayload(secret, kind, topic string, plaintext []byte) ([]byte, error) {
	key, err := encryptionKey(secret)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	aad := []byte(encryptionLabel + "|" + kind + "|" + topic)
	combined := gcm.Seal(nonce, nonce, plaintext, aad)
	aps := json.RawMessage(`{}`)
	limit := 5120
	if kind == "message" {
		aps = json.RawMessage(`{"alert":{"title":"YakPhone","loc-key":"push.direct.encrypted_message"},"sound":"default","content-available":1,"mutable-content":1}`)
		limit = 4096
	}
	body, err := json.Marshal(encryptedPayload{APS: aps, Ciphertext: base64.StdEncoding.EncodeToString(combined), Algorithm: "A256GCM", Kind: kind, Version: 1})
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, errors.New("encrypted payload exceeds APNs size limit; shorten caller/message fields")
	}
	return body, nil
}

func encodeCall(c Config, body PushPayload) ([]byte, error) {
	if c.EncryptPayload {
		return encryptPayload(c.Secret, "call", c.Topic, []byte(body.Direct))
	}
	return json.Marshal(body)
}

func encodeMessage(c Config, body []byte) ([]byte, error) {
	if !c.EncryptPayload {
		return body, nil
	}
	var content struct {
		Version    int    `json:"version"`
		Timestamp  int64  `json:"timestamp"`
		Nonce      string `json:"nonce"`
		Type       string `json:"type"`
		CallerURI  string `json:"caller_uri"`
		CallerName string `json:"caller_name"`
		Body       string `json:"message_body"`
	}
	if err := json.Unmarshal(body, &content); err != nil {
		return nil, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	content.Version, content.Timestamp, content.Nonce = 1, time.Now().Unix(), id.String()
	plaintext, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	return encryptPayload(c.Secret, "message", c.Topic, plaintext)
}
