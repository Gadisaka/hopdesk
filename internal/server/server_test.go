package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"hopdesk/internal/proto"
)

func newTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := New(ctx, Config{AgentKey: strings.Repeat("k", 24)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	s.mu.Lock()
	s.agents["studio-mac"] = &peer{}
	s.mu.Unlock()
	return s, ts
}

func getOnline(t *testing.T, ts *httptest.Server, ids string, hdr map[string]string) (int, map[string]bool) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+"/online?ids="+ids, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Online map[string]bool `json:"online"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Online
}

func TestOnlineReportsOnlyAskedDevices(t *testing.T) {
	_, ts := newTestServer(t)
	code, on := getOnline(t, ts, "studio-mac,office-pc", map[string]string{"Sec-Fetch-Site": "same-origin"})
	if code != 200 || !on["studio-mac"] || on["office-pc"] || len(on) != 2 {
		t.Fatalf("code %d, online %v", code, on)
	}
}

func TestOnlineRefusesOtherSites(t *testing.T) {
	_, ts := newTestServer(t)
	if code, _ := getOnline(t, ts, "studio-mac", map[string]string{"Sec-Fetch-Site": "cross-site"}); code != http.StatusForbidden {
		t.Fatalf("cross-site request answered with %d", code)
	}
	if code, _ := getOnline(t, ts, "studio-mac", map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
		t.Fatalf("foreign origin answered with %d", code)
	}
}

func TestOnlineIsRateLimitedAndCapped(t *testing.T) {
	_, ts := newTestServer(t)
	many := strings.Repeat("dev,", 40) + "studio-mac"
	code, on := getOnline(t, ts, many, nil)
	if code != 200 || len(on) > presenceMaxIDs {
		t.Fatalf("code %d, %d names answered", code, len(on))
	}
	limited := false
	for i := 0; i < presenceBurst+2; i++ {
		if code, _ := getOnline(t, ts, "studio-mac", nil); code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("presence checks were never rate limited")
	}
}

func TestPageAllowsTheAppManifest(t *testing.T) {
	_, ts := newTestServer(t)
	resp, err := http.Get(ts.URL + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "manifest-src 'self'") {
		t.Fatalf("manifest: %d, CSP %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
}

func TestSeveralTURNURLs(t *testing.T) {
	s, err := New(context.Background(), Config{AgentKey: strings.Repeat("k", 24), STUN: "stun:s:1",
		TURN: "turn:r:3478?transport=udp, turns:r:5349?transport=tcp", TURNSecret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	ice := s.iceServers(false)
	if len(ice) != 2 || len(ice[1].URLs) != 2 || ice[1].URLs[1] != "turns:r:5349?transport=tcp" || ice[1].Credential == "" {
		t.Fatalf("ice servers = %+v", ice)
	}
	var exp int64
	fmt.Sscanf(ice[1].Username, "%d:", &exp)
	if left := time.Until(time.Unix(exp, 0)); left < 23*time.Hour {
		t.Fatalf("relay credentials expire in %v; long sessions would lose the relay", left)
	}
}

// dialAgent registers an agent over a real WebSocket and returns the
// connection and the server's first reply.
func dialAgent(t *testing.T, ts *httptest.Server, id string) (*websocket.Conn, proto.Msg) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	if err := ws.WriteJSON(proto.Msg{Type: "register", ID: id, Key: strings.Repeat("k", 24)}); err != nil {
		t.Fatal(err)
	}
	var reply proto.Msg
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := ws.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Time{})
	return ws, reply
}

func TestReconnectReplacesASilentConnection(t *testing.T) {
	_, ts := newTestServer(t)
	_, first := dialAgent(t, ts, "office-pc")
	if first.Type != "registered" {
		t.Fatalf("first connection: %+v", first)
	}
	// The first connection is never read from again, so it can't answer
	// pings: like a PC whose Wi-Fi dropped without closing the connection.
	start := time.Now()
	_, second := dialAgent(t, ts, "office-pc")
	if second.Type != "registered" {
		t.Fatalf("reconnect refused: %+v", second)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("reconnect took %v", d)
	}
}

func TestDuplicateThatStillAnswersIsRefused(t *testing.T) {
	_, ts := newTestServer(t)
	live, first := dialAgent(t, ts, "office-pc")
	if first.Type != "registered" {
		t.Fatalf("first connection: %+v", first)
	}
	go func() { // reading lets it answer pings, like a working agent
		for {
			if _, _, err := live.ReadMessage(); err != nil {
				return
			}
		}
	}()
	_, second := dialAgent(t, ts, "office-pc")
	if second.Type != "error" || second.Message != "id already online" {
		t.Fatalf("second device with the same name: %+v, want refused", second)
	}
}
