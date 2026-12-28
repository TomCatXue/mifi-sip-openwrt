package push

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

type CommonConfig struct {
	EncryptPayload bool   `yaml:"encrypt_payload,omitempty"`
	Environment    string `yaml:"environment"`
	KeyFile        string `yaml:"key_file"`
	KeyID          string `yaml:"key_id"`
	TeamID         string `yaml:"team_id"`
}

type CallConfig struct {
	Topic      string  `yaml:"topic"`
	Token      string  `yaml:"token"`
	Secret     string  `yaml:"push_secret"`
	CallerURI  string  `yaml:"caller_uri"`
	CallerName string  `yaml:"caller_name"`
	CallID     *string `yaml:"call_id,omitempty"`
}

type FileConfig struct {
	Common  *CommonConfig  `yaml:"common"`
	Call    *CallConfig    `yaml:"call,omitempty"`
	Message *MessageConfig `yaml:"message,omitempty"`
}

func loadFileConfig(path string) (FileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return FileConfig{}, fmt.Errorf("read configuration %s: %w", path, err)
	}
	if !utf8.Valid(data) {
		return FileConfig{}, errors.New("configuration must be UTF-8")
	}
	var c FileConfig
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		return FileConfig{}, yamlError(err)
	}
	var extra FileConfig
	if err := decoder.Decode(&extra); err != io.EOF {
		return FileConfig{}, errors.New("one YAML configuration document required")
	}
	if c.Common == nil {
		return FileConfig{}, errors.New("common configuration is required; use common, call and message groups")
	}
	if c.Common.Environment != "production" && c.Common.Environment != "development" {
		return FileConfig{}, errors.New("common.environment must be production or development")
	}
	if c.Common.KeyFile == "" && c.Common.KeyID == "" && c.Common.TeamID == "" {
		if c.Common.Environment != "production" {
			return FileConfig{}, errors.New("development requires common.key_file, common.key_id and common.team_id; the embedded key is production-only")
		}
		c.Common.KeyID = publicKeyID
		c.Common.TeamID = publicTeamID
		return c, nil
	}
	if c.Common.KeyFile == "" {
		return FileConfig{}, errors.New("common.key_file is required")
	}
	if c.Common.KeyID == "" {
		return FileConfig{}, errors.New("common.key_id is required")
	}
	if c.Common.TeamID == "" {
		return FileConfig{}, errors.New("common.team_id is required")
	}
	if !filepath.IsAbs(c.Common.KeyFile) {
		c.Common.KeyFile = filepath.Join(filepath.Dir(path), c.Common.KeyFile)
	}
	return c, nil
}

func (c FileConfig) runtime() Config {
	return Config{
		EncryptPayload: c.Common.EncryptPayload,
		Environment:    c.Common.Environment, KeyFile: c.Common.KeyFile,
		KeyID: c.Common.KeyID, TeamID: c.Common.TeamID, Message: c.Message,
	}
}
