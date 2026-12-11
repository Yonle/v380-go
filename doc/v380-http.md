# v380-http

`v380-http` is an HTTP streaming server for V380 cameras. It allows multiple cameras to be accessed through a single HTTP server, with each camera exposed through its own Matroska streaming endpoint.

Instead of opening a new connection to a camera for every HTTP request, `v380-http` maintains one upstream V380 client per configured camera and broadcasts its Matroska output to connected HTTP clients.

## Configuration

`v380-http` uses a YAML configuration file.

By default, the configuration is organized into two main sections:

- `server`: HTTP server settings.
- `cameras`: Camera definitions, indexed by their aliases.

### Example configuration

```yaml
server:
  listen: "0.0.0.0:8080"

cameras:
  living-room:
    ip: "192.168.1.101"
    port: 8800
    device_id: "..."
    username: "admin"
    password: "..."

  garage:
    ip: "192.168.1.102"
    port: 8800
    device_id: "..."
    username: "admin"
    password: "..."

  garden:
    source: "cloud"
    port: 8800
    device_id: "..."
    username: "admin"
    password: "..."
```

### Server settings

| Field | Description |
|---|---|
| `listen` | Address and port on which the HTTP server listens. |

For example, `0.0.0.0:8080` listens on port `8080` on all available network interfaces.

To restrict access to the local machine, use `127.0.0.1:8080` instead.

### Camera settings

Each entry under `cameras` represents one V380 camera.

The entry name is its **alias**, which is also used to construct its HTTP endpoints.

| Field | Description |
|---|---|
| `ip` | Camera's IP address or hostname. |
| `port` | Camera's V380 communication port. |
| `device_id` | Camera's numeric device ID. |
| `username` | Camera account username. |
| `password` | Camera account password. |
| `source` | Source to connect the camera from (`lan` & `cloud` is accepted. `lan` is default) |

The `device_id` must be a valid non-zero 32-bit unsigned integer. Both decimal and `0x`-prefixed hexadecimal values are accepted.

Each camera must have its own valid connection details.

### Adding another camera

Simply add another entry under `cameras`:

```yaml
cameras:
  living-room:
    ip: "192.168.1.101"
    port: 8800
    device_id: 12345678
    username: "admin"
    password: "password"

  garage:
    ip: "192.168.1.102"
    port: 8800
    device_id: 87654321
    username: "admin"
    password: "password"

  garden:
    source: "cloud"
    port: 8800
    device_id: 22334455
    username: "admin"
    password: "password"

  front-door:
    ip: "192.168.1.103"
    port: 8800
    device_id: 11223344
    username: "admin"
    password: "password"
```

There is no need to configure a separate HTTP port for each camera. The server uses the alias to distinguish their endpoints.

## HTTP endpoints

Each camera alias exposes a streaming endpoint and a control endpoint.

Given the example configuration:

| Endpoint | Method | Description |
|---|---|---|
| `/living-room` | GET | Living room camera stream. |
| `/living-room/control` | POST | Control the living room camera. |
| `/garage` | GET | Garage camera stream. |
| `/garage/control` | POST | Control the garage camera. |
| `/` | GET | Available camera aliases. |
| `/healthz` | GET | Server health information. |

### Camera streaming

For example, to access the living room camera:

```bash
curl http://127.0.0.1:8080/living-room -o living-room.mkv
```

The response contains a live Matroska stream. Since it is a continuous stream, the download remains active until the connection is closed or the stream ends.

You can also open the endpoint with a media player that supports Matroska over HTTP.

### Camera controls

The control endpoint accepts JSON POST requests.

The request format is:

```json
{
  "command": "ptz-up"
}
```

The `command` field accepts the following values:

| Command | Description |
|---|---|
| `ptz-up` | Move the camera upward. |
| `ptz-down` | Move the camera downward. |
| `ptz-left` | Move the camera left. |
| `ptz-right` | Move the camera right. |
| `ptz-stop` | Stop camera movement. |
| `light-on` | Turn on the camera light. |
| `light-off` | Turn off the camera light. |
| `siren-on` | Activate the siren. |
| `siren-off` | Deactivate the siren. |
| `image-color` | Switch to color imaging. |
| `image-bw` | Switch to black-and-white imaging. |
| `image-auto` | Enable automatic image mode. |
| `image-flip` | Flip the image. |

#### Examples

Turn on the camera light:

```bash
curl -X POST http://127.0.0.1:8080/living-room/control \
  -H 'Content-Type: application/json' \
  -d '{"command":"light-on"}'
```

Move the camera to the right:

```bash
curl -X POST http://127.0.0.1:8080/living-room/control \
  -H 'Content-Type: application/json' \
  -d '{"command":"ptz-right"}'
```

Stop camera movement:

```bash
curl -X POST http://127.0.0.1:8080/living-room/control \
  -H 'Content-Type: application/json' \
  -d '{"command":"ptz-stop"}'
```

Activate the siren:

```bash
curl -X POST http://127.0.0.1:8080/living-room/control \
  -H 'Content-Type: application/json' \
  -d '{"command":"siren-on"}'
```

#### PTZ movement behavior

Directional PTZ commands automatically stop after 800 milliseconds without another directional command.

For applications implementing press-and-hold controls, periodically resend the directional command while the button is held. Send `ptz-stop` when the button is released.

For example, a web interface can resend `ptz-right` every 250 milliseconds while the right arrow is held.

Sending another control command also stops any ongoing PTZ movement before executing that command.

#### Siren behavior

While the siren is active, the server periodically resends `siren-on` every 500 milliseconds to accommodate camera firmware that requires repeated activation commands.

Send `siren-off` to stop the refresh and deactivate the siren.

Control state is shared between all HTTP clients connected to the same camera. It is not maintained independently per client.

## Running

Start the server with the configuration file:

```bash
go run ./cmd/v380-http -config v380-http.yaml
```

Alternatively, build the executable:

```bash
go build -o v380-http ./cmd/v380-http
```

Then run it:

```bash
./v380-http -config v380-http.yaml
```

## Network and security considerations

`v380-http` exposes camera streams and control operations over HTTP. Anyone who can reach the server may be able to access its configured camera streams and issue camera commands.

The HTTP endpoints should therefore be treated as trusted-network services.

- Avoid exposing the server directly to the public internet.
- Restrict access through firewall rules or a trusted reverse proxy.
- Protect the YAML configuration file because it contains camera credentials.
- Use a private network or VPN when accessing streams remotely.
- Restrict access to control endpoints, particularly those that operate the camera's PTZ motors, light, and siren.

The HTTP server's access control is separate from the authentication performed when connecting to each V380 camera.

**Note:** The HTTP control endpoint does not implement its own authentication. Network-level restrictions or authentication through a reverse proxy are recommended.