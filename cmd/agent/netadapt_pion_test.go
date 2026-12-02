package main

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// TestRTTThroughPion connects two real peer connections over loopback and
// checks that the agent side gets round-trip times from the receiver's
// reports, the same way it does from a browser.
func TestRTTThroughPion(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a few seconds")
	}
	agent, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()

	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.CreateDataChannel("input", nil); err != nil {
		t.Fatal(err)
	}
	viewer.OnTrack(func(tr *webrtc.TrackRemote, rcv *webrtc.RTPReceiver) {
		go func() { // pion records sender reports only when the receiver's RTCP is read (a browser does this itself)
			for {
				if _, _, err := rcv.ReadRTCP(); err != nil {
					return
				}
			}
		}()
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
		}
	})

	track, _ := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "hopdesk")

	offer, _ := viewer.CreateOffer(nil)
	gv := webrtc.GatheringCompletePromise(viewer)
	_ = viewer.SetLocalDescription(offer)
	<-gv
	if err := agent.SetRemoteDescription(*viewer.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	sender, err := agent.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	m := newNetMon()
	m.videoSS = uint32(sender.GetParameters().Encodings[0].SSRC)
	go func() {
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			m.onRTCP(pkts)
		}
	}()
	answer, _ := agent.CreateAnswer(nil)
	ga := webrtc.GatheringCompletePromise(agent)
	_ = agent.SetLocalDescription(answer)
	<-ga
	if err := viewer.SetRemoteDescription(*agent.LocalDescription()); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(8 * time.Second)
	seq := uint16(0)
	for time.Now().Before(deadline) {
		seq++
		_ = track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(seq) * 3000, Marker: true},
			Payload: []byte{0x65, 1, 2, 3}})
		time.Sleep(30 * time.Millisecond)
		if s := m.signal(time.Now()); s.rtt > 0 {
			if connPath(agent) != "direct" {
				t.Errorf("path = %q, want direct", connPath(agent))
			}
			if s.rtt > 200*time.Millisecond {
				t.Fatalf("loopback rtt = %v", s.rtt)
			}
			t.Logf("rtt %v after %v", s.rtt, 8*time.Second-time.Until(deadline))
			return
		}
	}
	t.Fatal("no round-trip time from receiver reports")
}
