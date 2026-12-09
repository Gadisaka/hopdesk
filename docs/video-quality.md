# Video quality

The viewer starts at **High quality, 30 fps**. You can change both while connected, and the app's settings page sets the starting values.

| Quality | Resolution | H.264 bitrate at 30 fps |
|---|---|---|
| Low | up to 1280 px wide | 1 Mbps |
| Medium | up to 1920 px wide | 2.5 Mbps |
| High (default) | up to 2560 px wide | 4 Mbps |
| Ultra | native resolution (up to 4K) | 8 Mbps |

At 60 fps the bitrate goes up by half. These are modest on purpose, in line with other remote desktop tools (RustDesk sends about 2 Mbps at 1080p): desktop pictures compress well, and sending more than the connection carries only builds a queue, which shows up as lag.

- **Profile:** on Chrome, Edge and Safari, HopDesk uses H.264 **High profile**, which is sharper at the same bitrate. Firefox gets Baseline.
- **Scaling:** screens are downscaled with a bilinear filter, which keeps small text readable.
- **Adapts to the connection:** the quality you pick is the most HopDesk will send. It watches the round trip time the browser reports, and when video starts to pile up (a slow link, or the relay) it steps down: first the **frame rate** (30, 20, 15, 10, down to 5 fps, so each frame stays sharp), then the bitrate, and only at the lowest steps the picture size. When the connection stays clear it steps back up. Steady packet loss on its own doesn't make it back off: on a lossy mobile link, sending less doesn't cure the loss, it only blurs the picture. Each step restarts the encoder, which freezes the picture for a moment, so steps wait for trouble that lasts a few seconds, and a link that is already far behind drops two steps at once.
- **Connection readout:** while connected, the viewer's header shows **Direct** or **Relayed**, the round trip time and the video bitrate. It turns amber while the picture is lowered. **Relayed** is noticeably slower; see [Connecting across countries](connecting.md) for ways to get a direct connection.
- **JPEG mode** (no ffmpeg): frames are only sent as fast as the connection allows, so a slow link lowers the frame rate rather than adding lag.

## For the best picture

- **Install ffmpeg on the controlled computer.** The Mac app uses Homebrew's (`brew install ffmpeg`), and the Windows installer includes one. Without it, HopDesk falls back to JPEG frames.
- **Use a fast connection.** Ultra at 60 fps needs about 25 Mbps of upload on the controlled computer.
- **Prefer direct connections.** Sessions relayed through Tailscale Funnel are subject to Tailscale's bandwidth limits. See [Connecting across countries](connecting.md).
