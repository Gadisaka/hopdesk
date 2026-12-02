package main

// Adapting the video to the connection.
//
// The encoder used to send at a fixed bitrate (8 Mbps on High). On a link
// slower than that, and especially through the relay (TURN over TLS, which
// is TCP), the extra video piled up in buffers along the way, so the picture
// fell further and further behind: seconds of lag, growing. Now the agent
// watches the browser's receiver reports (round-trip time and packet loss),
// steps the bitrate and size down as soon as a queue builds up, and steps
// back up when the connection stays clear. The quality the viewer picks is
// the ceiling.

import (
	"context"
	"log"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// levels: share of the chosen quality's bitrate at each step down.
var levels = []float64{1, 0.6, 0.35, 0.2, 0.12}

const (
	minBitrate   = 250_000
	startLevel   = 1 // start a little below the ceiling, climb once the link proves clear
	firstUpWait  = 6 * time.Second
	maxUpWait    = 2 * time.Minute
	stallTimeout = 4 * time.Second // no receiver report for this long: treat as congested
)

// netSignal is what the receiver reports say about the connection right now.
type netSignal struct {
	rtt     time.Duration // latest round-trip time (0 = none yet)
	loss    float64       // smoothed share of packets lost (0..1)
	sinceRR time.Duration // time since the last receiver report (0 if none yet)
}

// adapter decides the level. It's pure logic, driven by update(), so it can
// be tested with made-up times.
type adapter struct {
	level      int
	lastChange time.Time
	lastUp     time.Time
	upWait     time.Duration
	congSince  time.Time // start of the current congested stretch (zero = not congested)
	clearSince time.Time // start of the current clear stretch (zero = not clear)
	drainUntil time.Time // after a step down, give the queue time to empty
	// base is the lowest round trip seen on this path: the connection with
	// nothing queued. Kept for the whole session (a lag that never goes away
	// must not become the new normal), reset when the path changes.
	base time.Duration
}

func newAdapter(now time.Time) *adapter {
	return &adapter{level: startLevel, lastChange: now, upWait: firstUpWait}
}

// newPath forgets the old path's round trip (e.g. relay -> direct).
func (a *adapter) newPath() { a.base = 0 }

// update looks at the latest signal and returns true if the level changed.
func (a *adapter) update(now time.Time, sig netSignal) bool {
	if sig.rtt > 0 && (a.base == 0 || sig.rtt < a.base) {
		a.base = sig.rtt
	}
	base := a.base
	queue := time.Duration(0)
	if sig.rtt > 0 && base > 0 {
		queue = sig.rtt - base
	}
	congested := sig.loss > 0.10 ||
		queue > max(200*time.Millisecond, base/2) ||
		sig.sinceRR > stallTimeout
	clear := !congested && sig.loss < 0.03 && queue < max(60*time.Millisecond, base/5) && sig.sinceRR < 2*time.Second

	if congested {
		a.clearSince = time.Time{}
		if a.congSince.IsZero() {
			a.congSince = now
		}
	} else {
		a.congSince = time.Time{}
		if clear {
			if a.clearSince.IsZero() {
				a.clearSince = now
			}
		} else {
			a.clearSince = time.Time{}
		}
	}

	// Step down: congested for 2 s, and the last step down has had time to drain.
	if congested && a.level < len(levels)-1 && now.Sub(a.congSince) >= 2*time.Second && now.After(a.drainUntil) {
		if !a.lastUp.IsZero() && now.Sub(a.lastUp) < 15*time.Second {
			a.upWait = min(a.upWait*2, maxUpWait) // that step up was too much: wait longer next time
		}
		a.level++
		a.lastChange, a.congSince = now, time.Time{}
		a.drainUntil = now.Add(min(8*time.Second, 3*time.Second+3*queue))
		return true
	}
	// Step up: clear for a while.
	if a.level > 0 && !a.clearSince.IsZero() && now.Sub(a.clearSince) >= a.upWait && now.Sub(a.lastChange) >= a.upWait {
		a.level--
		a.lastChange, a.lastUp, a.clearSince = now, now, time.Time{}
		return true
	}
	// A long stretch without trouble earns back quick step ups.
	if a.upWait > firstUpWait && now.Sub(a.lastChange) > time.Minute && !congested {
		a.upWait = firstUpWait
	}
	return false
}

// netMon follows one session's connection.
type netMon struct {
	mu      sync.Mutex
	ad      *adapter
	rtt     time.Duration
	loss    float64
	lastRR  time.Time
	sent    atomic.Int64 // video bytes sent, for the viewer's readout
	lvl     atomic.Int32
	videoSS uint32 // SSRC of the video track (0 = any)
}

func newNetMon() *netMon {
	m := &netMon{ad: newAdapter(time.Now())}
	m.lvl.Store(int32(m.ad.level))
	return m
}

// Level is the current step (0 = the chosen quality).
func (m *netMon) Level() int { return int(m.lvl.Load()) }

// preset returns the chosen quality scaled down to the current level.
func (m *netMon) preset(p preset) preset { return scalePreset(p, m.Level()) }

func scalePreset(p preset, level int) preset {
	level = max(0, min(level, len(levels)-1))
	if level == 0 {
		return p
	}
	p.bitrate = max(minBitrate, int(float64(p.bitrate)*levels[level]))
	if c := widthForBitrate(p.bitrate); c > 0 && (p.maxW == 0 || p.maxW > c) {
		p.maxW = c
	}
	return p
}

// widthForBitrate: fewer pixels at lower bitrates keep text readable
// instead of smearing it. 0 = no extra limit.
func widthForBitrate(br int) int {
	switch {
	case br >= 6_000_000:
		return 0
	case br >= 3_000_000:
		return 1920
	case br >= 1_500_000:
		return 1600
	case br >= 700_000:
		return 1280
	}
	return 960
}

// ntpCompact is the middle 32 bits of the NTP time, as used in RTCP reports.
func ntpCompact(t time.Time) uint32 {
	secs := uint64(t.Unix()) + 2208988800
	frac := uint64(t.Nanosecond()) << 32 / 1_000_000_000
	return uint32(secs<<16 | frac>>16)
}

// onRTCP takes the RTCP packets the browser sends back.
func (m *netMon) onRTCP(pkts []rtcp.Packet) {
	now := time.Now()
	for _, p := range pkts {
		rr, ok := p.(*rtcp.ReceiverReport)
		if !ok {
			continue
		}
		for _, r := range rr.Reports {
			if m.videoSS != 0 && r.SSRC != m.videoSS {
				continue
			}
			m.mu.Lock()
			m.lastRR = now
			m.loss = m.loss*0.7 + float64(r.FractionLost)/256*0.3
			if r.LastSenderReport != 0 {
				d := ntpCompact(now) - r.LastSenderReport - r.Delay
				if rtt := time.Duration(float64(d) / 65536 * float64(time.Second)); rtt >= 0 && rtt < 10*time.Second {
					m.rtt = rtt
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *netMon) signal(now time.Time) netSignal {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := netSignal{rtt: m.rtt, loss: m.loss}
	if !m.lastRR.IsZero() {
		s.sinceRR = now.Sub(m.lastRR)
	}
	return s
}

// connPath says how the session is connected: "direct" or "relay".
func connPath(pc *webrtc.PeerConnection) string {
	sctp := pc.SCTP()
	if sctp == nil || sctp.Transport() == nil || sctp.Transport().ICETransport() == nil {
		return ""
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Local == nil || pair.Remote == nil {
		return ""
	}
	if pair.Local.Typ == webrtc.ICECandidateTypeRelay || pair.Remote.Typ == webrtc.ICECandidateTypeRelay {
		return "relay"
	}
	return "direct"
}

// runNet adapts the level once a second and tells the viewer how the
// connection is doing every two seconds. It runs for the whole session.
func (s *session) runNet(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	m := s.net
	path, lastBytes, lastAt, n := "", int64(0), time.Now(), 0
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			sig := m.signal(now)
			m.mu.Lock()
			prev := m.ad.level
			changed := m.ad.update(now, sig)
			lvl := m.ad.level
			m.mu.Unlock()
			if changed {
				m.lvl.Store(int32(lvl))
				set, _ := s.getSettings()
				pr := scalePreset(presets[set.Quality], lvl)
				why := "connection is clear"
				if lvl > prev {
					why = "connection is busy"
				}
				log.Printf("session %s: %s (round trip %d ms, loss %.0f%%): video now %.1f Mbps, up to %s",
					s.short(), why, sig.rtt.Milliseconds(), sig.loss*100, float64(pr.bitrateFor(set.FPS))/1e6, widthLabel(pr.maxW))
			}
			n++
			if p := connPath(s.pc); p != "" && p != path {
				if path != "" {
					m.mu.Lock()
					m.ad.newPath()
					m.mu.Unlock()
				}
				path = p
				log.Printf("session %s: connected %s", s.short(), map[string]string{"direct": "directly", "relay": "through the relay (slower)"}[p])
			}
			if n%2 == 0 {
				b := m.sent.Load()
				secs := now.Sub(lastAt).Seconds()
				mbps := float64(b-lastBytes) * 8 / 1e6 / math.Max(secs, 0.001)
				lastBytes, lastAt = b, now
				s.sendCtrl(map[string]any{
					"t": "net", "path": path, "rtt": sig.rtt.Milliseconds(),
					"mbps": math.Round(mbps*10) / 10, "level": lvl,
				})
			}
		}
	}
}

func widthLabel(w int) string {
	if w == 0 {
		return "native size"
	}
	return strconv.Itoa(w) + " px wide"
}
