#!/bin/bash
# Runs the fleet measurements. From the repo root:
#   run.sh <output folder> [runs]
# Every suite gets its own process. Never run two of these at once.
set -euo pipefail
out=$1 runs=${2:-3}
mkdir -p "$out"
ulimit -n 65536
bin=$(mktemp -d)
go test -c -o "$bin/host.test" .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o "$bin/linux.test" .

linux() {
	docker run --rm --network none --ulimit nofile=65536:65536 -e DISCORDGO_FLEET=1 \
		-v "$bin":/t:ro -w /tmp node:22.23.4-alpine \
		/t/linux.test -test.run "^$1\$" -test.v -test.timeout 10m
}
host() { DISCORDGO_FLEET=1 "$bin/host.test" -test.run "^$1\$" -test.v -test.timeout 10m; }
keep() { # keep <file> <command...>
	local file=$1
	shift
	"$@" >"$bin/log" 2>&1 || { cat "$bin/log"; exit 1; }
	sed -n 's/^FLEET //p' "$bin/log" >>"$out/$file"
}
for file in linux.jsonl host.jsonl bench.txt; do : >"$out/$file"; done
for _ in $(seq "$runs"); do
	for suite in Small12 Small50 Records Guild EventsPlain EventsHandled Solo Mixed Wide; do keep linux.jsonl linux "TestFleet$suite"; done
	for suite in Small12 Small50 Guild EventsPlain EventsHandled Solo; do keep host.jsonl host "TestFleet$suite"; done
	for bench in 'StateContention(Paced5k|MaxWriter)$' 'StateLargeGuild.*/members=(10000|100000)$' \
		'(Gateway.*Dispatch|GatewayListen|DialWebsocketIdleHeap|RequestWithBucketID)$'; do
		"$bin/host.test" -test.run '^$' -test.bench "$bench" -test.benchmem -test.timeout 20m | grep '^Benchmark' >>"$out/bench.txt"
	done
done
linux TestFleetDigest | sed -n 's/^DIGEST //p' >"$out/digest.txt"
rm -r "$bin"
grep -q '^total ' "$out/digest.txt"
cmp "$out/digest.txt" "$(dirname "$0")/baseline/digest.txt"
