package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeCloudflare answers like Cloudflare's generate-ice-servers endpoint.
func fakeCloudflare(t *testing.T, status int) (*httptest.Server, *int) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/key123/credentials/generate-ice-servers" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("unexpected request %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var body struct{ TTL int }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.TTL != 172800 {
			t.Errorf("ttl = %d, want 172800", body.TTL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"iceServers":[
			{"urls":["stun:stun.cloudflare.com:3478","stun:stun.cloudflare.com:443"]},
			{"urls":["turn:turn.cloudflare.com:3478?transport=udp","turns:turn.cloudflare.com:443?transport=tcp","stun:x:1"],
			 "username":"u1","credential":"c1"}]}`))
	}))
	t.Cleanup(ts.Close)
	old := cfBase
	cfBase = ts.URL + "/"
	t.Cleanup(func() { cfBase = old })
	return ts, &calls
}

func cfTestServer(t *testing.T) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := New(ctx, Config{AgentKey: strings.Repeat("k", 24), STUN: "stun:s:1",
		TURN: "turn:own:3478?transport=udp,turns:own:5349?transport=tcp", TURNSecret: "secret",
		CFTURNKeyID: "key123", CFTURNToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCloudflareRelayOnlyForAgents(t *testing.T) {
	_, calls := fakeCloudflare(t, http.StatusCreated)
	s := cfTestServer(t)
	if *calls != 1 {
		t.Fatalf("Cloudflare asked %d times at start, want 1", *calls)
	}
	agent := s.iceServers(true)
	if len(agent) != 2 || agent[1].Username != "u1" || len(agent[1].URLs) != 2 || !strings.HasPrefix(agent[1].URLs[0], "turn:turn.cloudflare.com") {
		t.Fatalf("agent ice servers = %+v", agent)
	}
	viewer := s.iceServers(false)
	for _, v := range viewer {
		if v.Username == "u1" {
			t.Fatalf("Cloudflare credentials handed to an anonymous viewer: %+v", viewer)
		}
	}
	if len(viewer) != 2 || len(viewer[1].URLs) != 1 || viewer[1].URLs[0] != "turns:own:5349?transport=tcp" {
		t.Fatalf("viewer ice servers = %+v, want STUN + only the own TLS relay", viewer)
	}
}

func TestCloudflareDownFallsBackToOwnRelay(t *testing.T) {
	fakeCloudflare(t, http.StatusUnauthorized)
	s := cfTestServer(t)
	agent := s.iceServers(true)
	if len(agent) != 2 || len(agent[1].URLs) != 2 || agent[1].URLs[0] != "turn:own:3478?transport=udp" {
		t.Fatalf("with Cloudflare failing, agent ice servers = %+v; want the own relay", agent)
	}
}
