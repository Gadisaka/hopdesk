package server

// Cloudflare's TURN relay (Cloudflare Realtime), as an alternative to running
// your own coturn. Cloudflare is close to almost everyone, and its own
// network carries the video between its sites, which avoids bad public
// routes between the two ends (for example a lossy link between a European
// datacenter and East Africa).
//
// Anyone holding the credentials can relay through the account, billed to
// its owner, and the viewer page and /config are public. So the Cloudflare
// credentials go only to agents, which have proved themselves with the agent
// key. One relay on the agent's side is enough for any connection: the
// viewer sends to it like to any internet address. Viewers keep only a TLS
// relay of your own (if configured), as a last resort for networks that
// block everything else.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"hopdesk/internal/proto"
)

const (
	cfTTL     = 48 * time.Hour // the longest Cloudflare allows
	cfRefresh = 12 * time.Hour // so handed-out credentials have 36+ hours left
	cfRetry   = time.Minute
)

// cfBase is Cloudflare's credentials API (changed in tests).
var cfBase = "https://rtc.live.cloudflare.com/v1/turn/keys/"

type cfTURN struct {
	keyID, token, base string
	client             *http.Client

	mu      sync.Mutex
	servers []proto.ICEServer
	expires time.Time
}

func newCFTURN(keyID, token string) *cfTURN {
	return &cfTURN{keyID: keyID, token: token, base: cfBase, client: &http.Client{Timeout: 15 * time.Second}}
}

// fetch asks Cloudflare for a new set of credentials.
func (c *cfTURN) fetch(ctx context.Context) error {
	body, _ := json.Marshal(map[string]int{"ttl": int(cfTTL / time.Second)})
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+c.keyID+"/credentials/generate-ice-servers", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("Cloudflare answered %s (check the TURN key ID and token)", resp.Status)
	}
	var r struct {
		ICEServers []proto.ICEServer `json:"iceServers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("unexpected answer from Cloudflare: %v", err)
	}
	var relays []proto.ICEServer
	for _, s := range r.ICEServers {
		if s.Username == "" || s.Credential == "" {
			continue // STUN only; we hand out STUN separately
		}
		var urls []string
		for _, u := range s.URLs {
			if strings.HasPrefix(u, "turn:") || strings.HasPrefix(u, "turns:") {
				urls = append(urls, u)
			}
		}
		if len(urls) > 0 {
			relays = append(relays, proto.ICEServer{URLs: urls, Username: s.Username, Credential: s.Credential})
		}
	}
	if len(relays) == 0 {
		return fmt.Errorf("Cloudflare sent no relay addresses")
	}
	c.mu.Lock()
	c.servers, c.expires = relays, time.Now().Add(cfTTL)
	c.mu.Unlock()
	return nil
}

// current returns the relay servers, or nil if there are no valid ones.
func (c *cfTURN) current() []proto.ICEServer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Until(c.expires) < time.Hour {
		return nil
	}
	return c.servers
}

// run keeps the credentials fresh until ctx ends.
func (c *cfTURN) run(ctx context.Context) {
	for {
		wait := cfRefresh
		if err := c.fetch(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("Cloudflare relay: %v; retrying in a minute", err)
			wait = cfRetry
		} else {
			log.Printf("Cloudflare relay ready (for agents)")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
