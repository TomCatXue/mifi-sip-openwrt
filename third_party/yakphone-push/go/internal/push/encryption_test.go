package push

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEncryptedPayloadInterop(t *testing.T) {
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i)
	}
	c := Config{EncryptPayload: true, Secret: base64.StdEncoding.EncodeToString(secret), Topic: "com.yakteam.phone.voip"}
	body, err := payload(secret, "sip:81@example.com", "来电 İpek", nil)
	if err != nil {
		t.Fatal(err)
	}
	call, err := encodeCall(c, body)
	if err != nil {
		t.Fatal(err)
	}
	c.Topic = "com.yakteam.phone"
	message := MessageConfig{SenderURI: "sip:81@example.com", SenderName: "来电 İpek", Body: "Private 你好"}
	plain, err := messagePayload(message)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := encodeMessage(c, plain)
	if err != nil {
		t.Fatal(err)
	}
	for _, encoded := range [][]byte{call, encrypted} {
		var envelope encryptedPayload
		if err := json.Unmarshal(encoded, &envelope); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(encoded, []byte("sip:81")) || bytes.Contains(encoded, []byte("Private")) {
			t.Fatal("plaintext leaked")
		}
		key, err := encryptionKey(c.Secret)
		if err != nil {
			t.Fatal(err)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			t.Fatal(err)
		}
		combined, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		topic := "com.yakteam.phone.voip"
		if envelope.Kind == "message" {
			topic = "com.yakteam.phone"
		}
		aad := []byte(encryptionLabel + "|" + envelope.Kind + "|" + topic)
		opened, err := aead.Open(nil, combined[:12], combined[12:], aad)
		if err != nil || !bytes.Contains(opened, []byte("sip:81@example.com")) {
			t.Fatal("round trip failed", err)
		}
		combined[len(combined)-1] ^= 1
		if _, err := aead.Open(nil, combined[:12], combined[12:], aad); err == nil {
			t.Fatal("tampering accepted")
		}
		// Consumed by the offline cross-language/Swift interoperability test.
		fmt.Printf("ENCRYPTED_FIXTURE:%s\n", encoded)
	}
	c.EncryptPayload = false
	c.Topic = "com.yakteam.phone.voip"
	old, err := encodeCall(c, body)
	if err != nil || !bytes.Contains(old, []byte("yak_direct")) {
		t.Fatal("legacy protocol changed")
	}
	c.EncryptPayload = true
	c.Topic = "com.yakteam.phone"
	if _, err := encryptPayload(c.Secret, "message", c.Topic, []byte(strings.Repeat("x", 3500))); err == nil {
		t.Fatal("encrypted APNs size limit not enforced")
	}
	if _, err := encryptionKey("AA=="); err == nil {
		t.Fatal("short secret accepted")
	}
}
