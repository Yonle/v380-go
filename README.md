# v380-go

A Go implementation of the V380 **LAN feed capture path**. It performs the original V380 ticket exchange, stream login, media-start exchange, fragment reassembly, AES transforms, audio decoding, and writes a streamable **Matroska (MKV) container to stdout by default**.

The application focuses on capturing and recording the camera's media feed. It does not launch FFmpeg or depend on external media-processing tools.

## Features

- LAN camera authentication and stream login.
- Media fragment reassembly and decryption.
- MJPEG video capture.
- IMA ADPCM audio decoding.
- G.711 A-law decoding, currently implemented but not yet verified against a physical camera.
- Decoded audio is output as signed 16-bit little-endian PCM.
- Matroska muxing with video and audio tracks.
- Automatic reconnection after stream failures.
- LAN device discovery.
- Camera control payload helpers exposed through the Go API.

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
read -rsp 'Camera password: ' V380_PASSWORD
export V380_PASSWORD
echo

./v380 > camera.mkv 2> v380.log
```

The equivalent flags are `--ip`, `--port`, `--device-id`, `--username`, `--password`, and `--fps`.

Prefer `V380_PASSWORD` over `--password` because command-line arguments may be visible in process listings.

The process reconnects and repeats the ticket, login, and stream-start exchange after a stream failure. Logs go to stderr; stdout is reserved for binary Matroska data. Do not mix diagnostic output into stdout.

## Optional FFmpeg processing

The Go client does not invoke FFmpeg. You can use it downstream when you need another container or additional processing.

For example, remux the captured stream into NUT:

```sh
./v380 2>v380.log | ffmpeg -i pipe:0 -map 0 -c copy -f nut camera.nut
```

Or retain Matroska:

```sh
./v380 2>v380.log | ffmpeg -i pipe:0 -map 0 -c copy -f matroska camera.mkv
```

These commands copy the encoded video and audio streams where possible; they do not re-encode them.

## Discovery

```sh
./v380 discover
```

This sends the existing `NVDEVSEARCH^100` UDP broadcast to port 10008 and listens on port 10009.

## Protocol coverage

- **LAN only.** Performs the original V380 ticket exchange and stream authentication.
- Auth request `1167` / response `1168`, including the original 520-byte LAN request layout and 64-byte password field.
- Stream login `301` / response `401`.
- Stream start command `303`, with a delayed `0x2101` fallback request when no media activity is detected during startup.
- Flow-control ACK command `0x138D` every 30 received media fragments.
- Reassembles the 12-byte `0x7F` fragment protocol and strips the 16-byte V380 media-frame header.
- Preserves the source AES behavior: ticket-derived media key, video transforms, aligned audio AES-ECB transform, and the communication-version-21 pre-2K transform.
- Media type `0x09` is treated as JPEG/MJPEG. The receiver locates the JPEG EOI marker and trims trailing fragment padding rather than assuming EOI is the final two bytes.
- IMA ADPCM audio is decoded into signed 16-bit PCM.
- G.711 A-law decoding is implemented, but still requires verification against an actual camera feed.

## Matroska output

The application writes captured video and decoded audio into a Matroska container.

Audio is represented as signed 16-bit little-endian PCM (`pcm_s16le`) after decoding. This avoids storing compressed camera audio under an incompatible Matroska codec identifier.

Timestamps use local monotonic packet-arrival time because the source implementation does not establish the camera timestamp unit. Missing dimensions fall back to 1280x720; missing frame rate falls back to 4 fps.

## Acknowledgements

This project was developed with reference to existing V380 protocol implementations:

- [PyanSofyan/V380Decoder](https://github.com/PyanSofyan/V380Decoder)
- [prsyahmi/v380](https://github.com/prsyahmi/v380)

These projects provided useful references and inspiration for understanding the V380 protocol.

## Verification status

The project includes tests for packet layouts, password and decryption behavior, fragment assembly, audio decoding, Matroska output, and mock TCP camera interactions.

Run the test suite and static checks:

```sh
go test -race ./...
go vet ./...
go build ./cmd/v380
```

G.711 A-law decoding is implemented but has not yet been verified against a physical camera. A real connection to the target camera remains the final compatibility check for the complete capture path.
