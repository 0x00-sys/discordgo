# Fleet scale: memory and CPU per bot

This work makes discordgo cheaper to run when one process hosts thousands of
bots. A platform gets the savings by updating the library. It changes no code
and no settings.

**Result on Linux with 10,000 mixed bots:** 460 MB less settled memory (-18.6%),
34% less CPU per event, 27% less CPU to open a bot and 32% less CPU per bot in a
mass reconnect. 25,000 bots with one guild each need 1,387 MB instead of
2,185 MB (-36.5%).

Six goals were missed: 1b (by 27 bytes), 3b, 4a on reconnect, the peak ratio in
4c, 5a, and 6 on a few metrics. "What was missed and why" and "Metrics that got
worse" explain each one.

All tests used a synthetic gateway on loopback. Nothing here ran against Discord.

## Targets

Base is `cb916f6` (`master`). Final is all five pull requests merged together, a
local commit called `66c24db`. Both ran three times, one after the other in
turns. The noise floor is (max - min) / median of the three baseline runs. A win
has to be larger than that.

| Target | Baseline runs | Median | Noise | Final runs | Median | Spread | Change | Goal | Result |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1a `New()`, bytes | 10,008 / 10,008 / 10,008 | 10,008 | 0.0% | 2,088 / 2,088 / 2,088 | 2,088 | 0.0% | -79.1% | 2,500 or less | hit |
| 1a `New()` with two handlers, bytes | 10,617 / 10,617 / 10,617 | 10,617 | 0.0% | 2,697 / 2,697 / 2,697 | 2,697 | 0.0% | -74.6% | context | |
| 1b heap plus stack per idle bot, bytes | 71,712 / 71,733 / 71,736 | 71,733 | 0.0% | 43,067 / 43,033 / 43,237 | 43,067 | 0.5% | -40.0% | -40% | missed by 27 bytes |
| 1c goroutines per idle bot | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -50.0% | 1.1 or less | hit |
| 2a `MESSAGE_CREATE` no handler, ns | 14,437 / 14,676 / 14,697 | 14,676 | 1.8% | 1,028 / 1,045 / 1,035 | 1,035 | 1.6% | -92.9% | 5,000 or less | hit |
| 2a bytes | 5,880 / 5,880 / 5,880 | 5,880 | 0.0% | 1,248 / 1,248 / 1,248 | 1,248 | 0.0% | -78.8% | 1,500 or less | hit |
| 2a allocations | 57.0 / 57.0 / 57.0 | 57.0 | 0.0% | 7.00 / 7.00 / 7.00 | 7.00 | 0.0% | -87.7% | 15 or less | hit |
| 2b `MESSAGE_CREATE` with handler, ns | 14,437 / 14,593 / 14,657 | 14,593 | 1.5% | 5,370 / 5,435 / 5,411 | 5,411 | 1.2% | -62.9% | -35% | hit |
| 2b bytes | 5,880 / 5,880 / 5,880 | 5,880 | 0.0% | 3,200 / 3,200 / 3,200 | 3,200 | 0.0% | -45.6% | -35% | hit |
| 2c `PRESENCE_UPDATE` with handler, ns | 14,223 / 14,272 / 14,272 | 14,272 | 0.3% | 4,769 / 4,767 / 4,756 | 4,767 | 0.3% | -66.6% | -35% | hit |
| 2c bytes | 6,856 / 6,856 / 6,856 | 6,856 | 0.0% | 3,170 / 3,170 / 3,170 | 3,170 | 0.0% | -53.8% | -35% | hit |
| 3a cached 50 channel guild, bytes | 68,477 / 68,477 / 68,477 | 68,477 | 0.0% | 49,642 / 49,642 / 49,642 | 49,642 | 0.0% | -27.5% | -20% | hit by percentage, 46,500 B missed |
| 3b the same after reads, bytes | 89,316 / 89,316 / 89,316 | 89,316 | 0.0% | 56,522 / 56,522 / 56,522 | 56,522 | 0.0% | -36.7% | 48,000 or less | missed |
| 4a CPU per first open, us | 855 / 875 / 894 | 875 | 4.4% | 631 / 642 / 639 | 639 | 1.6% | -27.0% | -20% | hit |
| 4a CPU per reconnect, us | 783 / 755 / 719 | 755 | 8.5% | 627 / 575 / 660 | 627 | 13.6% | -16.9% | -40% | missed |
| 4b `GET /gateway` calls, 10,000 bots | 10,000 / 10,000 / 10,000 | 10,000 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -100.0% | 1 | hit |
| 4c peak RSS / settled RSS in the storm | 1.32 / 1.32 / 1.32 | 1.32 | 0.0% | 1.38 / 1.39 / 1.38 | 1.38 | 1.1% | +4.7% | 1.2 or less | missed |
| 4c all bots back, ms | 2,249 / 2,337 / 2,216 | 2,249 | 5.4% | 2,126 / 2,131 / 2,148 | 2,131 | 1.0% | -5.3% | no later | hit |
| 4c isolated drop back, p50 us | 981 / 1,049 / 1,172 | 1,049 | 18.2% | 917 / 1,012 / 997 | 997 | 9.5% | -5.0% | no later | hit |
| 5a settled RSS, 10,000 mixed bots, MB | 2,466 / 2,496 / 2,472 | 2,472 | 1.2% | 1,964 / 2,012 / 2,020 | 2,012 | 2.8% | -18.6% | -30% | missed |
| 5b CPU per replayed event, us | 66.9 / 68.5 / 67.3 | 67.3 | 2.3% | 45.3 / 44.5 / 43.1 | 44.5 | 4.8% | -33.9% | -25% | hit |
| 5c 25,000 bots connected | 25,000 / 25,000 / 25,000 | 25,000 | 0.0% | 25,000 / 25,000 / 25,000 | 25,000 | 0.0% | +0.0% | 25,000 | hit |
| 5c missed heartbeats | 0 / 0 / 0 | 0 | 0.0% | 0 / 0 / 0 | 0 | 0.0% | n/a | 0 | hit |
| 5c reconnects | 0 / 0 / 0 | 0 | 0.0% | 0 / 0 / 0 | 0 | 0.0% | n/a | 0 | hit |

Notes on the goals:

- The byte goals in the plan assumed smaller test guilds. This fixture keeps
  71,733 B per idle bot and 68,477 B per 50 channel guild on `master`. The
  goals of 1b and 3a also have a percentage, and they are judged by that. In
  plain bytes both are missed (41,000 and 46,500).
- `New()` alone is in `final/new.txt`. The fleet suites add two handlers.
- Goal 6, no guard metric worse than its noise floor, is missed on a few rows.
  See "Metrics that got worse".

### What was missed and why

- **1b, -39.96% instead of -40%.** Two ideas that would have gone further made
  events cost more CPU, so they were dropped.
- **3b, 56,522 B instead of 48,000 B.** Reads now add 6,880 B to a 50 channel
  guild instead of 20,839 B. What is left is one lookup entry per channel that
  was read. Scanning short lists instead would save up to 1.9 KB per guild, but it
  broke the handling of duplicate channels.
- **4a reconnect, -16.9% instead of -40%.** What is left is mostly the key
  exchange in `crypto/tls`. Cutting it means weaker security. The mixed fleet
  does better at -32.0%.
- **4c, peak 1.38 times settled instead of 1.2.** The peak itself fell from
  4,194 to 3,546 MB. The ratio went up because settled memory fell too. Open
  handshakes are not the cause: a limit of 256 at once changed the peak by less
  than 1%. A memory limit lowers it, so most of it is probably garbage that was
  not collected yet.
- **5a, -18.6% instead of -30%.** 79% of the remaining heap is cached data in
  exported structs such as `Channel` (496 B), `Guild` (816 B) and `Member`
  (192 B). Making those smaller would change the API.

## Savings by fleet size

| Fleet | Metric | Before | After | Saved | Source |
| --- | --- | --- | --- | --- | --- |
| 1 bot, one 12 channel guild | heap and stack | 71.7 KB | 43.1 KB | 28.7 KB | extrapolated from 1,000 bots |
| 1 bot | CPU per paced message | 269 us | 177 us | 92 us | measured |
| 10,000 mixed bots | settled RSS | 2,472 MB | 2,012 MB | 460 MB | measured |
| 10,000 mixed bots | peak RSS in a mass reconnect | 4,194 MB | 3,546 MB | 648 MB | measured |
| 10,000 mixed bots | CPU to open all | 23.5 s | 17.2 s | 6.3 s | measured |
| 10,000 mixed bots | CPU for 500,000 events | 33.7 s | 22.3 s | 11.4 s | measured |
| 25,000 bots, one guild each | settled RSS | 2,185 MB | 1,387 MB | 798 MB | measured |
| 25,000 mixed bots | settled RSS | 6,180 MB | 5,030 MB | 1,150 MB | extrapolated from 10,000 |

## What changed

| Pull request | Change | Proof |
| --- | --- | --- |
| [#509](https://github.com/0x00-sys/discordgo/pull/509) | The harness, the baseline and this report. No library code. | |
| [#510](https://github.com/0x00-sys/discordgo/pull/510) | Guild locks and channel lookups are created when first needed. | `New()` with two handlers 10,617 to 2,697 B. Idle heap 58,860 to 44,874 B. 50 channel guild after reads 89,316 to 56,618 B. |
| [#510](https://github.com/0x00-sys/discordgo/pull/510) | 512 byte websocket read buffer for the gateway. A caller's own size still wins. | 17,681 to 14,242 B heap per connection, measured before the buffer was limited to gateway connections |
| [#510](https://github.com/0x00-sys/discordgo/pull/510) | Heartbeats run from a timer, not from a goroutine that sleeps. | 2 goroutines to 1. With the read buffer: stack 12,812 to 9,044 B, heap 44,874 to 40,522 B. |
| [#510](https://github.com/0x00-sys/discordgo/pull/510) | The listener moves to a fresh small stack after large messages. | Stack 9,175 to 4,948 B |
| [#510](https://github.com/0x00-sys/discordgo/pull/510) | Index writes stop allocating. | Message on a read channel: 4 to 3 allocations in `State` |
| [#511](https://github.com/0x00-sys/discordgo/pull/511) | Member lists of up to 64 entries get their index on first use. | 50 channel guild 50,201 to 49,749 B |
| [#511](https://github.com/0x00-sys/discordgo/pull/511) | Members of one guild or chunk share role ID strings. | 825 to 730 B per member with four roles |
| [#512](https://github.com/0x00-sys/discordgo/pull/512) | A changed member, presence, channel or thread no longer copies the guild. | Member update 374 to 238 ns and 1,856 to 960 B. Presence update 281 to 160 ns and 1,296 to 400 B. |
| [#512](https://github.com/0x00-sys/discordgo/pull/512) | One pass over the envelope. Events are decoded only as far as a handler or `State` needs. | `MESSAGE_CREATE` without a handler 14,437 to 985 ns, with a handler 14,324 to 5,348 ns |
| [#512](https://github.com/0x00-sys/discordgo/pull/512) | A cached message edit reads its field names without copying them. | 16.6 to 13.6 us, 140 to 102 allocations |
| [#513](https://github.com/0x00-sys/discordgo/pull/513) | `GET /gateway` runs once per process while the answer works. | 10,000 calls to 1 |
| [#513](https://github.com/0x00-sys/discordgo/pull/513) | Reconnects resume their TLS session. | With the shared lookup, two runs each: first open 914 and 863 to 741 and 745 us, reconnect 823 and 759 to 585 and 627 us |
| [#513](https://github.com/0x00-sys/discordgo/pull/513) | Default connections share one TLS config per host. | 57,954 to 57,408 B idle heap per bot |

The proof column holds the A/B numbers from the time each change was made, on
the same machine. The final numbers above cover all of them together.

## Behavior

The digest hashes the whole `State` and every event each handler got, for 15
state settings and 5 handler styles. `master` and the final commit give the same
76 lines in all three pairs of runs. The exported API is the same and `go.mod`
did not change.

Small differences that the digest does not cover:

- An event that nobody needs is no longer decoded. If such an event is
  malformed, the error log line for it is gone. With no message handler and
  `MaxMessageCount` 0, a malformed field elsewhere in a message no longer keeps
  `last_message_id` from being updated.
- If Discord sent the same JSON key twice inside a nested member or activity,
  the two values would now merge in another way. Discord does not do that, and
  RFC 8259 calls the result unpredictable.
- When several default sessions open at once and the first URL lookup hangs, the
  others wait for it for at most 1 s before they ask themselves. A single bot
  never waits.
- One existing test, `TestCanceledGatewayReconnectPreservesNewVoice`, looks for
  function names in a stack trace. Two names changed. No assertion got weaker.

## Metrics that got worse

- **`BenchmarkGatewayListen/small` on macOS, 2,075 to 2,473 ns (+19.2%, noise
  3.3%).** The benchmark sends tiny messages back to back, one write each. The
  listener is now faster than the sender, so it waits for almost every message:
  0.73 socket reads per message instead of 0.22. Its own CPU time in user code
  fell by 57%. On Linux, where fleets run, the same benchmark went from 1,301 to
  278 ns. Raw runs are in `final/listen.txt`.
- **`BenchmarkStateContentionPaced5k`, allocations +39%.** Reads, writes, p50,
  p99 and bytes are not worse. The first lookup in each of the 5,000 guilds now
  makes four small allocations that setup used to make. It happens once per
  guild.
- **`StateLargeGuildMemberAdd` with 100,000 members, 286 to 291 ns (+1.7%, noise
  0.5%)**, and `DialWebsocketIdleHeap` time +0.8% (noise 0.8%). Both are just
  over the noise floor. No cause was found, and with 10,000 members the first one
  did not change.
- **Peak to settled ratio in the reconnect suites is higher.** Settled memory
  fell more than the peak. In small12 the peak fell from 185 to 164 MB.
- **Peak open handshakes, small12 on Linux 339 to 642 and small50 on macOS 575 to
  862.** This counts how many bots are connecting at the same moment. The
  time until all bots were back did not get worse beyond the noise. The cause was not looked into.
- **Bytes per reconnect in small12 and records, +1.8% to +2.7%.** This is
  probably the TLS session that is now kept and read again. In the mixed fleet
  bytes per reconnect fell by 6.1%.

## Tried and dropped

| Idea | Result |
| --- | --- |
| New listener goroutine after every message | Stack 9,175 to 4,915 B, but event CPU rose 9% to 35% |
| Shared worker goroutines for messages | Stack 4,686 B, but CPU per paced message rose from 261 to 304 us (+17%) |
| At most 256 handshakes at once | Peak handshakes 6,217 to 243, peak RSS only 3,567 to 3,541 MB. Slow dials could hold up other bots. |
| Scan short channel lists instead of a map | Would save 0.5 to 1.9 KB per active guild, but broke the handling of duplicate channels |
| Change the published `Guild` in place | Not safe for readers without a lock. A test caught it. A narrower version was kept. |
| Trim spare capacity in decoded guilds | 124 to 208 B per guild (0.3% to 0.9%) |
| Allocate emojis and overwrites in blocks | No gain by size class calculation. Not built. |
| Keep decode fields in cached activities | Would add 32 B per cached activity. The decoder uses a pool instead. |
| Skip the post-quantum key exchange | Not tried. It would weaken security. |

## Rollout advice

Update one process first and compare RSS, CPU, reconnects and missed heartbeats
for a day. Then roll out the rest.

**Garbage collector settings.** One run per setting with the final code on the
10,000 bot mixed fleet. These are single runs, so read them as a direction. Raw
values are in `final/gogc.jsonl`.

| Setting | CPU per open | CPU per event | RSS after replay | CPU per bot in the storm | Storm peak | All back |
| --- | --- | --- | --- | --- | --- | --- |
| `GOGC=100` (default) | 1,799 us | 44.6 us | 3,132 MB | 412 us | 3,580 MB | 2,150 ms |
| `GOGC=50` | 1,983 us | 43.8 us | 2,832 MB | 532 us | 3,479 MB | 2,337 ms |
| `GOGC=200` | 1,610 us | 44.2 us | 3,175 MB | 419 us | 3,567 MB | 2,129 ms |
| `GOGC=100`, `GOMEMLIMIT=3000MiB` | 1,704 us | 45.8 us | 3,090 MB | 810 us | 3,195 MB | 2,650 ms |

- Keep `GOGC=100`. A value of 50 saves 10% RSS after a busy period, but costs 29%
  more CPU in a mass reconnect.
- Set `GOMEMLIMIT` as a safety net only, about 20% above the peak you see in a
  mass reconnect. For this fleet that is about 4,000 MiB. This value follows from
  the peak and was not tested. A limit below the peak doubled the storm CPU and
  brought the bots back 23% later.
- Leave the container at least 10% more memory than `GOMEMLIMIT`.

**Risks:**

- All tests used a synthetic gateway. Real guilds, real traffic and real
  networks differ.
- TLS resumption against Discord's real edge is unproven. If the edge refuses a
  ticket, the client does a full handshake as before. The saving is then gone,
  but nothing breaks.
- A resumed TLS session does not check the certificate chain again. That is how
  resumption works in Go. The first connection to a host is always checked.
- The gateway URL is kept until a dial to it fails. Sessions with their own REST
  client or a changed `EndpointGateway` still ask for themselves.

## Next steps, ranked by expected gain per effort

1. Run one real process with the new version and compare. This is the only way to
   prove TLS resumption, and it needs no new code.
2. Tell bot owners about `State` settings they do not need. Cached data is 79% of
   the remaining heap, so a bot that never reads presences or emojis can save more
   than any further change to the library.
3. Update voice states without copying the guild. Members and presences already
   do that. `VOICE_STATE_UPDATE` fell only 20.6% here, the least of all events.
4. Spread mass reconnects at the platform level. That lowers the storm peak
   without delaying a single dropped bot.
5. Smaller cached structs. This could bring 5a to its goal, but it breaks the API,
   so it belongs in a new major version.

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
the one in `baseline/`. One pass takes about three minutes. Every suite
runs in its own process. The data seed is 20261223, so every run sees the same
guilds and events.

| Suite | What it does |
| --- | --- |
| small12, small50 | 1,000 bots with one guild of 12 or 50 channels. Open, idle, then drop and reconnect all. |
| records | small12 with full size TLS records. |
| guild | Heap per cached guild with 12, 50 and 150 channels, before and after reads. |
| events_plain, events_handled | 100 bots, bursts of 60,000 events per type, without and with a handler. |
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

Raw results are in `baseline/` and `final/`. The harness was corrected after
review, so both sides were measured again with the corrected version.

## Review and checks

GPT 6.3 Astra reviewed every pull request: one pass for simplicity, one for
correctness each, and one more pass over the fixes. That last pass found three
more problems. They are fixed and tested, but the review limit was reached, so
those last fixes were not reviewed again: `1bfd07a` in [#512](https://github.com/0x00-sys/discordgo/pull/512) and
`9916354` and `15fc14b` in [#509](https://github.com/0x00-sys/discordgo/pull/509). Each pull request lists its findings.

The repo gate passed on the merged commit `66c24db` with Go 1.26.1: 13 of 13
checks and 951 of 951 tests. Each pull request lists the gate results for its
own head with Go 1.25.0, 1.26.1 and 1.27.3.

## All fleet metrics

| Metric | Baseline runs | Median | Noise | Final runs | Median | Spread | Change |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `linux/small12/open_cpu_us` | 855 / 875 / 894 | 875 | 4.4% | 631 / 642 / 639 | 639 | 1.6% | -27.0% |
| `linux/small12/idle_heap` | 58,867 / 58,822 / 58,825 | 58,825 | 0.1% | 38,611 / 38,576 / 38,616 | 38,611 | 0.1% | -34.4% |
| `linux/small12/idle_stack` | 12,845 / 12,911 / 12,911 | 12,911 | 0.5% | 4,456 / 4,456 / 4,620 | 4,456 | 3.7% | -65.5% |
| `linux/small12/idle_total` | 71,712 / 71,733 / 71,736 | 71,733 | 0.0% | 43,067 / 43,033 / 43,237 | 43,067 | 0.5% | -40.0% |
| `linux/small12/idle_goroutines` | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -50.0% |
| `linux/small12/idle_rss` | 93,397 / 91,001 / 92,172 | 92,172 | 2.6% | 61,268 / 63,111 / 61,448 | 61,448 | 3.0% | -33.3% |
| `linux/small12/reconnect_cpu_us` | 783 / 755 / 719 | 755 | 8.5% | 627 / 575 / 660 | 627 | 13.6% | -16.9% |
| `linux/small12/reconnect_bytes` | 103,761 / 104,124 / 104,079 | 104,079 | 0.3% | 108,295 / 106,474 / 106,934 | 106,934 | 1.7% | +2.7% |
| `linux/small12/reconnect_back_ms` | 1,579 / 1,580 / 1,564 | 1,579 | 1.0% | 1,553 / 1,560 / 1,553 | 1,553 | 0.5% | -1.7% |
| `linux/small12/reconnect_peak_handshakes` | 327 / 522 / 339 | 339 | 57.5% | 661 / 642 / 579 | 642 | 12.8% | +89.4% |
| `linux/small12/reconnect_peak_rss_mb` | 184 / 197 / 185 | 185 | 7.5% | 164 / 162 / 167 | 164 | 3.3% | -11.7% |
| `linux/small12/reconnect_peak_ratio` | 1.67 / 1.84 / 1.71 | 1.71 | 9.9% | 2.10 / 2.03 / 2.15 | 2.10 | 5.4% | +23.0% |
| `linux/small50/open_cpu_us` | 1,115 / 1,084 / 1,086 | 1,086 | 2.8% | 830 / 781 / 810 | 810 | 6.0% | -25.4% |
| `linux/small50/idle_total` | 111,215 / 111,438 / 111,232 | 111,232 | 0.2% | 70,377 / 70,262 / 70,189 | 70,262 | 0.3% | -36.8% |
| `linux/small50/reconnect_cpu_us` | 815 / 781 / 813 | 813 | 4.2% | 657 / 589 / 579 | 589 | 13.2% | -27.5% |
| `linux/small50/reconnect_peak_handshakes` | 812 / 453 / 590 | 590 | 60.8% | 550 / 515 / 607 | 550 | 16.7% | -6.8% |
| `linux/small50/reconnect_peak_rss_mb` | 266 / 249 / 248 | 249 | 7.1% | 213 / 204 / 219 | 213 | 6.9% | -14.3% |
| `linux/small50/reconnect_peak_ratio` | 1.68 / 1.64 / 1.63 | 1.64 | 3.4% | 1.82 / 1.88 / 1.94 | 1.88 | 6.6% | +14.7% |
| `linux/records/open_cpu_us` | 842 / 866 / 883 | 866 | 4.8% | 624 / 639 / 616 | 624 | 3.7% | -28.0% |
| `linux/records/idle_total` | 71,803 / 71,841 / 71,804 | 71,804 | 0.1% | 42,963 / 43,244 / 43,181 | 43,181 | 0.7% | -39.9% |
| `linux/records/reconnect_cpu_us` | 783 / 773 / 773 | 773 | 1.4% | 648 / 650 / 675 | 650 | 4.2% | -15.9% |
| `linux/records/reconnect_bytes` | 104,080 / 104,634 / 104,994 | 104,634 | 0.9% | 106,288 / 107,112 / 106,514 | 106,514 | 0.8% | +1.8% |
| `linux/records/reconnect_peak_handshakes` | 723 / 469 / 871 | 723 | 55.6% | 640 / 669 / 617 | 640 | 8.1% | -11.5% |
| `linux/records/reconnect_peak_rss_mb` | 197 / 191 / 198 | 197 | 3.4% | 162 / 160 / 160 | 160 | 1.1% | -18.7% |
| `linux/records/reconnect_peak_ratio` | 1.82 / 1.79 / 1.80 | 1.80 | 1.6% | 2.01 / 2.09 / 2.01 | 2.01 | 4.0% | +11.8% |
| `linux/guild/ch12_json` | 18,614 / 18,614 / 18,614 | 18,614 | 0.0% | 18,614 / 18,614 / 18,614 | 18,614 | 0.0% | +0.0% |
| `linux/guild/ch12_cached` | 29,630 / 29,630 / 29,640 | 29,630 | 0.0% | 23,256 / 23,256 / 23,256 | 23,256 | 0.0% | -21.5% |
| `linux/guild/ch12_read` | 37,819 / 37,819 / 37,830 | 37,819 | 0.0% | 26,680 / 26,680 / 26,680 | 26,680 | 0.0% | -29.5% |
| `linux/guild/ch50_json` | 30,445 / 30,445 / 30,445 | 30,445 | 0.0% | 30,445 / 30,445 / 30,445 | 30,445 | 0.0% | +0.0% |
| `linux/guild/ch50_cached` | 68,477 / 68,477 / 68,477 | 68,477 | 0.0% | 49,642 / 49,642 / 49,642 | 49,642 | 0.0% | -27.5% |
| `linux/guild/ch50_read` | 89,316 / 89,316 / 89,316 | 89,316 | 0.0% | 56,522 / 56,522 / 56,522 | 56,522 | 0.0% | -36.7% |
| `linux/guild/ch150_json` | 61,610 / 61,610 / 61,610 | 61,610 | 0.0% | 61,610 / 61,610 / 61,610 | 61,610 | 0.0% | +0.0% |
| `linux/guild/ch150_cached` | 151,822 / 151,821 / 151,821 | 151,821 | 0.0% | 120,953 / 120,952 / 120,953 | 120,953 | 0.0% | -20.3% |
| `linux/guild/ch150_read` | 184,876 / 184,876 / 184,875 | 184,876 | 0.0% | 135,385 / 135,385 / 135,385 | 135,385 | 0.0% | -26.8% |
| `linux/events_plain/message_create_cpu_us` | 42.5 / 44.1 / 42.9 | 42.9 | 3.8% | 9.13 / 9.57 / 9.43 | 9.43 | 4.7% | -78.0% |
| `linux/events_plain/message_create_bytes` | 6,570 / 6,538 / 6,543 | 6,543 | 0.5% | 1,389 / 1,385 / 1,401 | 1,389 | 1.2% | -78.8% |
| `linux/events_plain/message_create_allocs` | 63.5 / 63.4 / 63.4 | 63.4 | 0.0% | 10.6 / 10.6 / 10.6 | 10.6 | 0.5% | -83.3% |
| `linux/events_plain/presence_update_cpu_us` | 22.8 / 21.9 / 23.5 | 22.8 | 7.0% | 12.5 / 11.9 / 11.9 | 11.9 | 4.6% | -47.5% |
| `linux/events_plain/presence_update_bytes` | 5,215 / 5,204 / 5,195 | 5,204 | 0.4% | 2,481 / 2,472 / 2,474 | 2,474 | 0.4% | -52.5% |
| `linux/events_plain/presence_update_allocs` | 56.8 / 56.8 / 56.8 | 56.8 | 0.0% | 30.9 / 30.9 / 30.9 | 30.9 | 0.2% | -45.6% |
| `linux/events_plain/typing_start_cpu_us` | 12.2 / 11.4 / 11.7 | 11.7 | 7.4% | 6.10 / 5.96 / 6.28 | 6.10 | 5.2% | -47.7% |
| `linux/events_plain/typing_start_bytes` | 1,119 / 1,127 / 1,126 | 1,126 | 0.7% | 108 / 105 / 113 | 108 | 6.9% | -90.4% |
| `linux/events_plain/typing_start_allocs` | 12.3 / 12.3 / 12.3 | 12.3 | 0.2% | 3.26 / 3.25 / 3.28 | 3.26 | 1.1% | -73.5% |
| `linux/events_plain/voice_state_update_cpu_us` | 26.2 / 26.6 / 27.1 | 26.6 | 3.2% | 21.1 / 21.3 / 21.1 | 21.1 | 0.9% | -20.6% |
| `linux/events_plain/voice_state_update_bytes` | 3,927 / 3,927 / 3,926 | 3,927 | 0.0% | 2,730 / 2,735 / 2,737 | 2,735 | 0.2% | -30.3% |
| `linux/events_plain/voice_state_update_allocs` | 44.6 / 44.6 / 44.6 | 44.6 | 0.1% | 35.7 / 35.6 / 35.7 | 35.7 | 0.2% | -20.0% |
| `linux/events_plain/message_reaction_add_cpu_us` | 25.3 / 24.9 / 26.0 | 25.3 | 4.3% | 7.07 / 7.10 / 7.32 | 7.10 | 3.4% | -71.9% |
| `linux/events_plain/message_reaction_add_bytes` | 3,236 / 3,241 / 3,240 | 3,240 | 0.1% | 111 / 110 / 112 | 111 | 1.4% | -96.6% |
| `linux/events_plain/message_reaction_add_allocs` | 46.3 / 46.4 / 46.4 | 46.4 | 0.1% | 3.51 / 3.50 / 3.53 | 3.51 | 0.9% | -92.4% |
| `linux/events_plain/message_update_cpu_us` | 54.3 / 53.4 / 54.6 | 54.3 | 2.3% | 7.95 / 7.72 / 7.83 | 7.83 | 2.9% | -85.6% |
| `linux/events_plain/message_update_bytes` | 9,510 / 9,521 / 9,520 | 9,520 | 0.1% | 147 / 164 / 152 | 152 | 10.9% | -98.4% |
| `linux/events_plain/message_update_allocs` | 136 / 136 / 136 | 136 | 0.0% | 4.66 / 4.65 / 4.65 | 4.65 | 0.3% | -96.6% |
| `linux/events_plain/guild_member_update_cpu_us` | 31.6 / 31.3 / 29.5 | 31.3 | 6.7% | 14.8 / 14.5 / 13.9 | 14.5 | 6.1% | -53.6% |
| `linux/events_plain/guild_member_update_bytes` | 4,787 / 4,797 / 4,797 | 4,797 | 0.2% | 2,381 / 2,361 / 2,392 | 2,381 | 1.3% | -50.4% |
| `linux/events_plain/guild_member_update_allocs` | 51.9 / 52.0 / 51.9 | 51.9 | 0.1% | 28.1 / 28.0 / 28.0 | 28.0 | 0.1% | -46.0% |
| `linux/events_plain/interaction_create_cpu_us` | 21.7 / 20.8 / 20.5 | 20.8 | 6.0% | 9.24 / 9.07 / 9.36 | 9.24 | 3.2% | -55.6% |
| `linux/events_plain/interaction_create_bytes` | 2,373 / 2,356 / 2,392 | 2,373 | 1.5% | 202 / 201 / 200 | 201 | 1.0% | -91.5% |
| `linux/events_plain/interaction_create_allocs` | 16.2 / 16.1 / 16.1 | 16.1 | 0.1% | 6.16 / 6.15 / 6.16 | 6.16 | 0.2% | -61.9% |
| `linux/events_handled/message_create_cpu_us` | 43.5 / 42.1 / 44.1 | 43.5 | 4.5% | 20.4 / 20.7 / 20.2 | 20.4 | 2.6% | -53.1% |
| `linux/events_handled/message_create_bytes` | 6,594 / 6,604 / 6,576 | 6,594 | 0.4% | 3,516 / 3,526 / 3,516 | 3,516 | 0.3% | -46.7% |
| `linux/events_handled/message_create_allocs` | 64.5 / 64.5 / 64.5 | 64.5 | 0.0% | 39.5 / 39.5 / 39.5 | 39.5 | 0.1% | -38.7% |
| `linux/events_handled/presence_update_cpu_us` | 23.4 / 23.9 / 23.3 | 23.4 | 2.3% | 13.5 / 13.1 / 13.0 | 13.1 | 4.2% | -44.2% |
| `linux/events_handled/presence_update_bytes` | 5,252 / 5,275 / 5,252 | 5,252 | 0.4% | 2,518 / 2,511 / 2,511 | 2,511 | 0.3% | -52.2% |
| `linux/events_handled/presence_update_allocs` | 57.8 / 57.8 / 57.8 | 57.8 | 0.0% | 32.0 / 31.9 / 31.9 | 31.9 | 0.3% | -44.8% |
| `linux/mixed/open_cpu_us` | 2,491 / 2,347 / 2,336 | 2,347 | 6.6% | 1,759 / 1,722 / 1,707 | 1,722 | 3.0% | -26.6% |
| `linux/mixed/open_bytes` | 446,993 / 446,661 / 446,346 | 446,661 | 0.1% | 316,823 / 316,987 / 317,012 | 316,987 | 0.1% | -29.0% |
| `linux/mixed/open_allocs` | 4,346 / 4,346 / 4,345 | 4,346 | 0.0% | 4,154 / 4,154 / 4,154 | 4,154 | 0.0% | -4.4% |
| `linux/mixed/open_wall_ms` | 4,415 / 4,141 / 4,157 | 4,157 | 6.6% | 3,429 / 3,407 / 3,444 | 3,429 | 1.1% | -17.5% |
| `linux/mixed/open_gateway_calls` | 10,000 / 10,000 / 10,000 | 10,000 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -100.0% |
| `linux/mixed/open_rss_mb` | 2,792 / 2,958 / 2,796 | 2,796 | 6.0% | 2,022 / 2,139 / 2,142 | 2,139 | 5.6% | -23.5% |
| `linux/mixed/open_peak_rss_mb` | 2,792 / 2,958 / 2,796 | 2,796 | 6.0% | 2,022 / 2,139 / 2,142 | 2,139 | 5.6% | -23.5% |
| `linux/mixed/settled_rss_mb` | 2,466 / 2,496 / 2,472 | 2,472 | 1.2% | 1,964 / 2,012 / 2,020 | 2,012 | 2.8% | -18.6% |
| `linux/mixed/idle_heap` | 195,544 / 195,537 / 195,549 | 195,544 | 0.0% | 157,839 / 157,833 / 157,852 | 157,839 | 0.0% | -19.3% |
| `linux/mixed/idle_stack` | 12,383 / 12,373 / 12,383 | 12,383 | 0.1% | 4,162 / 4,165 / 4,152 | 4,162 | 0.3% | -66.4% |
| `linux/mixed/idle_total` | 207,927 / 207,911 / 207,932 | 207,927 | 0.0% | 162,000 / 161,998 / 162,004 | 162,000 | 0.0% | -22.1% |
| `linux/mixed/idle_goroutines` | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -50.0% |
| `linux/mixed/idle_rss` | 245,370 / 248,386 / 246,010 | 246,010 | 1.2% | 195,110 / 199,925 / 200,747 | 199,925 | 2.8% | -18.7% |
| `linux/mixed/replay_cpu_us` | 66.9 / 68.5 / 67.3 | 67.3 | 2.3% | 45.3 / 44.5 / 43.1 | 44.5 | 4.8% | -33.9% |
| `linux/mixed/replay_bytes` | 5,065 / 5,065 / 5,065 | 5,065 | 0.0% | 2,155 / 2,155 / 2,155 | 2,155 | 0.0% | -57.5% |
| `linux/mixed/replay_allocs` | 56.4 / 56.5 / 56.5 | 56.5 | 0.0% | 25.0 / 25.0 / 25.0 | 25.0 | 0.0% | -55.7% |
| `linux/mixed/replay_p50_us` | 262 / 265 / 258 | 262 | 2.5% | 245 / 226 / 216 | 226 | 12.7% | -13.9% |
| `linux/mixed/replay_p99_us` | 8,357 / 6,436 / 5,062 | 6,436 | 51.2% | 4,493 / 4,289 / 3,764 | 4,289 | 17.0% | -33.4% |
| `linux/mixed/replay_rss_mb` | 4,509 / 4,516 / 4,518 | 4,516 | 0.2% | 3,121 / 3,136 / 3,143 | 3,136 | 0.7% | -30.6% |
| `linux/mixed/replay_settled_rss_mb` | 3,169 / 3,177 / 3,177 | 3,177 | 0.3% | 2,555 / 2,565 / 2,573 | 2,565 | 0.7% | -19.3% |
| `linux/mixed/storm_cpu_us` | 619 / 598 / 623 | 619 | 4.1% | 421 / 416 / 426 | 421 | 2.2% | -32.0% |
| `linux/mixed/storm_bytes` | 131,610 / 131,681 / 131,623 | 131,623 | 0.1% | 123,611 / 123,758 / 123,576 | 123,611 | 0.1% | -6.1% |
| `linux/mixed/storm_allocs` | 1,079 / 1,079 / 1,079 | 1,079 | 0.0% | 1,067 / 1,068 / 1,068 | 1,068 | 0.0% | -1.1% |
| `linux/mixed/storm_back_ms` | 2,249 / 2,337 / 2,216 | 2,249 | 5.4% | 2,126 / 2,131 / 2,148 | 2,131 | 1.0% | -5.3% |
| `linux/mixed/storm_gateway_calls` | 0 / 0 / 0 | 0 | 0.0% | 0 / 0 / 0 | 0 | 0.0% | n/a |
| `linux/mixed/storm_identifies` | 1,000 / 1,000 / 1,000 | 1,000 | 0.0% | 1,000 / 1,000 / 1,000 | 1,000 | 0.0% | +0.0% |
| `linux/mixed/storm_resumes` | 9,000 / 9,000 / 9,000 | 9,000 | 0.0% | 9,000 / 9,000 / 9,000 | 9,000 | 0.0% | +0.0% |
| `linux/mixed/storm_peak_handshakes` | 2,956 / 7,270 / 4,985 | 4,985 | 86.5% | 5,952 / 7,111 / 5,794 | 5,952 | 22.1% | +19.4% |
| `linux/mixed/storm_peak_rss_mb` | 4,183 / 4,194 / 4,195 | 4,194 | 0.3% | 3,532 / 3,574 / 3,546 | 3,546 | 1.2% | -15.5% |
| `linux/mixed/storm_peak_ratio` | 1.32 / 1.32 / 1.32 | 1.32 | 0.0% | 1.38 / 1.39 / 1.38 | 1.38 | 1.1% | +4.7% |
| `linux/mixed/storm_settled_rss_mb` | 3,283 / 3,282 / 3,288 | 3,283 | 0.2% | 2,694 / 2,682 / 2,688 | 2,688 | 0.4% | -18.1% |
| `linux/wide/open_cpu_us` | 850 / 841 / 815 | 841 | 4.1% | 777 / 774 / 790 | 777 | 2.0% | -7.6% |
| `linux/wide/open_bytes` | 166,276 / 166,265 / 166,239 | 166,265 | 0.0% | 135,282 / 135,301 / 135,275 | 135,282 | 0.0% | -18.6% |
| `linux/wide/open_allocs` | 1,422 / 1,422 / 1,422 | 1,422 | 0.0% | 1,314 / 1,314 / 1,314 | 1,314 | 0.0% | -7.5% |
| `linux/wide/settled_rss_mb` | 2,185 / 2,162 / 2,191 | 2,185 | 1.3% | 1,381 / 1,387 / 1,434 | 1,387 | 3.8% | -36.5% |
| `linux/wide/idle_heap` | 58,737 / 58,740 / 58,743 | 58,740 | 0.0% | 38,487 / 38,521 / 38,505 | 38,505 | 0.1% | -34.4% |
| `linux/wide/idle_stack` | 12,314 / 12,310 / 12,317 | 12,314 | 0.1% | 4,134 / 4,154 / 4,156 | 4,154 | 0.5% | -66.3% |
| `linux/wide/idle_total` | 71,052 / 71,050 / 71,060 | 71,052 | 0.0% | 42,621 / 42,675 / 42,661 | 42,661 | 0.1% | -40.0% |
| `linux/wide/idle_goroutines` | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -50.0% |
| `linux/wide/idle_rss` | 86,751 / 85,809 / 86,976 | 86,751 | 1.3% | 54,540 / 54,806 / 56,669 | 54,806 | 3.9% | -36.8% |
| `linux/wide/beat_cpu_us` | 107 / 108 / 107 | 107 | 1.2% | 102 / 98.6 / 101 | 101 | 3.1% | -5.4% |
| `linux/wide/beats_missed` | 0 / 0 / 0 | 0 | 0.0% | 0 / 0 / 0 | 0 | 0.0% | n/a |
| `linux/wide/beats_min` | 6.00 / 6.00 / 6.00 | 6.00 | 0.0% | 6.00 / 6.00 / 6.00 | 6.00 | 0.0% | +0.0% |
| `linux/wide/reconnects` | 0 / 0 / 0 | 0 | 0.0% | 0 / 0 / 0 | 0 | 0.0% | n/a |
| `linux/wide/connected` | 25,000 / 25,000 / 25,000 | 25,000 | 0.0% | 25,000 / 25,000 / 25,000 | 25,000 | 0.0% | +0.0% |

## All guard metrics

| Metric | Baseline runs | Median | Noise | Final runs | Median | Spread | Change |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `linux/solo/open_p50_us` | 6,768 / 5,987 / 6,593 | 6,593 | 11.8% | 6,046 / 6,149 / 6,690 | 6,149 | 10.5% | -6.7% |
| `linux/solo/open_p90_us` | 9,734 / 9,221 / 9,136 | 9,221 | 6.5% | 8,712 / 7,787 / 9,534 | 8,712 | 20.1% | -5.5% |
| `linux/solo/paced_cpu_us` | 266 / 274 / 269 | 269 | 3.0% | 177 / 176 / 182 | 177 | 3.0% | -34.0% |
| `linux/solo/paced_bytes` | 7,172 / 7,089 / 7,063 | 7,089 | 1.5% | 3,685 / 3,822 / 3,737 | 3,737 | 3.6% | -47.3% |
| `linux/solo/paced_allocs` | 64.9 / 64.9 / 64.9 | 64.9 | 0.0% | 39.8 / 39.9 / 39.8 | 39.8 | 0.1% | -38.6% |
| `linux/solo/paced_p50_us` | 639 / 686 / 672 | 672 | 7.0% | 409 / 401 / 414 | 409 | 3.3% | -39.1% |
| `linux/solo/paced_p99_us` | 3,787 / 3,784 / 4,101 | 3,787 | 8.4% | 2,520 / 2,250 / 2,501 | 2,501 | 10.8% | -34.0% |
| `linux/solo/drop_p50_us` | 981 / 1,049 / 1,172 | 1,049 | 18.2% | 917 / 1,012 / 997 | 997 | 9.5% | -5.0% |
| `linux/solo/drop_p90_us` | 2,769 / 3,011 / 3,052 | 3,011 | 9.4% | 3,721 / 2,701 / 2,211 | 2,701 | 55.9% | -10.3% |
| `host/solo/open_p50_us` | 3,502 / 3,490 / 3,461 | 3,490 | 1.2% | 3,459 / 3,438 / 3,410 | 3,438 | 1.4% | -1.5% |
| `host/solo/open_p90_us` | 3,753 / 3,865 / 3,729 | 3,753 | 3.6% | 3,905 / 3,784 / 3,829 | 3,829 | 3.2% | +2.0% |
| `host/solo/paced_cpu_us` | 285 / 300 / 238 | 285 | 21.8% | 249 / 247 / 245 | 247 | 1.6% | -13.3% |
| `host/solo/paced_bytes` | 6,947 / 6,898 / 6,866 | 6,898 | 1.2% | 3,652 / 3,678 / 3,665 | 3,665 | 0.7% | -46.9% |
| `host/solo/paced_allocs` | 65.3 / 65.3 / 65.3 | 65.3 | 0.0% | 40.3 / 40.3 / 40.3 | 40.3 | 0.0% | -38.4% |
| `host/solo/paced_p50_us` | 327 / 337 / 275 | 327 | 19.0% | 302 / 297 / 296 | 297 | 2.0% | -9.2% |
| `host/solo/paced_p99_us` | 1,736 / 1,708 / 1,259 | 1,708 | 27.9% | 1,806 / 1,518 / 1,596 | 1,596 | 18.0% | -6.6% |
| `host/solo/drop_p50_us` | 1,145 / 1,121 / 1,013 | 1,121 | 11.8% | 1,069 / 1,156 / 1,152 | 1,152 | 7.6% | +2.8% |
| `host/solo/drop_p90_us` | 1,723 / 1,830 / 1,908 | 1,830 | 10.1% | 1,544 / 1,763 / 1,814 | 1,763 | 15.3% | -3.7% |
| `bench/StateContentionPaced5k/ns/op` | 1,035,861,792 / 1,042,242,291 / 1,073,939,833 | 1,042,242,291 | 3.7% | 1,023,425,000 / 1,039,858,042 / 1,030,345,917 | 1,030,345,917 | 1.6% | -1.1% |
| `bench/StateContentionPaced5k/read-p50-ns` | 125 / 125 / 125 | 125 | 0.0% | 125 / 125 / 125 | 125 | 0.0% | +0.0% |
| `bench/StateContentionPaced5k/read-p99-ns` | 750 / 750 / 750 | 750 | 0.0% | 750 / 750 / 750 | 750 | 0.0% | +0.0% |
| `bench/StateContentionPaced5k/reads/s` | 56,581,579 / 56,748,700 / 56,088,824 | 56,581,579 | 1.2% | 59,199,076 / 58,980,560 / 58,602,237 | 58,980,560 | 1.0% | +4.2% |
| `bench/StateContentionPaced5k/writes/s` | 4,588 / 4,796 / 4,591 | 4,591 | 4.5% | 4,683 / 4,646 / 4,752 | 4,683 | 2.3% | +2.0% |
| `bench/StateContentionPaced5k/B/op` | 414,515,184 / 432,060,256 / 434,621,840 | 432,060,256 | 4.7% | 429,979,216 / 430,940,968 / 432,259,048 | 430,940,968 | 0.5% | -0.3% |
| `bench/StateContentionPaced5k/allocs/op` | 46,938 / 48,985 / 48,593 | 48,593 | 4.2% | 67,226 / 67,535 / 68,242 | 67,535 | 1.5% | +39.0% |
| `bench/StateContentionMaxWriter/ns/op` | 1,055,278,167 / 1,042,728,666 / 1,020,509,458 | 1,042,728,666 | 3.3% | 1,022,661,125 / 1,021,084,084 / 1,022,199,417 | 1,022,199,417 | 0.2% | -2.0% |
| `bench/StateContentionMaxWriter/read-p50-ns` | 125 / 125 / 125 | 125 | 0.0% | 125 / 125 / 125 | 125 | 0.0% | +0.0% |
| `bench/StateContentionMaxWriter/read-p99-ns` | 792 / 833 / 833 | 833 | 4.9% | 833 / 833 / 834 | 833 | 0.1% | +0.0% |
| `bench/StateContentionMaxWriter/reads/s` | 53,954,986 / 49,237,108 / 52,282,385 | 52,282,385 | 9.0% | 53,609,477 / 52,403,805 / 50,867,067 | 52,403,805 | 5.2% | +0.2% |
| `bench/StateContentionMaxWriter/writes/s` | 17,318 / 44,252 / 34,772 | 34,772 | 77.5% | 47,539 / 45,682 / 52,826 | 47,539 | 15.0% | +36.7% |
| `bench/StateContentionMaxWriter/B/op` | 667,089,952 / 1,067,358,912 / 924,084,232 | 924,084,232 | 43.3% | 1,000,951,160 / 937,797,016 / 1,053,742,608 | 1,000,951,160 | 11.6% | +8.3% |
| `bench/StateContentionMaxWriter/allocs/op` | 144,495 / 329,702 / 259,546 | 259,546 | 71.4% | 353,420 / 337,542 / 385,392 | 353,420 | 13.5% | +36.2% |
| `bench/StateLargeGuildMemberUpdate/members=10000/ns/op` | 367 / 366 / 369 | 367 | 0.8% | 237 / 236 / 236 | 236 | 0.3% | -35.6% |
| `bench/StateLargeGuildMemberUpdate/members=10000/B/op` | 1,856 / 1,856 / 1,856 | 1,856 | 0.0% | 960 / 960 / 960 | 960 | 0.0% | -48.3% |
| `bench/StateLargeGuildMemberUpdate/members=10000/allocs/op` | 5.00 / 5.00 / 5.00 | 5.00 | 0.0% | 4.00 / 4.00 / 4.00 | 4.00 | 0.0% | -20.0% |
| `bench/StateLargeGuildMemberUpdate/members=100000/ns/op` | 366 / 362 / 369 | 366 | 1.7% | 242 / 240 / 238 | 240 | 1.7% | -34.4% |
| `bench/StateLargeGuildMemberUpdate/members=100000/B/op` | 1,856 / 1,856 / 1,856 | 1,856 | 0.0% | 960 / 960 / 960 | 960 | 0.0% | -48.3% |
| `bench/StateLargeGuildMemberUpdate/members=100000/allocs/op` | 5.00 / 5.00 / 5.00 | 5.00 | 0.0% | 4.00 / 4.00 / 4.00 | 4.00 | 0.0% | -20.0% |
| `bench/StateLargeGuildMemberAdd/members=10000/ns/op` | 277 / 275 / 273 | 275 | 1.4% | 274 / 274 / 276 | 274 | 0.9% | -0.3% |
| `bench/StateLargeGuildMemberAdd/members=10000/B/op` | 1,376 / 1,376 / 1,376 | 1,376 | 0.0% | 1,376 / 1,376 / 1,376 | 1,376 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberAdd/members=10000/allocs/op` | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberAdd/members=100000/ns/op` | 287 / 285 / 286 | 286 | 0.5% | 291 / 288 / 291 | 291 | 1.2% | +1.7% |
| `bench/StateLargeGuildMemberAdd/members=100000/B/op` | 1,376 / 1,376 / 1,376 | 1,376 | 0.0% | 1,376 / 1,376 / 1,376 | 1,376 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberAdd/members=100000/allocs/op` | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberRemove/members=10000/ns/op` | 348 / 350 / 346 | 348 | 1.3% | 349 / 349 / 350 | 349 | 0.3% | +0.5% |
| `bench/StateLargeGuildMemberRemove/members=10000/B/op` | 1,088 / 1,088 / 1,088 | 1,088 | 0.0% | 1,088 / 1,088 / 1,088 | 1,088 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberRemove/members=10000/allocs/op` | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberRemove/members=100000/ns/op` | 360 / 360 / 354 | 360 | 1.6% | 356 / 357 / 357 | 357 | 0.4% | -0.9% |
| `bench/StateLargeGuildMemberRemove/members=100000/B/op` | 1,088 / 1,088 / 1,088 | 1,088 | 0.0% | 1,088 / 1,088 / 1,088 | 1,088 | 0.0% | +0.0% |
| `bench/StateLargeGuildMemberRemove/members=100000/allocs/op` | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | +0.0% |
| `bench/StateLargeGuildPresenceUpdate/members=10000/ns/op` | 283 / 280 / 277 | 280 | 2.1% | 161 / 161 / 161 | 161 | 0.4% | -42.5% |
| `bench/StateLargeGuildPresenceUpdate/members=10000/B/op` | 1,296 / 1,296 / 1,296 | 1,296 | 0.0% | 400 / 400 / 400 | 400 | 0.0% | -69.1% |
| `bench/StateLargeGuildPresenceUpdate/members=10000/allocs/op` | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -33.3% |
| `bench/StateLargeGuildPresenceUpdate/members=100000/ns/op` | 286 / 286 / 286 | 286 | 0.1% | 174 / 175 / 173 | 174 | 0.8% | -39.3% |
| `bench/StateLargeGuildPresenceUpdate/members=100000/B/op` | 1,296 / 1,296 / 1,296 | 1,296 | 0.0% | 400 / 400 / 400 | 400 | 0.0% | -69.1% |
| `bench/StateLargeGuildPresenceUpdate/members=100000/allocs/op` | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -33.3% |
| `bench/RequestWithBucketID/ns/op` | 1,907 / 1,904 / 1,927 | 1,907 | 1.2% | 1,911 / 1,951 / 1,914 | 1,914 | 2.1% | +0.4% |
| `bench/RequestWithBucketID/B/op` | 3,660 / 3,660 / 3,660 | 3,660 | 0.0% | 3,660 / 3,660 / 3,660 | 3,660 | 0.0% | +0.0% |
| `bench/RequestWithBucketID/allocs/op` | 38.0 / 38.0 / 38.0 | 38.0 | 0.0% | 38.0 / 38.0 / 38.0 | 38.0 | 0.0% | +0.0% |
| `bench/DialWebsocketIdleHeap/ns/op` | 114,713,142 / 114,160,338 / 115,098,642 | 114,713,142 | 0.8% | 114,684,512 / 116,071,908 / 115,679,654 | 115,679,654 | 1.2% | +0.8% |
| `bench/DialWebsocketIdleHeap/heap-B/conn` | 17,658 / 17,663 / 17,644 | 17,658 | 0.1% | 17,618 / 17,674 / 17,673 | 17,673 | 0.3% | +0.1% |
| `bench/DialWebsocketIdleHeap/B/op` | 5,125,764 / 5,134,134 / 5,124,802 | 5,125,764 | 0.2% | 5,132,088 / 5,125,126 / 5,129,433 | 5,129,433 | 0.1% | +0.1% |
| `bench/DialWebsocketIdleHeap/allocs/op` | 22,413 / 22,406 / 22,409 | 22,409 | 0.0% | 22,391 / 22,402 / 22,427 | 22,402 | 0.2% | -0.0% |
| `bench/GatewayListen/small/ns/op` | 2,059 / 2,075 / 2,127 | 2,075 | 3.3% | 2,473 / 2,434 / 2,511 | 2,473 | 3.1% | +19.2% |
| `bench/GatewayListen/small/MB/s` | 77.2 / 76.6 / 74.8 | 76.6 | 3.2% | 64.3 / 65.3 / 63.3 | 64.3 | 3.1% | -16.1% |
| `bench/GatewayListen/small/B/op` | 472 / 472 / 472 | 472 | 0.0% | 88.0 / 88.0 / 88.0 | 88.0 | 0.0% | -81.4% |
| `bench/GatewayListen/small/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayListen/32KiB/ns/op` | 117,640 / 117,223 / 117,134 | 117,223 | 0.4% | 6,094 / 6,143 / 5,983 | 6,094 | 2.6% | -94.8% |
| `bench/GatewayListen/32KiB/MB/s` | 280 / 281 / 281 | 281 | 0.4% | 5,406 / 5,362 / 5,505 | 5,406 | 2.7% | +1823.7% |
| `bench/GatewayListen/32KiB/B/op` | 41,341 / 41,341 / 41,381 | 41,341 | 0.1% | 90.0 / 90.0 / 91.0 | 90.0 | 1.1% | -99.8% |
| `bench/GatewayListen/32KiB/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayListen/members_chunk/ns/op` | 192,432 / 191,482 / 192,458 | 192,432 | 0.5% | 24,542 / 24,464 / 24,524 | 24,524 | 0.3% | -87.3% |
| `bench/GatewayListen/members_chunk/MB/s` | 246 / 248 / 246 | 246 | 0.5% | 1,932 / 1,938 / 1,934 | 1,934 | 0.3% | +684.7% |
| `bench/GatewayListen/members_chunk/B/op` | 49,651 / 49,651 / 49,650 | 49,651 | 0.0% | 93.0 / 90.0 / 93.0 | 93.0 | 3.2% | -99.8% |
| `bench/GatewayListen/members_chunk/allocs/op` | 12.0 / 12.0 / 12.0 | 12.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -83.3% |
| `bench/GatewayMembersChunkDispatch/text/ns/op` | 185,810 / 186,198 / 185,483 | 185,810 | 0.4% | 21,138 / 21,035 / 21,281 | 21,138 | 1.2% | -88.6% |
| `bench/GatewayMembersChunkDispatch/text/MB/s` | 255 / 255 / 256 | 255 | 0.4% | 2,243 / 2,254 / 2,228 | 2,243 | 1.2% | +779.0% |
| `bench/GatewayMembersChunkDispatch/text/B/op` | 49,592 / 49,592 / 49,592 | 49,592 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -99.8% |
| `bench/GatewayMembersChunkDispatch/text/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.9% |
| `bench/GatewayMembersChunkDispatch/zlib/ns/op` | 215,628 / 214,877 / 214,685 | 214,877 | 0.4% | 53,573 / 53,492 / 53,779 | 53,573 | 0.5% | -75.1% |
| `bench/GatewayMembersChunkDispatch/zlib/MB/s` | 220 / 221 / 221 | 221 | 0.4% | 885 / 886 / 882 | 885 | 0.5% | +301.1% |
| `bench/GatewayMembersChunkDispatch/zlib/B/op` | 50,240 / 50,183 / 50,160 | 50,183 | 0.2% | 49,741 / 49,750 / 49,794 | 49,750 | 0.1% | -0.9% |
| `bench/GatewayMembersChunkDispatch/zlib/allocs/op` | 24.0 / 24.0 / 24.0 | 24.0 | 0.0% | 15.0 / 15.0 / 15.0 | 15.0 | 0.0% | -37.5% |
| `bench/GatewayCompressedDispatch/ns/op` | 3,561 / 3,599 / 3,594 | 3,594 | 1.1% | 2,636 / 2,642 / 2,623 | 2,636 | 0.7% | -26.7% |
| `bench/GatewayCompressedDispatch/B/op` | 524 / 523 / 523 | 523 | 0.2% | 229 / 228 / 228 | 228 | 0.4% | -56.4% |
| `bench/GatewayCompressedDispatch/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | -72.7% |
| `bench/GatewayTextDispatch/ns/op` | 1,111 / 1,121 / 1,112 | 1,112 | 0.9% | 180 / 181 / 180 | 180 | 0.5% | -83.8% |
| `bench/GatewayTextDispatch/B/op` | 512 / 512 / 512 | 512 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -84.4% |
| `bench/GatewayTextDispatch/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.0% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unhandled/ns/op` | 2,880 / 2,879 / 2,868 | 2,879 | 0.4% | 378 / 375 / 378 | 378 | 0.7% | -86.9% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unhandled/B/op` | 1,008 / 1,008 / 1,008 | 1,008 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -92.1% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unhandled/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.9% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unregistered/ns/op` | 2,948 / 2,931 / 2,939 | 2,939 | 0.6% | 381 / 382 / 380 | 381 | 0.4% | -87.0% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unregistered/B/op` | 1,024 / 1,024 / 1,024 | 1,024 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -89.1% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/unregistered/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -81.8% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/handled/ns/op` | 13,732 / 13,750 / 13,629 | 13,732 | 0.9% | 4,537 / 4,530 / 4,513 | 4,530 | 0.5% | -67.0% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/handled/B/op` | 5,560 / 5,560 / 5,560 | 5,560 | 0.0% | 2,770 / 2,770 / 2,770 | 2,770 | 0.0% | -50.2% |
| `bench/GatewayUnconsumedDispatch/state=false/PRESENCE_UPDATE/handled/allocs/op` | 75.0 / 75.0 / 75.0 | 75.0 | 0.0% | 39.0 / 39.0 / 39.0 | 39.0 | 0.0% | -48.0% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unhandled/ns/op` | 2,133 / 2,116 / 2,108 | 2,116 | 1.2% | 272 / 276 / 278 | 276 | 2.1% | -87.0% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unhandled/B/op` | 784 / 784 / 784 | 784 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -89.8% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unhandled/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.0% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unregistered/ns/op` | 2,196 / 2,185 / 2,174 | 2,185 | 1.0% | 281 / 278 / 279 | 279 | 1.0% | -87.2% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unregistered/B/op` | 800 / 800 / 800 | 800 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -86.0% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/unregistered/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/handled/ns/op` | 4,049 / 4,074 / 4,037 | 4,049 | 0.9% | 2,195 / 2,177 / 2,200 | 2,195 | 1.0% | -45.8% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/handled/B/op` | 1,184 / 1,184 / 1,184 | 1,184 | 0.0% | 480 / 480 / 480 | 480 | 0.0% | -59.5% |
| `bench/GatewayUnconsumedDispatch/state=false/TYPING_START/handled/allocs/op` | 20.0 / 20.0 / 20.0 | 20.0 | 0.0% | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | -45.0% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unhandled/ns/op` | 3,198 / 3,213 / 3,219 | 3,213 | 0.7% | 377 / 379 / 377 | 377 | 0.6% | -88.3% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unhandled/B/op` | 1,008 / 1,008 / 1,008 | 1,008 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -92.1% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unhandled/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.0% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unregistered/ns/op` | 3,227 / 3,272 / 3,262 | 3,262 | 1.4% | 376 / 388 / 377 | 377 | 3.1% | -88.4% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unregistered/B/op` | 1,024 / 1,024 / 1,024 | 1,024 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -89.1% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/unregistered/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/handled/ns/op` | 14,083 / 14,123 / 14,166 | 14,123 | 0.6% | 5,251 / 5,292 / 5,224 | 5,251 | 1.3% | -62.8% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/handled/B/op` | 4,477 / 4,477 / 4,477 | 4,477 | 0.0% | 2,690 / 2,690 / 2,690 | 2,690 | 0.0% | -39.9% |
| `bench/GatewayUnconsumedDispatch/state=false/MESSAGE_CREATE/handled/allocs/op` | 55.0 / 55.0 / 55.0 | 55.0 | 0.0% | 31.0 / 31.0 / 31.0 | 31.0 | 0.0% | -43.6% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unhandled/ns/op` | 14,145 / 14,112 / 14,259 | 14,145 | 1.0% | 4,800 / 4,814 / 4,812 | 4,812 | 0.3% | -66.0% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unhandled/B/op` | 6,856 / 6,856 / 6,856 | 6,856 | 0.0% | 3,170 / 3,170 / 3,170 | 3,170 | 0.0% | -53.8% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unhandled/allocs/op` | 78.0 / 78.0 / 78.0 | 78.0 | 0.0% | 41.0 / 41.0 / 41.0 | 41.0 | 0.0% | -47.4% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unregistered/ns/op` | 2,962 / 2,952 / 2,958 | 2,958 | 0.3% | 386 / 388 / 388 | 388 | 0.5% | -86.9% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unregistered/B/op` | 1,024 / 1,024 / 1,024 | 1,024 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -89.1% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/unregistered/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -81.8% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/handled/ns/op` | 14,223 / 14,272 / 14,272 | 14,272 | 0.3% | 4,769 / 4,767 / 4,756 | 4,767 | 0.3% | -66.6% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/handled/B/op` | 6,856 / 6,856 / 6,856 | 6,856 | 0.0% | 3,170 / 3,170 / 3,170 | 3,170 | 0.0% | -53.8% |
| `bench/GatewayUnconsumedDispatch/state=true/PRESENCE_UPDATE/handled/allocs/op` | 78.0 / 78.0 / 78.0 | 78.0 | 0.0% | 41.0 / 41.0 / 41.0 | 41.0 | 0.0% | -47.4% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unhandled/ns/op` | 2,140 / 2,143 / 2,132 | 2,140 | 0.5% | 282 / 284 / 284 | 284 | 0.9% | -86.7% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unhandled/B/op` | 784 / 784 / 784 | 784 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -89.8% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unhandled/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.0% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unregistered/ns/op` | 2,200 / 2,212 / 2,192 | 2,200 | 0.9% | 289 / 284 / 286 | 286 | 1.7% | -87.0% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unregistered/B/op` | 800 / 800 / 800 | 800 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -86.0% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/unregistered/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/handled/ns/op` | 4,075 / 4,075 / 4,100 | 4,075 | 0.6% | 2,208 / 2,196 / 2,218 | 2,208 | 1.0% | -45.8% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/handled/B/op` | 1,184 / 1,184 / 1,184 | 1,184 | 0.0% | 480 / 480 / 480 | 480 | 0.0% | -59.5% |
| `bench/GatewayUnconsumedDispatch/state=true/TYPING_START/handled/allocs/op` | 20.0 / 20.0 / 20.0 | 20.0 | 0.0% | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | -45.0% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unhandled/ns/op` | 14,437 / 14,676 / 14,697 | 14,676 | 1.8% | 1,028 / 1,045 / 1,035 | 1,035 | 1.6% | -92.9% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unhandled/B/op` | 5,880 / 5,880 / 5,880 | 5,880 | 0.0% | 1,248 / 1,248 / 1,248 | 1,248 | 0.0% | -78.8% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unhandled/allocs/op` | 57.0 / 57.0 / 57.0 | 57.0 | 0.0% | 7.00 / 7.00 / 7.00 | 7.00 | 0.0% | -87.7% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unregistered/ns/op` | 3,278 / 3,290 / 3,275 | 3,278 | 0.5% | 386 / 390 / 385 | 386 | 1.3% | -88.2% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unregistered/B/op` | 1,024 / 1,024 / 1,024 | 1,024 | 0.0% | 112 / 112 / 112 | 112 | 0.0% | -89.1% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/unregistered/allocs/op` | 10.0 / 10.0 / 10.0 | 10.0 | 0.0% | 2.00 / 2.00 / 2.00 | 2.00 | 0.0% | -80.0% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/handled/ns/op` | 14,437 / 14,593 / 14,657 | 14,593 | 1.5% | 5,370 / 5,435 / 5,411 | 5,411 | 1.2% | -62.9% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/handled/B/op` | 5,880 / 5,880 / 5,880 | 5,880 | 0.0% | 3,200 / 3,200 / 3,200 | 3,200 | 0.0% | -45.6% |
| `bench/GatewayUnconsumedDispatch/state=true/MESSAGE_CREATE/handled/allocs/op` | 57.0 / 57.0 / 57.0 | 57.0 | 0.0% | 32.0 / 32.0 / 32.0 | 32.0 | 0.0% | -43.9% |
| `bench/GatewayPresenceDispatch/text/ns/op` | 2,422 / 2,413 / 2,417 | 2,417 | 0.4% | 305 / 302 / 306 | 305 | 1.1% | -87.4% |
| `bench/GatewayPresenceDispatch/text/B/op` | 880 / 880 / 880 | 880 | 0.0% | 80.0 / 80.0 / 80.0 | 80.0 | 0.0% | -90.9% |
| `bench/GatewayPresenceDispatch/text/allocs/op` | 11.0 / 11.0 / 11.0 | 11.0 | 0.0% | 1.00 / 1.00 / 1.00 | 1.00 | 0.0% | -90.9% |
| `bench/GatewayPresenceDispatch/zlib/ns/op` | 6,463 / 6,483 / 6,443 | 6,463 | 0.6% | 4,370 / 4,419 / 4,374 | 4,374 | 1.1% | -32.3% |
| `bench/GatewayPresenceDispatch/zlib/B/op` | 898 / 898 / 898 | 898 | 0.0% | 536 / 535 / 536 | 536 | 0.2% | -40.3% |
| `bench/GatewayPresenceDispatch/zlib/allocs/op` | 12.0 / 12.0 / 12.0 | 12.0 | 0.0% | 3.00 / 3.00 / 3.00 | 3.00 | 0.0% | -75.0% |
