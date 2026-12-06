# mcp-berlin-transport

An [MCP](https://modelcontextprotocol.io) server for Berlin public transport (BVG/VBB), made for
a voice assistant: the next departures from the stops near home and journeys to a stop, an
address or a place, with real-time delays and cancellations.

Data comes from the open BVG REST API ([v6.bvg.transport.rest](https://v6.bvg.transport.rest),
a wrapper around the BVG HAFAS): free, no API key. The server came out of
[Cheshire](https://github.com/alice-and-cheshire/cheshire), a voice assistant for Yandex Station
speakers, where it was a built-in integration.

## Tool

One tool, `transport`. Its description, argument docs and answers are **in Russian**: they are
written for a Russian-speaking voice assistant and the model reads them as they are.

| Argument | Meaning |
|---|---|
| `action` | `departures` (default): the next departures near home; `journey`: how to get somewhere (needs `to`) |
| `mode` | `suburban` (S-Bahn), `subway` (U-Bahn), `tram`, `bus`, `regional` (RE/RB), `ferry`; empty means all |
| `line` | departures: only this line (`S41`, `U2`, `M10`, `245`) |
| `stop` | departures: from this stop (by name) instead of home |
| `to`, `from` | journey: destination and origin (stop, address or place); `from` defaults to home |
| `at` | journey: leave at `HH:MM` (today or the next such time); empty means now |
| `minutes` | departures: how far ahead to look (default 30, max 120) |

The answer is `{ok, departures: [{line, kind, direction, stop, in_min, at, delay_min, cancelled,
platform}], journeys: [{depart, in_min, arrive, minutes, transfers, steps, cancelled}], from, to,
note, error}`. Failures are answers with `ok: false` and `error` (in Russian), not protocol
errors, so the model can say what went wrong. The tool is read-only.

"Home" is, in this order: Home Assistant's `zone.home` (when `HASS_URL` and `HASS_TOKEN` are set),
then `HOME_LAT`/`HOME_LON`. Departures are taken from the four nearest stops within 600 m, or from
`BVG_STOPS` when it is set.

## Run

```sh
go run . -http :8090                  # Streamable HTTP on http://localhost:8090/mcp
go run .                              # stdio
```

`GET /healthz` answers `ok` without a token. With Docker:

```sh
docker build -t mcp-berlin-transport .
docker run --rm -p 8090:8090 -e HOME_LAT=52.5219 -e HOME_LON=13.4132 mcp-berlin-transport -http :8090
```

`make test` runs gofmt, vet and the tests; `make image REGISTRY=registry.example.lan` builds a
linux/amd64 image and pushes it as `:latest` and `:<date>`.

## Configuration

All settings are environment variables; none is required, but without `HOME_LAT`/`HOME_LON`,
Home Assistant or `BVG_STOPS` the tool can only answer for a named stop.

| Variable | Default | Meaning |
|---|---|---|
| `BERLIN_TRANSPORT_MCP_TOKEN` | empty | Bearer token HTTP clients must send (`Authorization: Bearer …`); empty means no check |
| `HOME_LAT`, `HOME_LON` | empty | home coordinates (set both) |
| `BVG_STOPS` | empty | preferred stop ids, comma-separated (e.g. `900100003`), asked instead of the stops near home |
| `HASS_URL`, `HASS_TOKEN` | empty | Home Assistant base URL and long-lived token (set both): `zone.home` is used before `HOME_LAT`/`HOME_LON` |
| `HOME_TIMEZONE` | `Europe/Berlin` | time zone for "in N minutes" and `at` |
| `BVG_API_URL` | `https://v6.bvg.transport.rest` | the BVG REST API (another instance of [bvg-rest](https://github.com/derhuerst/bvg-rest)) |
| `IPV4_ONLY` | `false` | dial upstream APIs over IPv4 only (for networks where IPv6 resolves but does not route) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` (JSON on stderr); also the `-log-level` flag |

Stop ids can be found with `curl 'https://v6.bvg.transport.rest/locations?query=Alexanderplatz&results=3'`.

The live test against the real API: `BVG_LIVE=1 go test ./internal/transport -run Live -v`.

## License

MIT, see [LICENSE](LICENSE).
