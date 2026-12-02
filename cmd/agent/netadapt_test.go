package main

import (
	"testing"
	"time"

	"github.com/pion/rtcp"
)

// run feeds the adapter one signal a second for d and returns the final level.
func run(a *adapter, now *time.Time, d time.Duration, sig netSignal) int {
	for end := now.Add(d); now.Before(end); {
		*now = now.Add(time.Second)
		a.update(*now, sig)
	}
	return a.level
}

func TestAdapterStepsDownWhenAQueueBuilds(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	clear := netSignal{rtt: 40 * time.Millisecond, sinceRR: time.Second}
	run(a, &now, 5*time.Second, clear)
	// Lag piles up (as through a slow relay): round trip grows to 900 ms.
	busy := netSignal{rtt: 900 * time.Millisecond, sinceRR: time.Second}
	if l := run(a, &now, 3*time.Second, busy); l != startLevel+1 {
		t.Fatalf("level after 3 s of queueing = %d, want %d", l, startLevel+1)
	}
	// While the queue drains it must not keep stepping down every second.
	if l := run(a, &now, 3*time.Second, busy); l != startLevel+1 {
		t.Fatalf("stepped down again while draining: level %d", l)
	}
	// Still congested after draining: step down again, but never past the last level.
	if l := run(a, &now, 2*time.Minute, busy); l != len(levels)-1 {
		t.Fatalf("level after long congestion = %d, want %d", l, len(levels)-1)
	}
}

func TestAdapterClimbsBackAndBacksOff(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	clear := netSignal{rtt: 40 * time.Millisecond, sinceRR: time.Second}
	if l := run(a, &now, 10*time.Second, clear); l != 0 {
		t.Fatalf("clear link: level %d, want 0 (full quality)", l)
	}
	// Full quality is too much: congestion right after the step up.
	busy := netSignal{rtt: 600 * time.Millisecond, sinceRR: time.Second}
	run(a, &now, 3*time.Second, busy)
	if a.level != 1 || a.upWait <= firstUpWait {
		t.Fatalf("after failed step up: level %d, upWait %v; want 1 and a longer wait", a.level, a.upWait)
	}
}

func TestAdapterLossAndStall(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	if l := run(a, &now, 3*time.Second, netSignal{rtt: 50 * time.Millisecond, loss: 0.2, sinceRR: time.Second}); l != startLevel+1 {
		t.Fatalf("20%% loss: level %d", l)
	}
	b := newAdapter(now)
	if l := run(b, &now, 3*time.Second, netSignal{sinceRR: 6 * time.Second}); l != startLevel+1 {
		t.Fatalf("no reports for 6 s: level %d", l)
	}
	// No reports at all yet (browser hasn't sent one): no change.
	c := newAdapter(now)
	if l := run(c, &now, 3*time.Second, netSignal{}); l != startLevel {
		t.Fatalf("no reports yet: level %d", l)
	}
}

func TestScalePreset(t *testing.T) {
	hi := presets["high"]
	if p := scalePreset(hi, 0); p != hi {
		t.Fatalf("level 0 changed the preset")
	}
	p := scalePreset(hi, 2) // 35% of 8 Mbps = 2.8 Mbps
	if p.bitrate != 2_800_000 || p.maxW != 1600 {
		t.Fatalf("high at level 2 = %d bps, %d px", p.bitrate, p.maxW)
	}
	if p := scalePreset(presets["low"], len(levels)-1); p.bitrate != minBitrate || p.maxW != 960 {
		t.Fatalf("low at last level = %d bps, %d px", p.bitrate, p.maxW)
	}
	if p := scalePreset(presets["ultra"], 1); p.maxW != 0 { // 9.6 Mbps keeps native size
		t.Fatalf("ultra at level 1 width %d", p.maxW)
	}
}

func TestRTTFromReceiverReport(t *testing.T) {
	m := newNetMon()
	m.videoSS = 42
	sent := time.Now().Add(-250 * time.Millisecond) // our sender report went out 250 ms ago
	held := uint32(65536 / 20)                      // the browser held it 50 ms before replying
	m.onRTCP([]rtcp.Packet{&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{
		{SSRC: 7, LastSenderReport: ntpCompact(sent), Delay: 0, FractionLost: 255}, // another stream: ignored
		{SSRC: 42, LastSenderReport: ntpCompact(sent), Delay: held, FractionLost: 26},
	}}})
	sig := m.signal(time.Now())
	if sig.rtt < 180*time.Millisecond || sig.rtt > 230*time.Millisecond {
		t.Fatalf("rtt = %v, want about 200 ms", sig.rtt)
	}
	if sig.loss < 0.02 || sig.loss > 0.04 {
		t.Fatalf("loss = %v, want about 3%% (smoothed 10%%)", sig.loss)
	}
}
