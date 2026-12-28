package provision

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/kanoqwq/e5-sip-gateway/internal/config"
	qrcode "github.com/skip2/go-qrcode"
)

type YakBinding struct {
	JSON      string `json:"json"`
	PNG       string `json:"png"`
	Server    string `json:"server"`
	Port      int    `json:"port"`
	Transport string `json:"transport"`
	Username  string `json:"username"`
}

type yakDocument struct {
	Type    string     `json:"type"`
	Version int        `json:"version"`
	Account yakAccount `json:"account"`
}

type yakAccount struct {
	Name                  string   `json:"name"`
	DisplayName           string   `json:"displayName"`
	Server                string   `json:"server"`
	Port                  int      `json:"port"`
	Transport             string   `json:"transport"`
	Username              string   `json:"username"`
	Password              string   `json:"password"`
	Expires               int      `json:"expires"`
	IsEnabled             bool     `json:"isEnabled"`
	RandomContactUsername bool     `json:"randomContactUsername"`
	DTMFMode              string   `json:"dtmfMode"`
	CustomSIPHeaders      []string `json:"customSIPHeaders"`
	SRTPMode              string   `json:"srtpMode"`
	DisableVideo          bool     `json:"disableVideo"`
	EnabledAudioCodecs    []string `json:"enabledAudioCodecs"`
	OutboundProxy         *string  `json:"outboundProxy"`
	OutboundProxy2        *string  `json:"outboundProxy2"`
	MediaNATMode          string   `json:"mediaNATMode"`
	STUNServer            *string  `json:"stunServer"`
	TurnServer            *string  `json:"turnServer"`
	TurnUsername          *string  `json:"turnUsername"`
	TurnPassword          *string  `json:"turnPassword"`
	ForceRelayOnWiFi      bool     `json:"forceRelayOnWifi"`
	CallerIDMode          string   `json:"callerIDMode"`
	CallerIDHeader        string   `json:"callerIDHeader"`
	PreferredIdentity     *string  `json:"preferredIdentity"`
	ClientCertPEM         *string  `json:"clientCertPEM"`
	CACertPEM             *string  `json:"caCertPEM"`
}

var ErrInvalidTransport = errors.New("invalid_yak_transport")

// YakProvision builds the documented yakphone.sip-account JSON document and a
// QR image for an enabled gateway account. It does not create a server-side
// grant: unlike Linphone's transient provisioning URL, the QR carries the
// account credentials directly.
func YakProvision(c config.Config, username, transport string) (YakBinding, error) {
	if err := c.Validate(); err != nil {
		return YakBinding{}, ErrUnavailable
	}
	transport = strings.ToUpper(strings.TrimSpace(transport))
	if transport == "" {
		transport = "UDP"
	}
	if transport != "UDP" && transport != "TCP" {
		return YakBinding{}, ErrInvalidTransport
	}
	a, err := account(c, username)
	if err != nil {
		return YakBinding{}, err
	}
	host, portText, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return YakBinding{}, ErrUnavailable
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return YakBinding{}, ErrUnavailable
	}
	server := host
	if c.AdvertiseIP != "" {
		server = c.AdvertiseIP
	}
	document := yakDocument{
		Type:    "yakphone.sip-account",
		Version: 1,
		Account: yakAccount{
			Name:               a.Username,
			DisplayName:        a.Username,
			Server:             server,
			Port:               port,
			Transport:          transport,
			Username:           a.Username,
			Password:           a.Password,
			Expires:            300,
			IsEnabled:          true,
			DTMFMode:           "auto",
			CustomSIPHeaders:   []string{},
			SRTPMode:           "none",
			DisableVideo:       true,
			EnabledAudioCodecs: []string{"PCMU"},
			MediaNATMode:       "auto",
			CallerIDMode:       "default",
			CallerIDHeader:     "p_preferred_identity",
		},
	}
	compact, err := json.Marshal(document)
	if err != nil {
		return YakBinding{}, ErrUnavailable
	}
	pretty, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return YakBinding{}, ErrUnavailable
	}
	png, err := qrcode.Encode(string(compact), qrcode.Medium, 320)
	if err != nil {
		return YakBinding{}, ErrUnavailable
	}
	return YakBinding{
		JSON:      string(pretty),
		PNG:       "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		Server:    server,
		Port:      port,
		Transport: transport,
		Username:  a.Username,
	}, nil
}
