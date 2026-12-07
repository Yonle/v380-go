# v380-go

A Go rewrite of the V380 **LAN capture path**. It performs the original V380 ticket exchange, stream login, media-start exchange, fragment reassembly, AES transforms, and writes a streamable **Matroska (MKV) container to stdout by default**.

The application does not decode, transcode, or launch FFmpeg. FFmpeg is an optional downstream tool for repackaging/remuxing the captured stream.

## Build

```sh
go build -o v380 ./cmd/v380/
```

Go 1.23 or newer is recommended. The application uses only the Go standard library.

## Run

Use environment variables for credentials so the password is not exposed in the process argument list:

```sh
export V380_IP=192.168.100.38
export V380_PORT=8800
export V380_DEVICE_ID=123456789
export V380_USERNAME=admin
read -rsp 'Camera password: ' V380_PASSWORD; export V380_PASSWORD; echo

./v380 > camera.mkv 2> v380.log
```

The equivalent flags are `--ip`, `--port`, `--device-id`, `--username`, `--password`, and `--fps`. Prefer `V380_PASSWORD` over `--password` because command-line arguments may be visible in process listings.

The process reconnects and repeats the ticket/login/start exchange after a stream failure. Logs go to stderr; stdout is reserved for binary Matroska data. Do not mix diagnostic output into stdout.

## Optional FFmpeg repack

The Go client does not invoke FFmpeg. Use it downstream only when you need a different container:

```sh
./v380 2>v380.log | ffmpeg -i pipe:0 -map 0 -c copy -f nut camera.nut
```

Or retain Matroska while remuxing to a file:

```sh
./v380 2>v380.log | ffmpeg -i pipe:0 -map 0 -c copy -f matroska camera.mkv
```

These commands copy the encoded video streams; they do not re-encode them.

## Discovery

```sh
./v380 discover
```

This sends the existing `NVDEVSEARCH^100` UDP broadcast to port 10008 and listens on port 10009.

## Protocol coverage

- **LAN only.** Cloud dispatch/login was left out deliberately and can be added separately.
- Auth request `1167` / response `1168`, including the original 520-byte LAN request layout and 64-byte password field.
- Stream login `301` / response `401`, followed by command `303` and the 16-byte `0x2101` media-start request.
- Flow-control ACK command `0x138D` every 30 received media fragments.
- Reassembles the 12-byte `0x7F` fragment protocol and strips the 16-byte V380 media-frame header.
- Preserves the source AES behavior: ticket-derived media key, the video transform that decrypts four 16-byte blocks in each 80-byte group, the aligned audio AES-ECB transform, and the communication-version-21 pre-2K transform.
- Media type `0x09` is treated as JPEG/MJPEG. The receiver locates the JPEG EOI marker and trims trailing fragment padding instead of assuming EOI is the final two bytes.
- Media types `0x00` and `0x01` are treated as H.264 Annex-B and muxed as Matroska AVC after SPS/PPS are found.
- Alternate media types `0x28` / `0x29` are accepted only when the NAL payload is consistent with AVC. HEVC is detected and rejected rather than mislabeled as H.264.
- Audio type `0x1A` is decrypted but not muxed. The supplied C# source does not identify the audio codec, so this implementation does not invent a Matroska audio CodecID.
- PTZ, light, siren, and image-control payloads are exposed through the Go `Client` API (`SendControl`, `SirenFor`, and `ControlPayload`).

## Matroska startup behavior

Matroska's track table is fixed when the header is written. The muxer therefore probes the opening 750 ms before committing the header:

- If both AVC and JPEG appear during startup, one MKV Segment is written with an AVC video track and an MJPEG video track.
- If only one format appears, the muxer writes a single-track MKV for that format after the probe window expires.
- On clean shutdown, any pending single-format startup data is flushed immediately.
- If the stream changes codec after the MKV header is committed without a corresponding track, the program exits with an explicit error instead of corrupting the file.

Timestamps use local monotonic packet-arrival time because the source code does not establish the camera timestamp unit. Missing dimensions fall back to 1280x720; missing frame rate falls back to 4 fps.

## Not ported from the C# application yet

This deliverable is the LAN capture/protocol rewrite, not complete feature parity with every service in the original source dump. The cloud relay, RTSP server, ONVIF endpoints, HTTP control panel, and browser MJPEG/snapshot server are not included in this first Go cut. The original control payloads and LAN discovery are retained so those features can be built on the Go client later.

## Verification status

The project includes tests for packet layouts, password/decryption behavior, fragment assembly, H.264 and MJPEG Matroska output, a two-video-track Matroska stream, and a mock TCP camera that exercises the LAN handshake and JPEG path. `go test -race ./...`, `go vet ./...`, and `go build ./cmd/v380` are expected to pass.

A real connection to the physical camera has not been tested from the build environment. Authentication packet layout, media start, and AES behavior were ported from the supplied C# source, but the first live-camera run is still the final compatibility check.
