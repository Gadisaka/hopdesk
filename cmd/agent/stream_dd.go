package main

// Graphics-chip capture for Windows (ffmpeg's "ddagrab", Desktop Duplication).
//
// The standard path copies every frame through the processor (about 19 MB at
// 3440x1440) and pipes it into ffmpeg. Here ffmpeg grabs the screen on the
// graphics chip itself, resizes it there when it can, and hands it straight
// to the encoder, so raw pixels barely leave the chip. That is how the Mac
// path already works, and it's the difference between choppy and smooth on
// big screens.
//
// Limits: Desktop Duplication can't see the login screen or admin (UAC)
// prompts, so on those desktops HopDesk uses the standard path, and it goes
// back as soon as the normal desktop returns. Anything that fails to work
// on a given computer is remembered and the standard path is used instead.

import (
	"context"
	"flag"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"time"
)

var captureFlag = flag.String("capture", "auto", "screen capture for H.264 on Windows: auto (graphics chip, falling back) or pipe (always the standard path)")

var dd struct {
	mu       sync.Mutex
	modes    map[string]string // probe key -> working mode ("" = none worked)
	badUntil time.Time         // after a failure at run time, stay on the standard path until then
}

// ddEnabled: only on Windows, and unless turned off with -capture pipe.
func ddEnabled() bool {
	return runtime.GOOS == "windows" && *captureFlag != "pipe"
}

// ddCanTry is true if graphics-chip capture works here (or hasn't been
// tried yet) and hasn't just failed.
func ddCanTry() bool {
	if !ddEnabled() {
		return false
	}
	dd.mu.Lock()
	defer dd.mu.Unlock()
	if time.Now().Before(dd.badUntil) {
		return false
	}
	if len(dd.modes) == 0 {
		return true
	}
	for _, m := range dd.modes {
		if m != "" {
			return true
		}
	}
	return false
}

func ddMarkBad(why string) {
	dd.mu.Lock()
	dd.badUntil = time.Now().Add(5 * time.Minute)
	dd.mu.Unlock()
	log.Printf("video: graphics-chip capture stopped (%s); using the standard capture for a while", why)
}

// ddModesFor lists the ways to move frames to this encoder, fastest first.
//
//	gpu:      resize on the graphics chip, encoder takes the chip's frames
//	download: copy the frame to memory, resize there, then encode
func ddModesFor(codec string) []string {
	switch codec {
	case "h264_nvenc", "h264_amf", "h264_qsv":
		return []string{"gpu", "download"}
	}
	return []string{"download"}
}

// ddFilter is the ffmpeg filter chain after the screen grab.
func ddFilter(mode, codec string, w, h int) (vf string, pixFmtFlag bool) {
	switch mode {
	case "gpu":
		f := fmt.Sprintf("scale_d3d11=%d:%d:format=nv12", w, h)
		if codec == "h264_qsv" {
			f += ",hwmap=derive_device=qsv,format=qsv"
		}
		return f, false
	}
	return fmt.Sprintf("hwdownload,format=bgra,scale=%d:%d:flags=bilinear", w, h), true
}

// ddArgs builds the ffmpeg command that captures output idx on the graphics
// chip. sink is where the encoded video goes (RTP, or null for a test).
func ddArgs(idx int, mode string, w, h, fps int, pr preset, high bool, sink []string) []string {
	vf, pix := ddFilter(mode, encName, w, h)
	a := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:draw_mouse=0", idx, fps),
		"-vf", vf,
	}
	return append(a, encodeTail(fps, pr, high, pix, sink)...)
}

// ddPickMode finds (and remembers) a graphics-chip capture mode that works
// for this screen and encoder, or "" if none does.
func ddPickMode(idx, w, h, fps int, pr preset, high bool) string {
	// Remember the result by whether the picture is resized, not by its exact
	// size: the adaptive quality changes the size, and re-testing each one
	// would freeze the picture for a second every time.
	scaled := w != displayBounds(idx).Dx()&^1
	key := fmt.Sprintf("%s|%d|%v|%v", encName, idx, scaled, high)
	dd.mu.Lock()
	if dd.modes == nil {
		dd.modes = map[string]string{}
	}
	m, ok := dd.modes[key]
	dd.mu.Unlock()
	if ok {
		return m
	}
	m = ""
	for _, mode := range ddModesFor(encName) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		args := ddArgs(idx, mode, w, h, fps, pr, high, []string{"-frames:v", "20", "-f", "null", "-"})
		out, err := ffmpegCmd(ctx, args...).CombinedOutput()
		cancel()
		if err == nil {
			m = mode
			break
		}
		msg := strings.TrimSpace(string(out))
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if len(msg) > 160 {
			msg = msg[:160]
		}
		log.Printf("video: graphics-chip capture (%s) isn't usable here: %s", mode, msg)
	}
	dd.mu.Lock()
	dd.modes[key] = m
	dd.mu.Unlock()
	if m != "" {
		log.Printf("video: graphics-chip capture works (%s)", m)
	}
	return m
}
