package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testAPIKey = "offline-api-key-not-a-real-secret-123456"

func testService(t *testing.T) *service {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	base := Config{Environment: "production", KeyID: "TESTKEY", TeamID: "TESTTEAM", Token: strings.Repeat("01", 32), Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Topic: "com.yakteam.phone.voip"}
	message := base
	message.Topic = "com.yakteam.phone"
	message.Message = &MessageConfig{Topic: message.Topic, AlertToken: base.Token, Secret: base.Secret}
	return &service{apiKey: sha256.Sum256([]byte(testAPIKey)), slots: make(chan struct{}, 8), call: &base, message: &message,
		provider: &cachedProvider{key: key, config: base}, client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Apns-Id": {"offline-id"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})}}
}

func requestService(s *service, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testAPIKey)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	s.ServeHTTP(recorder, request)
	return recorder
}

func TestServerValidationAndModes(t *testing.T) {
	s := testService(t)
	var calls atomic.Int32
	s.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var content map[string]any
		if json.Unmarshal(body, &content) != nil {
			t.Fatal("not JSON")
		}
		if r.Header.Get("apns-push-type") == "voip" && (content["yak_direct"] == nil || r.Header.Get("apns-expiration") != "0") {
			t.Fatal("legacy call changed")
		}
		if r.Header.Get("apns-push-type") == "alert" && (content["message_body"] != "Hello" || r.Header.Get("apns-expiration") != "") {
			t.Fatal("legacy message changed")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	for _, item := range []struct {
		path, body string
		status     int
	}{
		{"/v1/call", `{"caller_uri":"sip:81@example.com","caller_name":"Alice","call_id":"call-1"}`, 200},
		{"/v1/message", `{"sender_uri":"sip:81@example.com","sender_name":"Alice","body":"Hello"}`, 200},
		{"/v1/call", `{"caller_uri":""}`, 400},
		{"/v1/call", `{"caller_uri":"sip:81@example.com","token":"arbitrary"}`, 400},
		{"/v1/call", `{"caller_uri":"sip:81@example.com"}{}`, 400},
		{"/v1/call", `{"caller_uri":"sip:81@example.com","call_id":"bad\nheader"}`, 400},
		{"/v1/message", `{"sender_uri":"sip:81@example.com","body":""}`, 400},
		{"/v1/call", strings.Repeat("x", 17*1024), 400},
	} {
		response := requestService(s, item.path, item.body)
		if response.Code != item.status {
			t.Fatalf("%s: expected %d got %d", item.path, item.status, response.Code)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("invalid requests reached APNs")
	}
	unauthorized := httptest.NewRecorder()
	s.ServeHTTP(unauthorized, httptest.NewRequest("POST", "/v1/call", nil))
	if unauthorized.Code != 401 {
		t.Fatal("authentication missing")
	}
	s.slots = make(chan struct{}, 1)
	s.slots <- struct{}{}
	if requestService(s, "/v1/call", `{}`).Code != 429 {
		t.Fatal("backpressure missing")
	}
	<-s.slots
	s.message = nil
	if requestService(s, "/v1/message", `{}`).Code != 503 {
		t.Fatal("unconfigured message target accepted")
	}
}

func TestProviderCacheConcurrentRefresh(t *testing.T) {
	provider := testService(t).provider
	now := time.Unix(1000, 0)
	values := make(chan string, 32)
	var group sync.WaitGroup
	for i := 0; i < 32; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			value, err := provider.token(now)
			if err != nil {
				t.Error(err)
			}
			values <- value
		}()
	}
	group.Wait()
	close(values)
	first := ""
	for value := range values {
		if first == "" {
			first = value
		}
		if first != value {
			t.Fatal("JWT was regenerated per request")
		}
	}
	same, err := provider.token(now.Add(providerJWTLifetime - time.Second))
	if err != nil || same != first {
		t.Fatal("JWT refreshed too early")
	}
	refreshed, err := provider.token(now.Add(providerJWTLifetime))
	if err != nil || refreshed == first {
		t.Fatal("JWT was not refreshed")
	}
	if _, err := provider.token(now); err == nil {
		t.Fatal("clock rollback ignored")
	}
}

func TestServerUpstreamErrorsAndCancellation(t *testing.T) {
	s := testService(t)
	var attempts atomic.Int32
	s.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return &http.Response{StatusCode: 410, Header: http.Header{"Apns-Id": {"offline-id"}}, Body: io.NopCloser(strings.NewReader(`{"reason":"Unregistered"}`))}, nil
	})
	result := requestService(s, "/v1/call", `{"caller_uri":"sip:81@example.com"}`)
	if result.Code != 410 || !strings.Contains(result.Body.String(), "Unregistered") || attempts.Load() != 1 {
		t.Fatal("upstream details lost or notification retried")
	}
	s.client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/v1/call", strings.NewReader(`{"caller_uri":"sip:81@example.com"}`)).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+testAPIKey)
	r.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	s.ServeHTTP(out, r)
	if out.Code != 502 || !strings.Contains(out.Body.String(), "context canceled") || strings.Contains(out.Body.String(), s.call.Token) {
		t.Fatal("cancellation or error redaction failed")
	}
}

func TestAPNsHTTP2ConnectionReuse(t *testing.T) {
	var connections atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Error("HTTP/2 was not negotiated")
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(200)
	}))
	upstream.EnableHTTP2 = true
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	upstream.StartTLS()
	defer upstream.Close()
	client, err := newAPNsClient()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	transport := client.Transport.(*http.Transport)
	transport.TLSClientConfig.RootCAs.AddCert(upstream.Certificate())
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	c := *testService(t).call
	for i := 0; i < 3; i++ {
		var output bytes.Buffer
		if err := sendAuthorized(context.Background(), c, []byte(`{"aps":{}}`), "voip", "offline-jwt", &output, client); err != nil {
			t.Fatal(err)
		}
	}
	if connections.Load() != 1 {
		t.Fatal("APNs TLS connection was not reused", connections.Load())
	}
}
