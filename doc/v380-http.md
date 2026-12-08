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
```

### Server settings

| Field | Description |
|---|---|
| `listen` | Address and port on which the HTTP server listens. |

For example, `0.0.0.0:8080` listens on port `8080` on all available network interfaces.

To restrict access to the local machine, use `127.0.0.1:8080` instead.

### Camera settings

Each entry under `cameras` represents one V380 camera.

The entry name is its **alias**, which is also used to construct its HTTP endpoint.

| Field | Description |
|---|---|
| `ip` | Camera's IP address or hostname. |
| `port` | Camera's V380 communication port. |
| `device_id` | Camera's numeric device ID. |
| `username` | Camera account username. |
| `password` | Camera account password. |

The `device_id` must be a valid non-zero 32-bit unsigned integer. Replace the placeholder in the example with the actual numeric device ID.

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

  front-door:
    ip: "192.168.1.103"
    port: 8800
    device_id: 11223344
    username: "admin"
    password: "password"
```

There is no need to configure a separate HTTP port for each camera. The server uses the alias to distinguish their streaming endpoints.

## HTTP endpoints

Each camera alias is exposed as an HTTP GET endpoint.

Given the example configuration:

| Endpoint | Description |
|---|---|
| `GET /living-room` | Living room camera stream. |
| `GET /garage` | Garage camera stream. |
| `GET /` | Available camera aliases. |
| `GET /healthz` | Server health information. |

For example, to access the living room camera:

```bash
curl http://127.0.0.1:8080/living-room -o living-room.mkv
```

The response contains a live Matroska stream. Since it is a continuous stream, the download remains active until the connection is closed or the stream ends.

You can also open the endpoint with a media player that supports Matroska over HTTP.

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

`v380-http` exposes camera streams over HTTP. Anyone who can reach the server may be able to access its configured camera endpoints.

The HTTP streaming endpoints should therefore be treated as trusted-network services.

- Avoid exposing the server directly to the public internet.
- Restrict access through firewall rules or a trusted reverse proxy.
- Protect the YAML configuration file because it contains camera credentials.
- Use a private network or VPN when accessing streams remotely.

The HTTP server's access control is separate from the authentication performed when connecting to each V380 camera.