package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/gorilla/websocket"
)

// fakeOBS: an obs-websocket server that identifies every client and then
// sends events without pause -- so a message is nearly always in flight when
// the client disconnects.
func fakeOBS(t *testing.T) (string, func()) {
	up := websocket.Upgrader{}
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		wg.Add(1)
		defer wg.Done()
		defer c.Close()
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"op":0,"d":{"obsWebSocketVersion":"5.5.0","rpcVersion":1}}`))
		if _, _, err := c.ReadMessage(); err != nil { // Identify
			return
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"op":2,"d":{"negotiatedRpcVersion":1}}`))
		var wmu sync.Mutex
		go func() { // answer requests
			for {
				var m struct {
					D struct {
						RequestType string `json:"requestType"`
						RequestID   string `json:"requestId"`
					} `json:"d"`
				}
				if err := c.ReadJSON(&m); err != nil {
					return
				}
				wmu.Lock()
				_ = c.WriteJSON(map[string]any{"op": 7, "d": map[string]any{
					"requestType": m.D.RequestType, "requestId": m.D.RequestID,
					"requestStatus": map[string]any{"result": true, "code": 100},
					"responseData":  map[string]any{"obsVersion": "30.2.0"}}})
				wmu.Unlock()
			}
		}()
		ev := []byte(`{"op":5,"d":{"eventType":"CurrentProgramSceneChanged","eventIntent":4,"eventData":{"sceneName":"Live"}}}`)
		for {
			wmu.Lock()
			err := c.WriteMessage(websocket.TextMessage, ev)
			wmu.Unlock()
			if err != nil {
				return
			}
		}
	}))
	return strings.TrimPrefix(srv.URL, "http://"), func() { srv.Close(); wg.Wait() }
}

// Disconnect while OBS keeps talking must never panic in goobs' reader
// goroutine ("send on closed channel" ended the agent after hours of
// short-lived OBS connections). Fixed in third_party/goobs.
func TestGoobsDisconnectWhileReceiving(t *testing.T) {
	addr, stop := fakeOBS(t)
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	n := 0
	for time.Now().Before(deadline) {
		c, err := goobs.New(addr, goobs.WithResponseTimeoutDuration(2*time.Second))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		go func() {
			for range c.IncomingEvents {
			}
		}()
		done := make(chan struct{})
		go func() { // a request in flight while we disconnect
			defer close(done)
			_, _ = c.General.GetVersion()
		}()
		if n%2 == 0 {
			<-done
		}
		_ = c.Disconnect()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("request hangs after Disconnect")
		}
		n++
	}
	time.Sleep(200 * time.Millisecond) // let late reader goroutines run
	t.Logf("%d connect/disconnect rounds", n)
}
