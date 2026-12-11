# v380-go

A Go implementation of the V380 **LAN feed capture path**. It handles camera authentication, stream login, media-start exchange, fragment reassembly, AES transforms, audio decoding, and writes a streamable **Matroska (MKV) container to stdout by default**.

The application does not invoke FFmpeg or depend on external media-processing tools.

## Features

- LAN & Cloud camera authentication and stream login.
- Media fragment reassembly and decryption.
- H.264 and H.265/HEVC video capture.
- MJPEG video capture.
- IMA ADPCM and G.711 A-law audio decoding.
- Audio output as signed 16-bit little-endian PCM.
- Matroska muxing with video and audio tracks.
- Automatic reconnection after stream failures.
- LAN device discovery.
- Camera control payload helpers exposed through the Go API.

For HTTP serving and multi-camera fanout, see [`doc/v380-http.md`](doc/v380-http.md).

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

Logs go to stderr; stdout is reserved for binary Matroska data.

## Optional FFmpeg processing

The Go client does not invoke FFmpeg. You can use it downstream for additional processing or remuxing:

```sh
./v380 2>v380.log | ffmpeg -i pipe:0 -map 0 -c copy -f matroska camera.mkv
```

This copies the encoded streams where possible without re-encoding.

## Discovery

```sh
./v380 discover
```

This sends the `NVDEVSEARCH^100` UDP broadcast to port 10008 and listens on port 10009.

## Protocol coverage

- LAN ticket exchange: auth request `1167` / response `1168`.
- Stream login: `301` / `401`.
- Stream start: `303`, with a delayed `0x2101` fallback request when startup media activity is absent.
- Flow-control ACK `0x138D` every 30 received media fragments.
- Reassembles the 12-byte `0x7F` fragment protocol and strips the 16-byte V380 media-frame header.
- Preserves the source AES transforms and ticket-derived media key.
- Video frame types:
  - `0x00` and `0x01`: H.264.
  - `0x28` and `0x29`: H.265/HEVC.
  - `0x09`: JPEG/MJPEG.
- IMA ADPCM and G.711 A-law audio decoding.



## Matroska output

Supported video codecs:

- **H.264** — `V_MPEG4/ISO/AVC`.
- **H.265/HEVC** — `V_MPEGH/ISO/HEVC`.
- **MJPEG** — JPEG video samples.

Audio is stored in its original encoded format. G.711 A-law (PCMA) and IMA ADPCM payloads are passed through unchanged.

Timestamps use the camera's shared millisecond A/V clock. If the camera timestamp is zero, the muxer falls back to its monotonic receive-time timeline. Camera clock regressions are handled by re-anchoring the timestamp origin. The origin is retained across TCP reconnects, preserving timestamp continuity when the camera clock remains continuous.

Video dimensions and frame rate are supplied to the muxer.

## Verification

Run the test suite and static checks:

```sh
go test -race ./...
go vet ./...
go build ./cmd/v380
```

The project includes tests for protocol handling, decryption, fragment assembly, audio decoding, and Matroska output.

G.711 A-law decoding and complete camera compatibility still require verification against a physical camera.

## Acknowledgements

- [PyanSofyan/V380Decoder](https://github.com/PyanSofyan/V380Decoder)
- [prsyahmi/v380](https://github.com/prsyahmi/v380)
