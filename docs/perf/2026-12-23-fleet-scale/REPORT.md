# Fleet scale: memory and CPU per bot

Status: baseline locked. Results are added as changes land.

## How it is measured

`fleet_bench_test.go` starts a fake Discord gateway in a second process and
connects real sessions to it over TLS on loopback. It uses `New`, `Open`, the
default dialer, compressed and plain frames, `State` and handlers. It never
contacts Discord and uses no real token. The Linux runs have no network at all
(`docker run --network none`). The harness only runs with `DISCORDGO_FLEET=1`.

Run everything from the repo root, with nothing else running:

```
docs/perf/2026-12-23-fleet-scale/run.sh <output folder> 3
```

The script stops with an error when a test fails or when the digest differs from
the one in `baseline/`. One pass takes about three minutes. Every suite runs in its own process. The
data seed is 20261223, so every run sees the same guilds and events.

| Suite | What it does |
| --- | --- |
| small12, small50 | 1,000 bots with one guild of 12 or 50 channels. Open, idle, then drop and reconnect all. |
| records | small12 with full size TLS records. |
| guild | Heap per cached guild with 12, 50 and 150 channels, before and after reads. |
| events | 100 bots, bursts of 60,000 events per type. |
| mixed | 10,000 bots with 1, 5, 20 or 500 guilds. Open, settle, replay 500,000 events, then drop every connection. |
| wide | 25,000 bots with one guild, held for six heartbeats of 5 s. |
| solo | One bot: 100 opens, 10,000 paced messages, 50 single drops. |
| digest | Hash of the whole `State` and of every event each handler got, for 15 state settings and 5 handler styles. |

Machine: Apple M4 Pro, 12 cores, 24 GB, macOS (Darwin 27.4.0), Go 1.26.1.
Linux runs use the same machine through Docker (arm64, 12 CPUs, 11.7 GiB) with
the image `node:22.23.4-alpine`.

Things to know when reading the numbers:

- The suites small, records and wide first open and close one extra bot. That
  keeps the REST connection and the root certificates out of the cost per bot.
  The fake gateway then forgets its TLS sessions, so the opens that follow
  start cold. The solo suite does that before every open and looks the gateway
  URL up again. The mixed suite has no such first bot.
- The Linux runs keep the real `https://discord.com/api/v10/gateway` address, but
  the harness connects it to loopback, in a container without a network. On
  macOS the harness changes `EndpointGateway` instead.
- A reconnect counts as done when the client has the connection back and has
  processed every replayed event.
- A dropped bot normally waits longer when its last connection was short. The
  harness turns that off (`gatewayStableAfter`), so every drop counts as an
  isolated one.
- A heartbeat counts as missed when it is more than half an interval late, also
  when it never comes. `beats_min` is the lowest count on any connection.

The noise floor of a metric is (max - min) / median of its three baseline runs.

## Baseline

Commit `cb916f6`. Raw results are in `baseline/`.
