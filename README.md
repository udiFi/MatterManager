# router-matter

A bridge between the router and the **Matter** ecosystem: the daemon collects
OpenWrt or Keenetic state, exposes it in a web panel, runs actions triggered by
buttons/filters and — optionally — publishes sensors and switches as standard
Matter devices.

The whole core is a single static Go binary (6.4 MB for ARM, 7.3 MB for MIPS,
with no external dependencies). Matter is moved into an optional Node.js sidecar
built on [matter.js](https://github.com/matter-js/matter.js): this keeps the
solution lightweight where Matter is not needed and genuinely compatible where
it is.

On top of the bridge runs a **Matter Hub management platform** made of 14
subsystems: Matter Core/Bridge/Controller, Device Manager, HTTP Engine, Sensor
Engine, Relay Engine, Automation Engine, Network Manager, Security Manager,
Diagnostics, Backup Manager, Plugin System, REST API and WebSocket. Rooms,
metadata, templates, automations, relay groups, plugins and API keys are stored
separately in `data/platform.json`, so the `config/config.json` format and
`PUT /api/config` remain backward compatible. The full API, roles and formats
are documented in [docs/API.md](docs/API.md); the plan and results are in
[docs/PLATFORM_PLAN.md](docs/PLATFORM_PLAN.md).

```
┌─────────────┐   RCI / ubus / proc    ┌─────────────────────────────┐
│  OpenWrt    │◀──────────────────────▶│  router-matter (Go)         │
│  Keenetic   │                        │  collector → state topics   │
└─────────────┘                        │  filters → actions          │
                                       │  web panel :8787            │
                                       │  REST / SSE / WebSocket     │
                                       │  platform data/platform.*   │
                                       └──────────┬──────────────────┘
                                                  │ loopback + Bearer token
                                       ┌──────────▼──────────────────┐
                                       │  matter-sidecar (Node.js)   │
                                       │  bridge + controller :5540  │
                                       │  control :8790, QR/code     │
                                       └─────────────────────────────┘
```

## Features

- **Data collection** without external dependencies: Keenetic RCI
  (`http://localhost:79`), OpenWrt `ubus`/`iwinfo`/sysfs, and generic `/proc`
  for any Linux.
- **External devices**: HTTP polling and JSON or text parsing (`\n`, `\t`,
  space, custom delimiter); one response can provide multiple sensors and relay
  state, HTTP control of relays/outlets, and Matter publishing.
- **Unified topic store** (`router.wan.up`, `router.system.temperature_c`,
  `router.clients.count`, `router.wifi.guest_enabled`, …) with history for
  charts.
- **Filters**: topic conditions, hold time (`forMs`), cooldown (`cooldownMs`),
  and step sequences.
- **Actions**: shell, HTTP request, `ubus call`, Keenetic RCI, sequence.
- **Buttons** in the panel and as momentary Matter devices.
- **Web panel** on a separate port: dark theme, live updates over SSE, charts,
  JSON editor, password change, Matter pairing QR and manual code on the main
  page.
- **Matter bridge**: temperature/humidity/pressure/illuminance sensors, contact
  sensor, outlet/switch, buttons; **Matter Controller** — discovery, commission
  and decommission of nodes via `ServerNode.peers` (IP/mDNS, PASE/CASE).
- **Management platform**: overview of 14 subsystems, rooms and device
  metadata, templates, sensor calibration and history with aggregates, relays
  and relay groups, automations (state and schedule), HTTP Engine with queues,
  network information, diagnostics and self-test, backups with SHA-256 and
  restore, and external plugins.
- **Platform security**: `viewer` / `operator` / `admin` roles, `rmk_...` API
  keys (only SHA-256 is stored), security event log.
- **API**: REST `/api/platform/*`, WebSocket `/api/ws`, SSE `/api/events`;
  token login mode with `X-Auth-Token` and `?token=`.
- **Cross-platform**: MIPS, ARM, ARM64, x86 — static builds for OpenWrt (musl)
  and Entware.

## Quick start

You need Go 1.22+ (to build) and Node.js 20+ (only if you enable Matter).

```sh
git clone <repo> router-matter && cd router-matter
go build -trimpath -o router-matter ./cmd/router-matter
./router-matter run
```

Or run a ready-made binary:

- **Windows** — double-click `start-server.cmd` (the `router-matter.exe` binary
  must be next to it; if it is missing and Go is installed, the script builds it
  automatically);
- **Linux / OpenWrt / Keenetic** — `chmod +x start-server.sh && ./start-server.sh`
  (place `router-matter` or `router-matter-linux-*` from `dist/` next to it).

Both scripts run the daemon in the current window and accept an optional config
path: `start-server.cmd D:\router\config.json` or
`./start-server.sh /etc/router-matter/config.json`.

The first launch creates `config/config.json` (mode 0600). Open the panel at
**http://localhost:8787** — on the first visit it asks you to create an
administrator password (the default username is `admin`, which can be changed;
the password must be at least 8 characters). Later the password can be changed
in "Settings → Change password"; if you remove `web.auth.passwordHash` from the
config and restart the service, the panel will ask you to create a password
again.

The theme is switched in "Settings → Appearance": Dark, Light and the
intermediate Dim theme. The choice is remembered in the browser; a quick
moon/sun toggle is available at the bottom of the sidebar.

Three login modes are supported (`web.auth.mode`): `password` (administrator
password and an HttpOnly `rm_session` cookie), `token` (master token
`web.auth.token`; the panel stores it in `sessionStorage["rm-auth-token"]` and
sends it in `X-Auth-Token`, and in `?token=` for SSE/WebSocket) and `none` (no
login for a trusted local network). In `token` mode the login screen asks for
the master token; in `none` mode the token is not stored. See
[docs/API.md](docs/API.md) for details.

Matter is enabled separately:

```sh
cd matter-sidecar && npm install --omit=dev
```

Node.js 20 or newer is required. The `node_modules` directory is not included
in `dist/` — dependencies are installed once on the router (on Entware:
`opkg install node npm`). In the config use `matter.enabled: true` and
`matter.mode: "sidecar"`. The `sidecarDir` and `storagePath` paths are relative
to the `config.json` directory, so with the standard layout
(`config/config.json` + `matter-sidecar/` next to it) nothing needs to be
changed. The daemon works without Node.js; `matter.enabled: false` simply
disables the bridge.

If the sidecar previously crashed with `exit status 1`, check that the
dependencies are installed: when they are missing, the daemon now reports one
clear error (`dependencies are not installed ... npm install --omit=dev`)
instead of restarting endlessly. After installing, click "Restart bridge" on
the Matter tab.

## Installing on OpenWrt

1. Copy the matching binary from `dist/` (or build it with `make cross`):

   | Platform | File |
   | --- | --- |
   | MIPS32 LE without FPU (most Keenetic, many TP-Link) | `router-matter-linux-mipsle-softfloat` |
   | MIPS32 BE | `router-matter-linux-mips-softfloat` |
   | ARMv7 (most modern routers) | `router-matter-linux-armv7` |
   | ARMv6 / ARMv5 | `router-matter-linux-armv6` / `-armv5` |
   | ARM64 | `router-matter-linux-arm64` |
   | x86_64 / i386 | `router-matter-linux-amd64` / `-386` |

   ```sh
   scp dist/router-matter-linux-armv7 root@192.168.1.1:/usr/sbin/router-matter
   ssh root@192.168.1.1 chmod +x /usr/sbin/router-matter
   ```

2. Init script:

   ```sh
   scp deploy/openwrt/router-matter.init root@192.168.1.1:/etc/init.d/router-matter
   ssh root@192.168.1.1 'chmod +x /etc/init.d/router-matter && /etc/init.d/router-matter enable && /etc/init.d/router-matter start'
   ```

3. Done: `http://192.168.1.1:8787`, config at `/etc/router-matter/config.json`.
   On the first visit the panel asks you to create an administrator password.

For Matter, additionally copy `matter-sidecar/` (without `node_modules`) to
`/etc/router-matter/matter-sidecar`, install Node.js and run
`npm install --omit=dev` there. It is best to use absolute paths in the config:

```json
"matter": { "sidecarDir": "/etc/router-matter/matter-sidecar", "storagePath": "/etc/router-matter/data" }
```

Node.js on a router with 128 MB of RAM is a trade-off: the sidecar usually
takes 80–150 MB. If memory is tight, leave Matter disabled or run the sidecar on
another computer in the same network, pointing `RM_API` at the router address.

Ports: `8787/tcp` — panel, `5540/tcp+udp` — Matter, `5353/udp` — mDNS. Pairing
requires IPv6 on the LAN interface (link-local addresses) and one L2 network
shared with the phone/hub.

## Installing on Keenetic (Entware)

```sh
opkg install node 2>/dev/null   # only if Matter is needed
scp dist/router-matter-linux-mipsle-softfloat root@192.168.1.1:/opt/sbin/router-matter
scp deploy/entware/S99router-matter root@192.168.1.1:/opt/etc/init.d/
ssh root@192.168.1.1 'chmod +x /opt/sbin/router-matter /opt/etc/init.d/S99router-matter && /opt/etc/init.d/S99router-matter start'
```

Config: `/opt/etc/router-matter/config.json`, log:
`/opt/var/log/router-matter.log`, panel: `http://192.168.1.1:8787`.
The RCI credentials (`router.keenetic.username/password`) are the same account
used for the Keenetic web interface; without them only local sysfs/proc data is
available.

For Matter, copy the sidecar to `/opt/etc/router-matter/matter-sidecar` and
install the dependencies:
`cd /opt/etc/router-matter/matter-sidecar && npm install --omit=dev`.

## systemd (regular Linux)

```sh
sudo mkdir -p /opt/router-matter
sudo cp -r router-matter matter-sidecar /opt/router-matter/
sudo cp deploy/systemd/router-matter.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now router-matter
```

## Configuration

The file is JSON. The panel stores the same document; secrets (`passwordHash`,
`token`, passwords) are masked as `***` in the API and are not overwritten when
saving.

### Top level

| Key | Values | Purpose |
| --- | --- | --- |
| `logLevel` | `debug` `info` `warn` `error` | log level |
| `router.platform` | `auto` `openwrt` `keenetic` `generic` | collection method |
| `router.pollIntervalSec` | number | polling interval |
| `router.fetchClients` | bool | collect the client list |
| `router.keenetic.url/username/password/timeoutSec` | | RCI |
| `router.openwrt.ubus/iwinfo/thermalZone` | | OpenWrt sources |
| `web.host/port` | | panel address |
| `web.auth.mode` | `password` `token` `none` | login |
| `web.actionsEnabled` | bool | allow actions from the panel |
| `web.allowRemoteConfig` | bool | allow config changes from non-loopback |
| `history.enabled` | bool (default `true`) | persist state values and numeric history to `data/history.jsonl` |
| `history.maxSamples` | number (default 240, 0 = default) | samples kept per topic in memory and on disk |
| `history.retainDays` | number (default 7, 0 = unlimited) | drop samples older than this many days |
| `history.maxLogBytes` | number (default 2 MiB) | JSONL log size that triggers compaction |
| `matter.enabled/mode` | `sidecar` | enable the bridge |
| `matter.passcode/discriminator` | 1…99999998 / 0…4095 | pairing |
| `matter.port/controlPort` | 5540 / 8790 | Matter / local control |

### Sensors → Matter

```json
{
  "id": "cpu_temp",
  "type": "temperature",
  "name": "CPU temperature",
  "topic": "router.system.temperature_c",
  "unit": "celsius",
  "min": -40, "max": 125,
  "scale": 1, "invert": false,
  "fractionDigits": 1,
  "write": { "action": "guest_wifi", "params": { "value": "{{value|bool10}}" } }
}
```

Types: `temperature`, `humidity`, `pressure`, `illuminance`, `contact`,
`switch`, `outlet`, `number`. Numeric sensors (`number`) are published to Matter
by their `unit`: temperature (`°C`/`°F`/`K`), humidity (`%`), pressure
(`hPa`, `kPa`, `Pa`, `bar`, `psi`, `mmHg`, `inHg`, `atm`, `torr`), illuminance
(`lux`/`lx`), power (`W`/`kW`/`mW`/`MW`), voltage (`V`/`mV`/`kV`), current
(`A`/`mA`/`kA`), frequency (`Hz`/`kHz`/`MHz`), energy (`Wh`/`kWh`/`mWh`/`MWh`)
and flow (`m3/h`, `l/h`, `l/min`, `l/s`, `m3/s`, `m3/min`, `gpm`, `gph`).
`mW`/`MW` and `mWh`/`MWh` are case-sensitive (`m` is milli, `M` is mega;
lowercase `mw`/`mwh` is treated as milli). A numeric sensor without a unit or
with an unsupported unit is skipped and listed in the sidecar `skipped` status
with the reason. `min`/`max` of a numeric sensor are interpreted in its `unit`.
`write` turns a Matter write/command into an action
(`{"action": "guest_wifi"}`) or into a command for an external device relay
(`{"device": "shelly", "control": "relay0"}`); for `switch`/`outlet` it means
on and off.

### Buttons

```json
{
  "id": "reboot",
  "name": "Reboot router",
  "action": "reboot",
  "icon": "reboot",
  "color": "danger",
  "confirm": true,
  "exposeToMatter": true
}
```

`exposeToMatter` publishes the button as a momentary OnOff device: pressing it
in Matter runs the action, and after 800 ms the state returns to "off".

### Filters

```json
{
  "id": "wan_down",
  "name": "WAN is down",
  "enabled": true,
  "when": { "topic": "router.wan.up", "op": "eq", "value": false },
  "forMs": 15000,
  "cooldownMs": 120000,
  "do": [
    { "action": "notify_webhook", "params": { "text": "WAN down" } },
    { "set": { "topic": "router.custom.alert", "value": true } }
  ]
}
```

Operators: `eq`, `ne`, `gt`, `gte`, `lt`, `lte`, `contains`, `regex`, `exists`,
`changed`. A condition can be an `all` / `any` tree. An `http` step sends a
request directly, `set` writes to the store, and `action` invokes an action from
`actions`.

### Actions

```json
{
  "reboot":   { "type": "shell", "command": "reboot", "timeoutMs": 5000 },
  "guest":    { "type": "shell", "command": ["uci", "set", "wireless.guest.disabled={{value|bool10}}"] },
  "notify":   { "type": "http", "method": "POST", "url": "http://127.0.0.1:8080/hook",
                "body": { "topic": "{{topic}}", "value": "{{value|json}}" } },
  "wifi_off": { "type": "ubus", "method": "call", "args": { "path": "network.interface", "method": "down" } },
  "rci":      { "type": "rci", "path": "/rci/show/version" },
  "both":     { "type": "sequence", "steps": [ { "action": "wifi_off" }, { "set": { "topic": "router.custom.done", "value": true } } ] }
}
```

`command` is a string (run through `sh -c`) or an argv array. `timeoutMs`, `env`,
`enabled`, and `cliOnly` (not available from the web panel) are supported.
Strings support templates: `{{value}}`, `{{prev}}`, `{{topic}}`, `{{params.x}}`,
`{{router.system.temperature_c}}`, `{{now}}`, `{{iso}}` and the filters `json`,
`bool01`, `bool10`, `not`, `upper`, `lower`, `urlencode`, `shellquote`,
`default:text`, `round:N`, `scale:N`, `int`.

## External devices (HTTP)

`router-matter` is not only a router bridge but also a small hub: you can add
your own devices that are polled over HTTP, turn responses into sensors, and
control relays/outlets. Each sensor is written to the topic
`router.ext.<device>.<sensor>`, and relay state goes to
`router.ext.<device>.<control>` (or a custom `topic`); all of this can be
published to Matter through `endpoints`.

```json
"devices": [
  {
    "id": "garage",
    "name": "Garage sensor",
    "url": "http://192.168.1.50/api/status",
    "method": "GET",
    "intervalSec": 30,
    "timeoutSec": 5,
    "headers": { "Authorization": "Bearer <token>" },
    "sensors": [
      { "id": "temp", "name": "Temperature", "type": "temperature", "unit": "°C",
        "format": "json", "path": "data.sensors[0].value", "fractionDigits": 1 },
      { "id": "hum", "name": "Humidity", "type": "humidity", "unit": "%",
        "format": "json", "path": "data.humidity" }
    ]
  },
  {
    "id": "meter",
    "name": "Meter (text response)",
    "url": "http://192.168.1.60/status",
    "intervalSec": 60,
    "sensors": [
      { "id": "power", "name": "Power", "type": "number", "unit": "kW",
        "format": "text", "line": 3, "delimiter": "tab", "index": 1 }
    ]
  },
  {
    "id": "shelly",
    "name": "Garage relay (Shelly)",
    "url": "http://192.168.1.70/status",
    "intervalSec": 15,
    "sensors": [
      { "id": "temp", "name": "Temperature", "type": "temperature", "unit": "°C",
        "format": "json", "path": "ext_temperature.0.tC" }
    ],
    "controls": [
      {
        "id": "relay0",
        "name": "Garage light",
        "type": "switch",
        "read": { "format": "json", "path": "relays.0.ison" },
        "on":  { "url": "/relay/0?turn=on" },
        "off": { "url": "/relay/0?turn=off" }
      }
    ]
  }
]
```

Main fields:

| Field | Purpose |
| --- | --- |
| `id`, `name` | identifier (`[a-zA-Z0-9._-]`) and label |
| `url`, `method` | address and `GET`/`POST` |
| `headers`, `body` | POST headers and body |
| `intervalSec` | polling interval, minimum 5 s (default 60) |
| `timeoutSec` | request timeout, 1…120 s (default 5) |
| `enabled` | `false` disables polling |
| `sensors[]` | one response can provide several sensors |
| `controls[]` | relays and outlets: state reading and HTTP on/off commands |

Sensor (`sensors[]`):

- `format: "json"` — `path` such as `temperature`, `data.items[0].value` or
  `$.data.value`. Numbers and numeric strings are converted to numbers;
  `true/false` become bool.
- `format: "text"` — `line` (1-based), `delimiter` (`tab`, `space`, `comma`,
  `semicolon`, `pipe`, `newline`, `whole` or a custom character) and `index`
  (0-based field). You can specify only `regex` — the first group is used.
- `scale`/`offset` — `value * scale + offset`, `min`/`max` — bounds,
  `fractionDigits` — rounding.
- `type` — one of the Matter types (`temperature`, `humidity`, `pressure`,
  `illuminance`, `contact`, `switch`, `outlet`, `number`).
- `topic` — override the default topic.

The response is limited to 1 MiB. A device can be a sensor-only device, a
relay-only device, or both; at least one sensor or relay is required.

Relay and outlet (`controls[]`):

- `id`, `name`, `type` — identifier, label and Matter type: `switch` or
  `outlet`.
- `topic` — override the state topic (default
  `router.ext.<device>.<control>`).
- `read` — optional description of how to read the current state from the same
  response as the sensors (`format`, `path`, or
  `line`/`delimiter`/`index`/`regex`). Values `ON`/`OFF`, `true`/`false`,
  `1`/`0` are converted to bool.
- `on`, `off` — required HTTP on/off commands:
  - `url` — a full `http(s)://…` URL or a path relative to the polling URL
    (`/relay/0?turn=on`);
  - `method` — `GET` (default) or `POST`;
  - `body` — request body for `POST`;
  - `headers` — extra headers that override the device's common `headers`.
- Templates work in `url`, `body` and header values: `{{value}}`
  (`true`/`false`), `{{value|bool10}}` (`1`/`0`) and `{{value|onoff}}`
  (`on`/`off`). For example, for Shelly: `"url": "/relay/0?turn={{value|onoff}}"`;
  for Tasmota: `"url": "/cm?cmnd=Power%20{{value|onoff}}"` and
  `"read": { "path": "POWER" }`.

Relay state is refreshed on every poll, and a successful command from the panel
or Matter immediately writes the new value to the topic (the next poll confirms
it through `read`). Request, parsing and command errors are visible in the
device card and in the logs (`devices`).

In the panel, the **Devices** tab lets you add a device, any number of sensors
and relays/outlets, check status and values, switch a relay with a button, and
the "Publish to Matter" checkbox automatically creates `endpoints` for the
sensor or relay topic (for relays — with
`write: { "device": "…", "control": "…" }`; clearing the checkbox removes the
endpoint). The form is split into sections (general, HTTP request, interval,
headers/body, sensors, relays and control), fields are validated on the client
and on the server before saving, and every sensor and relay is a separate card
with hints.

## Matter

- The sidecar starts a `ServerNode` with an Aggregator and bridged devices; it
  pulls state from `GET /api/bridge/state` every 1.5 s and sends commands to
  `POST /api/bridge/command`. Access is allowed only from loopback and with a
  Bearer token.
- The main page ("Overview") shows a Matter pairing card with the QR code and
  the manual code, a copy button, the bridge status and an "Open commissioning
  window" action. The same QR/code is duplicated in "Integrations → Matter ·
  bridge" together with the bridge details; the "Open pairing" button puts the
  bridge into commissionable mode.
- The passcode is generated correctly (range 1…99999998, without forbidden
  values), and the discriminator is random.
- `0xFFF1` / `0x8000` are test Vendor/Product IDs. A "real" device needs CSA
  identifiers; test IDs usually work with hubs but mark the device as
  development.
- Pairing: the same L2 segment, IPv6 on the interface, and UDP 5353 not
  blocked.
- Pairing data (keys, fabrics) is stored in `matter.storagePath`. Deleting the
  directory performs a factory reset; after changing the
  passcode/discriminator the device must be paired again (old fabrics remain
  valid). Backup archives include this directory (excluding `matter.lock` and
  `matter.pid`); restoring a backup that contains Matter storage stops the
  sidecar, swaps the directory and starts it again. Restoring such an archive
  requires the current `matter.storagePath` to resolve to the same directory
  that was backed up.
- Numeric sensors (`number`) are mapped by `unit` to standard Matter clusters
  (temperature, humidity, pressure, illuminance, electrical power/voltage/
  current/frequency/energy, flow); unsupported units and missing `unit` are
  skipped with a reason. One endpoint publishes one measurement; a sensor's
  Matter device is created from its type and resolved unit. Sensor-cluster
  readings (temperature, humidity, pressure, illuminance, flow) are converted
  to Matter units and clamped to `min`/`max` or the cluster limits; `min`/`max`
  for `number` are in the sensor's `unit`.
- Limitations: Matter clusters support only the listed types; writes are
  available for `switch`/`outlet` (via `write.action` or
  `write.device`/`write.control`) and buttons.
- **Matter Controller**: the sidecar also acts as a controller
  (`ServerNode.peers`): node list, discovery, commissioning by pairing code or
  passcode/discriminator, and decommission. The Go proxy
  `/api/platform/matter/controller/*` talks to the sidecar's local control API
  at `127.0.0.1:<matter.controlPort>` (default 8790); if the sidecar is stopped
  it returns `503`, and a sidecar error returns `502`. `decommission` accepts
  an optional `timeoutMs` (default 45000 ms). BLE/Thread transports on a router
  without adapters are not supported and are not emulated. See
  [docs/API.md](docs/API.md) for details.

## Management platform

The platform layer extends the bridge into a full hub. It does not change
`config/config.json`: rooms, device metadata, custom templates, automations,
relay groups, plugins, API keys and the security log are stored in
`data/platform.json` (atomic writes, `.bak` backup, recovery from `.bak`, and
quarantine of a corrupted file). The data directory can be overridden with the
`RM_DATA_DIR` environment variable; backups are stored in the adjacent
`backups/` directory. State values and numeric history are persisted in
`data/history.jsonl` (append-only JSONL, compacted by size and pruned by
retention), automation run history in `data/automation-runs.jsonl` and
automation cooldowns/schedule cursors in `data/automation-state.json`.
Automatic backup settings (`auto`, `intervalHours`, `keep`, `lastAutoAt`,
`lastOk`, `lastError`) are stored in `data/platform.json` under `backup`.

- **Platform storage** — `data/platform.json` with schema version 1 and a
  warnings log; `PUT /api/config` still works with `config.json`.
- **Security Manager** — `viewer` / `operator` / `admin` roles, `rmk_...` API
  keys (only SHA-256 in the file, the plaintext key is shown once), security
  event log (up to 500 entries), same-origin checks for mutating requests.
- **Matter Core / Bridge / Controller** — sidecar supervisor, dynamic endpoints,
  status/QR/pairing and controller proxy.
- **Device Manager** — device CRUD in `config.json`, rooms, metadata (driver,
  tags, notes, favorite), built-in and custom templates with device creation
  from a template.
- **HTTP Engine** — requests with Basic/Bearer/headers, timeouts, retries,
  response size limits, stateless per-host statistics and named job queues.
- **Sensor Engine** — sensor registry, calibration (`scale`, `offset`, `min`,
  `max`, `fractionDigits`, `unit`, `name`), history with a range, downsampling
  to `maxPoints` and aggregates (`min`, `max`, `avg`, `first`, `last`).
- **Relay Engine** — relays/outlets, `set`/`toggle` and relay groups with a
  per-member report.
- **Automation Engine** — state triggers (with `forMs` and cooldown) and
  schedules (`everySec` up to 7 days or `at: "HH:MM"` + weekdays), steps
  `action`/`http`/`set`, manual runs, history and events. The last 200 runs,
  cooldown timestamps and schedule next-run cursors survive restarts; a
  schedule missed during downtime by up to one hour runs once as a catch-up,
  older misses are skipped and rescheduled.
- **Network Manager** — interfaces, routes, neighbors, DNS and ping; a missing
  system utility is reported honestly (`available:false`/`error`) instead of
  being replaced by a fake result.
- **Diagnostics** — health checks, system information, logs, a JSON report and
  a self-test.
- **Backup Manager** — `tar.gz` with `manifest.json` (manifest v2, SHA-256).
  Archives contain `config/config.json`, `platform/platform.json`, and when
  present `data/history.jsonl`, `data/automation-runs.jsonl`,
  `data/automation-state.json` and the Matter storage tree under `matter/`
  (transient `matter.lock`/`matter.pid` files are skipped). Manifest v1
  archives (config + platform) remain readable and restorable. Create, list,
  download, import, verify and atomic restore; current files are kept as
  `*.pre-restore-<unixSec>` and the previous Matter storage directory as
  `<storage>.pre-restore-<unixSec>`. Restore reloads config, platform store,
  history, automation runtime state, backup settings and restarts the Matter
  sidecar. A background scheduler creates automatic backups (`auto`,
  `intervalHours` 1…720, default 24) and rotation keeps the configured number
  of `backup-*.tar.gz` archives (`keep` 1…100, default 10); limits: archive
  ≤ 16 MiB, file ≤ 4 MiB, unpacked size ≤ 16 MiB.
- **Plugin System** — external processes: JSON payload on stdin, stdout/stderr
  limited to 64 KiB, timeout 100…120000 ms (0 → 10000), `env` environment,
  `command` as a string (shell) or an argv array, invocation history and
  statistics.
- **REST/WebSocket API** — `/api/platform/*`, SSE `/api/events` and WebSocket
  `/api/ws` (RFC 6455, stdlib): `hello`, hub events and commands `ping`,
  `state`, `topics` with `*`/`**` topic patterns.

### Roles and API keys

| Role | Access |
| --- | --- |
| `viewer` | read subsystem state, history, diagnostics, security log, WebSocket |
| `operator` | everything from `viewer` + change devices/rooms/templates/sensors, relays and groups, automations, HTTP requests, self-test, Matter Controller operations |
| `admin` | everything, including API keys, backups and plugins |

The master token, password session and `none` mode grant the `admin` role. API
keys are accepted only by the platform layer (`X-API-Key`,
`Authorization: Bearer rmk_...`, `?api_key=rmk_...`, `?token=rmk_...`); the
`X-Auth-Token: rmk_...` header and regular `/api/*` routes do not accept keys.
The plugin list masks `env` values as `"***"` for non-`admin` users. Do not
grant the `admin` role or external plugins to untrusted users: processes run
with the daemon's privileges.

## Web panel

The menu has 8 sections (fixed order), and most sections have sub-tabs:

1. **Overview** — a compact monitoring dashboard that answers three questions:
   is the internet working, is the router healthy, and are there issues that
   need attention. Blocks: "Router overview" + "System running" with Internet /
   Clients / System (uptime) cards, "Matter pairing" (QR code, manual code with
   a copy button and status), "Resources" (CPU %, RAM %), "Internet
   connection" (WAN IP, inbound/outbound traffic), "Service status" (DNS, VPN,
   HTTP Engine, Matter) and "System issues" ("No new issues" when everything is
   fine). Temperature on the main page appears only as a warning when the CPU
   is overheating (≥ 75 °C); there are no large charts, event log, sensor list,
   detailed connection list or refresh buttons on the main page.
2. **Devices** — "Devices" (external HTTP devices, sensors, relays/outlets,
   control and manual polling) and "Rooms & templates" (rooms, device metadata,
   templates).
3. **Relays & actions** — "Relays" (relays, outlets and groups) and "Actions"
   (buttons with confirmation, result and duration).
4. **Automation** — "Automations" (state/schedule, runs and history) and
   "Filters" (rules and recent triggers).
5. **State** — "System" (router state summary, WAN, clients, connections,
   traffic, `router.system.*`/`router.wan.*`/`router.clients.*` topics and a
   "Poll now" button), "Sensors" (all topics, search, history) and "State
   topics".
6. **Integrations** — "Matter · bridge" (sidecar, QR, topic mapping, restart),
   "Matter · controller" (discovery, commission, decommission), "HTTP Engine"
   and "Network" (interfaces, routes, neighbors, DNS, ping).
7. **Tools** — "Diagnostics" (health, system, logs, self-test, report, and a
   "Temperature and power" card: CPU and case temperature, supply voltage, CPU
   temperature history and statistics), "Backups", "Plugins", "Security" (API
   keys and log), "WebSocket events" and "Platform overview" (14 subsystems).
8. **Settings** — password change, UI theme, quick settings, full JSON editor.

Mutation buttons are hidden according to role (`viewer` can only read,
`operator` does not see admin-only sections, `admin` sees everything). The
interface uses no external CDNs or inline scripts/styles (CSP
`script-src 'self'; style-src 'self'`) and is responsive from a phone to a wide
monitor. The three themes — Dark, Dim and Light — apply without a reload and are
stored in `localStorage`. Platform sections are integrated into the panel shell
(`app.js` + `platform.js` + `platform.css`).

Icons are Lucide icons embedded in `index.html` as an SVG sprite
(`<symbol id="i-…">`), so the panel works offline and does not violate the CSP.
HTML uses `<svg class="ico"><use href="#i-refresh-cw"></use></svg>`, and JS uses
the `icon("refresh-cw")` helper. To add an icon, copy the path from
[lucide.dev](https://lucide.dev) into a new `<symbol>` with `viewBox="0 0 24 24"`;
the stroke is set in CSS (`.ico { stroke: currentColor; stroke-width: 1.75 }`).

### Screenshots

| Dark | Dim | Light |
| --- | --- | --- |
| ![Dark theme](docs/screenshots/theme-dark.png) | ![Dim theme](docs/screenshots/theme-dim.png) | ![Light theme](docs/screenshots/theme-light.png) |

More: [settings and theme selection](docs/screenshots/settings-theme.png),
[external devices](docs/screenshots/tab-devices.png),
[device form](docs/screenshots/devices-form.png),
[first launch](docs/screenshots/first-run.png),
[mobile 390 px](docs/screenshots/mobile-390.png),
[mobile 320 px](docs/screenshots/mobile-320.png),
[sensors on a phone](docs/screenshots/mobile-topics.png),
[devices on a phone](docs/screenshots/mobile-devices.png).

## CLI

```sh
router-matter run [-config path]          # daemon (default config/config.json)
router-matter action <id> [-config path]  # run an action
router-matter state [topic] [-config path]# poll and print state
router-matter config validate [-config path]
router-matter password [new] [-config path]
router-matter version
```

The `RM_CONFIG` environment variable sets the default config path.

## API

- `GET /api/health` — no authentication.
- `GET /api/session` — login state, `passwordSet` and `setupRequired`.
- `POST /api/login` — login: `{"username","password"}` in `password` mode,
  `{"token":"..."}` in `token` mode; `POST /api/logout` ends the session.
- `POST /api/setup` — create the administrator password (only while it is not
  set).
- `GET /api/state`, `/api/config`, `/api/matter`, `/api/matter/qr.svg` — session
  or token.
- `GET /api/devices` — external devices and the last poll status.
- `POST /api/devices/<id>/poll` — poll a device now.
- `POST /api/devices/<id>/controls/<control>` — turn a relay on/off, body
  `{"value": true|false}` (requires `X-Requested-With: router-matter`).
- `POST /api/actions/<id>`, `PUT /api/config` — require
  `X-Requested-With: router-matter` (CSRF).
- `GET /api/events` — SSE (in token mode `?token=<master token>`).
- `/api/bridge/config|state|command` — Bearer token only, for the sidecar.
- `/api/platform/*` — platform: overview, security and API keys, devices,
  rooms, templates, sensors and history, relays and groups, automations, HTTP
  Engine, network, diagnostics, backups, plugins and Matter Controller; access
  by `viewer`/`operator`/`admin` roles (see the table above).
- `GET /api/ws` — platform WebSocket (`hello`, events,
  `ping`/`state`/`topics`); authentication with the master token, an API key
  (`?token=rmk_...`/`?api_key=`) or a session.

The full request/response specification, error codes, `data/platform.json`
format, environment variables and curl examples are in
[docs/API.md](docs/API.md). In token mode the panel stores the master token only
in `sessionStorage` and sends it in `X-Auth-Token`; `rmk_...` API keys are
intended only for `/api/platform/*` and `/api/ws`.

## Security

- Sessions are kept in memory with an HttpOnly cookie and 12-hour TTL; login
  and password setup are rate limited.
- While no password is set, port 8787 is open for creating one: make the first
  login from the local network and do not expose the panel to the internet
  before configuring it.
- Passwords are hashed with PBKDF2-HMAC-SHA256 (210 000 iterations, random
  16-byte salt) without external dependencies; hashes with a lower iteration
  count are still verified and upgraded on the next successful login. Password
  comparisons are constant-time.
- The API token is generated automatically; comparison is constant-time. In
  token mode login is possible with the master token, which is not stored in
  `localStorage` and does not appear in inline code (CSP `script-src 'self'`).
- Sessions use 256-bit random tokens in an `HttpOnly`, `SameSite=Lax` cookie
  (`Secure` when served over HTTPS or `X-Forwarded-Proto: https`), expire after
  12 hours and are capped at 64. Changing the password revokes every other
  session and rotates the current browser session.
- Failed logins and wrong current-password attempts are rate limited per IP
  (12 attempts per 5 minutes → `429`); login, lockout and password changes are
  recorded in the security journal.
- RBAC roles: `viewer` only reads, `operator` changes configuration and manages
  devices, `admin` additionally manages API keys, backups and plugins. Missing
  permissions return `403` and an `access_denied` event in the security log.
- `rmk_...` API keys are stored in `data/platform.json` only as SHA-256; the
  plaintext key is shown once. A revoked/expired key is rejected with `401`.
  Plugin `env` values are masked for non-`admin` users.
- CSP, `frame-ancestors 'none'`, `nosniff`, `no-referrer` and `Cache-Control:
  no-store` on `/api/*`; mutating requests to `/api/platform/*`, `/api/*`,
  login/logout and the WebSocket handshake are protected by same-origin/CSRF
  checks that parse and compare the `Origin` scheme, host and port.
- Backups: archive ≤ 16 MiB, file ≤ 4 MiB, unpacked size ≤ 16 MiB; import
  verifies gzip/tar, the entry allowlist, the manifest and SHA-256. Matter
  entry names are validated component by component (no `..`, absolute paths,
  backslashes, drive prefixes or Windows device names); restore refuses to
  replace a Matter storage directory that is a filesystem root or contains the
  config/platform/data locations, and refuses archives whose stored
  `matter.storagePath` does not match the current one. Backup schedule changes
  are logged as `backup_settings_updated`; automatic runs log `backup_created`
  or `backup_auto_failed`.
- Plugins are external processes with the daemon's privileges (usually root on
  a router); stdin receives JSON, stdout/stderr are limited to 64 KiB, and the
  timeout is 100…120000 ms.
- Actions run as root — the panel is equivalent to root access. Do not expose
  port 8787 to the internet; use a VPN for remote access.
- `allowRemoteConfig: false` allows config changes only from loopback.
- External device headers (for example `Authorization`) are stored in the
  config in plaintext and are not masked in the API — do not give the panel
  access to third-party secrets and keep the config file mode `0600`.
- External device URLs can point to localhost or the internal network, so only
  the router administrator should add devices.

## Build

```sh
make build      # local binary
make test vet   # tests and static analysis
make cross      # dist/ for all router targets + SHA256SUMS
make sidecar    # npm install for the Matter sidecar
make version    # version (CHANNEL=dev|rc|release, default release)
```

Additional checks before a release:

```sh
gofmt -l internal cmd
go vet ./...
go test ./... -count=1
go test -race ./... -count=1
staticcheck ./...
govulncheck ./...
shellcheck scripts/build.sh scripts/version.sh start-server.sh \
  deploy/entware/S99router-matter deploy/openwrt/router-matter.init
node --check matter-sidecar/index.js
node --check internal/web/public/platform.js
```

Cross-build: `CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w"`, so the binaries
are static and reproducible. Targets: `amd64`, `386`, `arm64`, `armv7`, `armv6`,
`armv5`, `mipsle`/`mips` (softfloat), `mips64le`, `mips64`.

### Building on GitHub (dev and release)

The workflow `.github/workflows/build.yml` runs on a `push` to any branch, on
`v*` and numeric (`1.2.3`) tags, on `pull_request` and manually
(`workflow_dispatch`). It runs checks (`go vet`, `go test`, `go test -race`,
`staticcheck`, `govulncheck`, `node --check`, ShellCheck and shell script
syntax) on the latest stable Go toolchain, builds Windows `amd64` and all 10
Linux targets, uploads artifacts (retained for 14 days) and, for a release,
creates a GitHub Release with binaries and `SHA256SUMS`.

The channel and version are determined automatically (`scripts/version.sh`):

| Event / branch | Channel | Version |
| --- | --- | --- |
| tag `v1.2.3`, `1.2.3` | `release` | `1.2.3` + GitHub Release |
| tag `v1.2.3-rc.1` | `release` (prerelease) | `1.2.3-rc.1` |
| branch `release`, `release/*`, `rc`, `rc/*` | `rc` | `<base>-rc.<run>.<sha>` (artifacts) |
| `dev` and any other branches / PRs | `dev` | `<base>-dev.<run>.<sha>` (artifacts) |

A manual run (`workflow_dispatch`) lets you choose the `auto`, `dev`, `rc` or
`release` channel and specify a version/tag. For `release`/`rc` on a branch a
version is required — a GitHub Release is created (prerelease for versions with
`-`, for example `1.2.3-rc.1`) with the tag `v<version>`; running again with the
same tag updates the release and overwrites its assets.

The base for `dev`/`rc` is the latest git tag, otherwise `VERSION` (a file in
the repository root, default `0.1.0`). Release versions are normalized to
SemVer 2.0.0:

- the `refs/tags/`, `refs/heads/` prefixes and a leading `v`/`V` before a digit
  are stripped (`v1.2` → `1.2.0`, `v1` → `1.0.0`);
- missing minor/patch components are padded with zeros and leading zeros in
  numbers are removed (`01.002.0003` → `1.2.3`);
- `_` in prerelease/build is replaced with the `.` separator
  (`v1.2.3-rc_01` → `1.2.3-rc.1`), invalid characters become `-`, empty
  identifiers are dropped, and leading zeros in numeric prerelease identifiers
  are removed (`1.2.3-01` → `1.2.3-1`);
- an invalid version (for example `v1.2.3.4` or `foo`) fails the build;
- the normalized version is injected into the binary via
  `-X router-matter/internal/app.Version=...` and shown in the panel,
  `router-matter version`, health/diagnostics and backup metadata.

Locally you can check the version or pass it manually:

```sh
sh scripts/version.sh --channel release --version v1.2.3-rc_01  # 1.2.3-rc.1
sh scripts/version.sh --channel dev --version v1.2.3 --sha abcdef1 --run 42
VERSION=1.2.3 make cross
```

## Structure

```
cmd/router-matter/      entry point and CLI
internal/collect/       Keenetic RCI, OpenWrt ubus, generic /proc
internal/config/        config.json schema and validation
internal/devices/       external HTTP devices: polling and JSON/text parsing
internal/state/         topic store, history, series queries and topic patterns
internal/filters/       rules
internal/actions/       shell/http/ubus/rci/sequence
internal/template/      {{...}} templates
internal/web/           panel, REST/WebSocket/SSE, auth, RBAC, platform proxy
internal/web/public/    index.html, app.js, platform.js, platform.css, styles/themes
internal/matter/        sidecar supervisor and control API proxy
internal/platform/      data/platform.json: rooms, metadata, templates, keys
internal/httpengine/    HTTP client: retries, timeouts, statistics, queues
internal/sensors/       sensor registry, calibration and history
internal/relays/        relays, outlets and relay groups
internal/automation/    state/schedule triggers, runs and history
internal/netmgr/        interfaces, routes, neighbors, DNS, ping
internal/backup/        tar.gz + SHA-256 manifest, restore, scheduler, rotation
internal/plugins/       external plugin processes and invocation history
internal/diagnostics/   health, system, logs, report, self-test
internal/logging/       daemon logs
internal/app/           application wiring and lifecycle
matter-sidecar/         Matter bridge + controller (Node.js + matter.js)
data/platform.json      platform data (created at runtime)
data/history.jsonl      persisted state values and numeric history
data/automation-runs.jsonl   last automation runs
data/automation-state.json   automation cooldowns and schedule cursors
data/backups/           platform backups
deploy/                 OpenWrt/Entware init scripts, systemd
docs/API.md             full API, WS, roles and storage documentation
docs/PLATFORM_PLAN.md   platform plan and implementation summary
VERSION                 base version for local builds (0.1.0)
scripts/build.sh        cross-build
scripts/version.sh      version and dev/rc/release channel normalization
.github/workflows/build.yml  CI: checks, dev/release builds, GitHub Release
```
