package push

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const messageHint = "Check message.alert_token (ordinary APNs token, NOT VoIP), common.environment, P8 authorization for com.yakteam.phone and message fields."

type MessageConfig struct {
	Topic      string `yaml:"topic"`
	Secret     string `yaml:"push_secret,omitempty"`
	AlertToken string `yaml:"alert_token"`
	SenderURI  string `yaml:"sender_uri"`
	SenderName string `yaml:"sender_name"`
	Body       string `yaml:"body"`
}

type messageAlert struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type messageAPS struct {
	Alert            messageAlert `json:"alert"`
	Sound            string       `json:"sound"`
	ContentAvailable int          `json:"content-available"`
}

type MessagePayload struct {
	APS         messageAPS `json:"aps"`
	Type        string     `json:"type"`
	CallerURI   string     `json:"caller_uri"`
	CallerName  string     `json:"caller_name"`
	MessageBody string     `json:"message_body"`
}

func loadMessageConfig(path string) (Config, error) {
	file, err := loadFileConfig(path)
	if err != nil {
		return Config{}, err
	}
	c := file.runtime()
	if c.Message == nil {
		return Config{}, errors.New("message configuration is required")
	}
	c.Topic = c.Message.Topic
	if c.Topic != "com.yakteam.phone" {
		return Config{}, errors.New("message.topic must be com.yakteam.phone")
	}
	if token, err := hex.DecodeString(c.Message.AlertToken); err != nil || len(token) == 0 {
		return Config{}, errors.New("message.alert_token must be a non-empty hexadecimal ordinary APNs token, NOT the VoIP token")
	}
	c.Token = c.Message.AlertToken
	c.Secret = c.Message.Secret
	if c.EncryptPayload {
		if _, err := encryptionKey(c.Secret); err != nil {
			return Config{}, errors.New("encrypted messages require message.push_secret: the same device's 32-byte Base64 secret")
		}
	}
	return c, nil
}

func messagePayload(c MessageConfig) ([]byte, error) {
	if c.SenderURI == "" || len(c.SenderURI) > 1024 || !utf8.ValidString(c.SenderURI) {
		return nil, errors.New("message.sender_uri must be non-empty UTF-8 text of at most 1024 bytes")
	}
	if len(c.SenderName) > 256 || !utf8.ValidString(c.SenderName) {
		return nil, errors.New("message.sender_name must be UTF-8 text of at most 256 bytes")
	}
	if c.Body == "" || !utf8.ValidString(c.Body) {
		return nil, errors.New("message.body must be non-empty UTF-8 text")
	}
	name := c.SenderName
	if name == "" {
		name = c.SenderURI
	}
	body, err := json.Marshal(MessagePayload{
		APS:  messageAPS{Alert: messageAlert{Title: name, Body: c.Body}, Sound: "default", ContentAvailable: 1},
		Type: "message", CallerURI: c.SenderURI, CallerName: c.SenderName, MessageBody: c.Body,
	})
	if err != nil {
		return nil, err
	}
	if len(body) > 4096 {
		return nil, errors.New("message payload exceeds 4096 bytes; shorten message.body")
	}
	return body, nil
}

func RunMessage() int {
	return runCommand(func() error {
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
		c, err := loadMessageConfig(filepath.Join(filepath.Dir(executable), "..", "conf", "config.yml"))
		if err != nil {
			return &commandError{stage: "configuration", cause: err, hint: messageHint}
		}
		body, err := messagePayload(*c.Message)
		if err != nil {
			return &commandError{stage: "payload", cause: err, hint: messageHint}
		}
		body, err = encodeMessage(c, body)
		if err != nil {
			return &commandError{stage: "payload", cause: err}
		}
		client, err := newAPNsClient()
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		return sendEncoded(c, body, "alert", os.Stdout, client)
	})
}
