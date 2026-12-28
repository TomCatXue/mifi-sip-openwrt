package gateway

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kanoqwq/e5-sip-gateway/internal/e5"
	"github.com/kanoqwq/e5-sip-gateway/internal/sip"
)

func smsSentChannel(s *Server) chan *sip.Message {
	sent := make(chan *sip.Message, 32)
	s.Send = func(raw []byte, _, _ string) {
		if message, err := sip.ParseMessage(raw); err == nil {
			sent <- message
		}
	}
	return sent
}

func assertNoSMSMessage(t *testing.T, sent chan *sip.Message, wait time.Duration) {
	t.Helper()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case message := <-sent:
			if message.Method == "MESSAGE" {
				t.Fatal("unexpected duplicate SIP MESSAGE")
			}
		case <-timer.C:
			return
		}
	}
}

func TestOfflineSMSPushSuccessSuppressesDuplicateSIPDelivery(t *testing.T) {
	s := server(t)
	s.Config.Accounts[0].Incoming = true
	if err := s.OpenInbox(filepath.Join(t.TempDir(), "queue.json")); err != nil {
		t.Fatal(err)
	}
	s.ObserveSMS(nil)
	started := make(chan struct{})
	release := make(chan struct{})
	s.PushSMS = func(number, text string) bool {
		close(started)
		<-release
		return true
	}
	s.ObserveSMS([]e5.SMS{{ID: 2, Direction: "in", Card: 1, Number: "123456", Text: "new message"}})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("SMS push was not started")
	}
	sent := smsSentChannel(s)
	register(t, s)
	assertNoSMSMessage(t, sent, 250*time.Millisecond)
	close(release)
	until(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queue.state.Pending) == 0
	})
	assertNoSMSMessage(t, sent, 250*time.Millisecond)
}

func TestOfflineSMSPushFailureFallsBackToSIP(t *testing.T) {
	s := server(t)
	s.Config.Accounts[0].Incoming = true
	if err := s.OpenInbox(filepath.Join(t.TempDir(), "queue.json")); err != nil {
		t.Fatal(err)
	}
	s.ObserveSMS(nil)
	pushes := make(chan struct{}, 2)
	s.PushSMS = func(number, text string) bool {
		pushes <- struct{}{}
		return false
	}
	s.ObserveSMS([]e5.SMS{{ID: 3, Direction: "in", Card: 1, Number: "123456", Text: "fallback message"}})
	select {
	case <-pushes:
	case <-time.After(time.Second):
		t.Fatal("SMS push was not called")
	}
	until(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.queue.pushing) == 0 && len(s.queue.state.Pending) == 1
	})
	sent := smsSentChannel(s)
	register(t, s)
	if len(sent) != 0 {
		t.Fatal("queued MESSAGE was sent before the REGISTER response returned")
	}
	message := sentMessage(t, sent, func(message *sip.Message) bool { return message.Method == "MESSAGE" })
	ack := message.Response(200, "OK")
	ack.Set("Via", message.Get("Via")+";received=127.0.0.1")
	s.Handle(ack.Bytes(), "127.0.0.1:29000", "udp")
	s.ObserveSMS([]e5.SMS{{ID: 3, Direction: "in", Card: 1, Number: "123456", Text: "fallback message"}})
	select {
	case <-pushes:
		t.Fatal("failed SMS push was repeated for the same native message")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestOnlineSMSDoesNotSendPush(t *testing.T) {
	s := server(t)
	s.Config.Accounts[0].Incoming = true
	if err := s.OpenInbox(filepath.Join(t.TempDir(), "queue.json")); err != nil {
		t.Fatal(err)
	}
	sent := smsSentChannel(s)
	register(t, s)
	s.ObserveSMS(nil)
	pushed := make(chan struct{}, 1)
	s.PushSMS = func(number, text string) bool {
		pushed <- struct{}{}
		return true
	}
	s.ObserveSMS([]e5.SMS{{ID: 4, Direction: "in", Card: 1, Number: "123456", Text: "online message"}})
	message := sentMessage(t, sent, func(message *sip.Message) bool { return message.Method == "MESSAGE" })
	if string(message.Body) != "online message" {
		t.Fatalf("unexpected SMS body: %q", string(message.Body))
	}
	select {
	case <-pushed:
		t.Fatal("online SMS was also sent to APNs")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestQueuedSMSWaitsForRegistrationResponse(t *testing.T) {
	s := server(t)
	s.Config.Accounts[0].Incoming = true
	if err := s.OpenInbox(filepath.Join(t.TempDir(), "queue.json")); err != nil {
		t.Fatal(err)
	}
	s.ObserveSMS(nil)
	s.ObserveSMS([]e5.SMS{{ID: 5, Direction: "in", Card: 1, Number: "123456", Text: "queued message"}})
	sent := smsSentChannel(s)
	register(t, s)
	if len(sent) != 0 {
		t.Fatal("queued MESSAGE was sent synchronously with the REGISTER response")
	}
	message := sentMessage(t, sent, func(message *sip.Message) bool { return message.Method == "MESSAGE" })
	ack := message.Response(200, "OK")
	ack.Set("Via", message.Get("Via")+";received=127.0.0.1")
	s.Handle(ack.Bytes(), "127.0.0.1:29000", "udp")
}
