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

var (
	resting = netSignal{rtt: 40 * time.Millisecond, sinceRR: time.Second}
	queued  = netSignal{rtt: 300 * time.Millisecond, sinceRR: time.Second} // 260 ms of queue
)

func TestAdapterStepsDownWhenAQueueBuilds(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	run(a, &now, 5*time.Second, resting)
	if l := run(a, &now, 2*time.Second, queued); l != 0 {
		t.Fatalf("stepped down after only 2 s of queue: level %d (steps cost a freeze, so they wait for sustained trouble)", l)
	}
	if l := run(a, &now, 2*time.Second, queued); l != 1 {
		t.Fatalf("level after 4 s of queueing = %d, want 1", l)
	}
	// While the queue drains it must not keep stepping down every few seconds.
	if l := run(a, &now, 2*time.Second, queued); l != 1 {
		t.Fatalf("stepped down again while draining: level %d", l)
	}
	// Still queued after draining: down again, but never past the last level.
	if l := run(a, &now, 3*time.Minute, queued); l != len(levels)-1 {
		t.Fatalf("level after long congestion = %d, want %d", l, len(levels)-1)
	}
}

func TestAdapterJumpsTwoLevelsWhenFarBehind(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	run(a, &now, 5*time.Second, resting)
	if l := run(a, &now, 4*time.Second, netSignal{rtt: 900 * time.Millisecond, sinceRR: time.Second}); l != 2 {
		t.Fatalf("level with a 860 ms queue = %d, want 2 (one freeze, not two)", l)
	}
}

func TestAdapterIgnoresSteadyLoss(t *testing.T) {
	// A lossy mobile link: a quarter of the packets are lost but nothing queues.
	// Sending less wouldn't help, only blur the picture.
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	lossy := netSignal{rtt: 130 * time.Millisecond, loss: 0.27, sinceRR: time.Second}
	if l := run(a, &now, 2*time.Minute, lossy); l != 0 {
		t.Fatalf("steady 27%% loss changed the level to %d", l)
	}
	// Heavy loss together with a growing queue is overload.
	b := newAdapter(now)
	run(b, &now, 5*time.Second, resting)
	if l := run(b, &now, 5*time.Second, netSignal{rtt: 120 * time.Millisecond, loss: 0.3, sinceRR: time.Second}); l != 1 {
		t.Fatalf("heavy loss plus a queue: level %d, want 1", l)
	}
}

func TestAdapterStall(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	if l := run(a, &now, 5*time.Second, netSignal{sinceRR: 6 * time.Second}); l != 1 {
		t.Fatalf("no reports for 6 s: level %d, want 1", l)
	}
	// No reports at all yet (the browser hasn't sent one): no change.
	c := newAdapter(now)
	if l := run(c, &now, 10*time.Second, netSignal{}); l != startLevel {
		t.Fatalf("no reports yet: level %d", l)
	}
}

func TestAdapterClimbsBackAndBacksOff(t *testing.T) {
	now := time.Unix(1000, 0)
	a := newAdapter(now)
	run(a, &now, 5*time.Second, resting)
	run(a, &now, 4*time.Second, queued)
	if a.level != 1 {
		t.Fatalf("setup: level %d, want 1", a.level)
	}
	if l := run(a, &now, 2*firstUpWait, resting); l != 0 {
		t.Fatalf("after the link cleared: level %d, want 0 (back to the chosen quality)", l)
	}
	// That step up was too much: congestion right after it.
	run(a, &now, 5*time.Second, queued)
	if a.level != 1 || a.upWait <= firstUpWait {
		t.Fatalf("after a failed step up: level %d, upWait %v; want 1 and a longer wait", a.level, a.upWait)
	}
}

func TestLevelsLowerFrameRateBeforeSize(t *testing.T) {
	hi := presets["high"]
	if p := scalePreset(hi, 0); p != hi {
		t.Fatalf("level 0 changed the preset")
	}
	for l := 0; l <= 2; l++ {
		if p := scalePreset(hi, l); p.maxW != hi.maxW {
			t.Fatalf("level %d already shrank the picture to %d px", l, p.maxW)
		}
	}
	if p := scalePreset(hi, 2); p.bitrate != 2_600_000 {
		t.Fatalf("high at level 2 = %d bps, want 2.6 Mbps", p.bitrate)
	}
	if p := scalePreset(hi, 3); p.maxW != 1600 || p.bitrate != 2_000_000 {
		t.Fatalf("high at level 3 = %d bps, %d px", p.bitrate, p.maxW)
	}
	if p := scalePreset(presets["ultra"], 3); p.maxW != 1600 {
		t.Fatalf("ultra at level 3 width %d, want 1600", p.maxW)
	}
	if p := scalePreset(hi, 4); p.maxW != 1280 {
		t.Fatalf("high at level 4 width %d, want 1280", p.maxW)
	}
	last := len(levels) - 1
	if p := scalePreset(presets["low"], last); p.bitrate != minBitrate || p.maxW != 960 {
		t.Fatalf("low at the last level = %d bps, %d px", p.bitrate, p.maxW)
	}
	// What is really sent also scales with the frame rate (5 fps at the last level).
	if p := scalePreset(hi, last); p.bitrateFor(levelFPS(30, last)) > 600_000 || p.maxW != 960 {
		t.Fatalf("high at the last level = %d bps, %d px; want a very small stream", p.bitrateFor(levelFPS(30, last)), p.maxW)
	}
	for _, c := range []struct{ chosen, level, want int }{
		{60, 0, 60}, {60, 1, 30}, {30, 1, 30}, {30, 2, 20}, {30, 3, 15}, {30, 4, 10}, {10, 4, 10}, {15, 3, 15}, {5, 4, 5}, {30, 5, 5}, {10, 5, 5},
	} {
		if got := levelFPS(c.chosen, c.level); got != c.want {
			t.Errorf("levelFPS(%d, level %d) = %d, want %d", c.chosen, c.level, got, c.want)
		}
	}
}

func TestPresetBitratesAreModest(t *testing.T) {
	// About RustDesk's levels: ~2-3 Mbps at 1080p, ~8 Mbps at most for native 4K.
	if b := presets["medium"].bitrateFor(30); b < 2_000_000 || b > 3_000_000 {
		t.Fatalf("medium (1080p) = %d bps", b)
	}
	if b := presets["high"].bitrateFor(30); b != 4_000_000 {
		t.Fatalf("high = %d bps", b)
	}
	if b := presets["ultra"].bitrateFor(30); b != 8_000_000 {
		t.Fatalf("ultra = %d bps", b)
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
