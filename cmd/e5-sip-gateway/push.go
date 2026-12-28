package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

type pushConfig struct {
	Enabled      bool   `json:"enabled"`
	URL          string `json:"url"`
	APIKey       string `json:"api_key"`
	CallerDomain string `json:"caller_domain"`
}

func loadPushConfig(path string) (pushConfig, error) {
	var c pushConfig
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil
		}
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	c.URL = strings.TrimSpace(c.URL)
	if c.URL != "" && !strings.HasPrefix(c.URL, "http://") && !strings.HasPrefix(c.URL, "https://") {
		return c, fmt.Errorf("invalid push url")
	}
	return c, nil
}

func (c pushConfig) pushCall(callID, number string) {
	if !c.Enabled || c.URL == "" {
		return
	}
	caller := strings.TrimSpace(number)
	if caller == "" {
		caller = "anonymous"
	}
	domain := strings.TrimSpace(c.CallerDomain)
	if domain == "" {
		domain = "e5.local"
	}
	body, err := json.Marshal(map[string]string{
		"caller_uri": "sip:" + caller + "@" + domain,
		"call_id":    callID,
	})
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 12 * time.Second}
	req, err := http.NewRequest(http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		log.Printf("push_call_request: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("push_call_failed: %v", err)
		return
	}
	defer resp.Body.Close()
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("push_call_status %d: %s", resp.StatusCode, strings.TrimSpace(string(detail)))
		return
	}
	log.Printf("push_call_accepted: %s", callID)
}