package provision

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kanoqwq/e5-sip-gateway/internal/config"
)

func yakFixture() config.Config {
	c := config.Default()
	c.Enabled = true
	c.Listen = "192.168.77.1:5070"
	c.Accounts = []config.Account{{
		Username: "phone",
		Password: "test-fixture-account-value",
		Enabled:  true,
		SIM:      0,
		Incoming: true,
	}}
	return c
}

func TestYakProvisionBuildsDocumentAndQR(t *testing.T) {
	c := yakFixture()
	binding, err := YakProvision(c, "phone", "TCP")
	if err != nil {
		t.Fatal(err)
	}
	if binding.Server != "192.168.77.1" || binding.Port != 5070 || binding.Transport != "TCP" || binding.Username != "phone" {
		t.Fatalf("unexpected binding: %+v", binding)
	}
	var document struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
		Account struct {
			Name               string   `json:"name"`
			Server             string   `json:"server"`
			Port               int      `json:"port"`
			Transport          string   `json:"transport"`
			Username           string   `json:"username"`
			Password           string   `json:"password"`
			DisplayName        string   `json:"displayName"`
			Expires            int      `json:"expires"`
			IsEnabled          bool     `json:"isEnabled"`
			DisableVideo       bool     `json:"disableVideo"`
			EnabledAudioCodecs []string `json:"enabledAudioCodecs"`
		} `json:"account"`
	}
	if err := json.Unmarshal([]byte(binding.JSON), &document); err != nil {
		t.Fatal(err)
	}
	if document.Type != "yakphone.sip-account" || document.Version != 1 {
		t.Fatalf("unexpected envelope: %+v", document)
	}
	a := document.Account
	if a.Name != "phone" || a.Server != "192.168.77.1" || a.Port != 5070 || a.Transport != "TCP" ||
		a.Username != "phone" || a.Password != "test-fixture-account-value" || a.DisplayName != "phone" ||
		a.Expires != 300 || !a.IsEnabled || !a.DisableVideo || len(a.EnabledAudioCodecs) != 1 ||
		a.EnabledAudioCodecs[0] != "PCMU" {
		t.Fatalf("unexpected account: %+v", a)
	}
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(binding.PNG, prefix) {
		t.Fatalf("missing PNG data URL: %.40q", binding.PNG)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(binding.PNG, prefix))
	if err != nil || len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("invalid QR PNG: %v", err)
	}
}

func TestYakProvisionUsesAdvertisedAddress(t *testing.T) {
	c := yakFixture()
	c.AdvertiseIP = "192.168.77.2"
	binding, err := YakProvision(c, "phone", "UDP")
	if err != nil {
		t.Fatal(err)
	}
	if binding.Server != "192.168.77.2" {
		t.Fatalf("server = %q", binding.Server)
	}
}

func TestYakProvisionRequiresEnabledGatewayAndAccount(t *testing.T) {
	c := yakFixture()
	c.Enabled = false
	if _, err := YakProvision(c, "phone", "UDP"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled gateway error = %v", err)
	}
	c = yakFixture()
	c.Accounts[0].Enabled = false
	if _, err := YakProvision(c, "phone", "UDP"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled account error = %v", err)
	}
	c = yakFixture()
	if _, err := YakProvision(c, "missing", "UDP"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing account error = %v", err)
	}
	if _, err := YakProvision(yakFixture(), "phone", "SCTP"); !errors.Is(err, ErrInvalidTransport) {
		t.Fatalf("invalid transport error = %v", err)
	}
}
