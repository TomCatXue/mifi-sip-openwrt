package gateway

import (
	"testing"
	"time"

	"github.com/kanoqwq/e5-sip-gateway/internal/e5"
)

func TestIncomingCallPushRunsAlongsideActiveRegistration(t *testing.T) {
	gateway, _, _, _ := callServer(t)
	packets := incomingPackets(t, gateway)
	pushes := make(chan e5.Call, 2)
	gateway.Push = func(callID, number string) {
		pushes <- e5.Call{ID: callID, Number: number}
	}
	gateway.ObserveCalls(ringingSnapshot())
	incomingMessage(t, packets, "INVITE")
	select {
	case push := <-pushes:
		if push.ID != "71" || push.Number != "12345" {
			t.Fatalf("unexpected call push: %+v", push)
		}
	case <-time.After(time.Second):
		t.Fatal("active SIP registration suppressed call push")
	}
	gateway.ObserveCalls(ringingSnapshot())
	select {
	case push := <-pushes:
		t.Fatalf("call push repeated while ringing: %+v", push)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestIncomingCallPushSurvivesUnavailableObservation(t *testing.T) {
	gateway, _, _, _ := callServer(t)
	gateway.mu.Lock()
	delete(gateway.bindings, "phone")
	gateway.mu.Unlock()
	pushes := make(chan struct{}, 2)
	gateway.Push = func(_, _ string) { pushes <- struct{}{} }
	gateway.ObserveCalls(ringingSnapshot())
	select {
	case <-pushes:
	case <-time.After(time.Second):
		t.Fatal("unregistered call did not trigger push")
	}
	gateway.ObserveCalls(e5.Snapshot{})
	gateway.ObserveCalls(ringingSnapshot())
	select {
	case <-pushes:
		t.Fatal("unavailable observation cleared call push deduplication")
	case <-time.After(150 * time.Millisecond):
	}
}
