#!/usr/bin/env bash
# bench-engines.sh runs every tomo engine through the tomo-labs suite and checks
# the result against a recorded baseline.
#
# The unit tests in pkg/enginetest catch a change to what an engine puts on the
# wire, which is fast and exact but says nothing about whether the engine still
# finishes the work. This script is the other half: it builds the tomo binary
# from the working tree, drops it into the tomo-labs images that already exist
# for each engine, runs the scenarios in throwaway containers, and compares pass
# counts and token use against the recorded baseline for that model.
#
# There are two targets and both drive a real model. zen is the OpenCode Zen
# endpoint, which is what the published tomo-labs numbers use. codex is the
# ChatGPT subscription reached through the lab bridge, which translates the chat
# dialect to the Responses wire the subscription answers. A cheap model and a
# flagship fail an engine in different ways, so an engine that is going to
# replace five of them has to be measured on both.
#
# Usage:
#   scripts/bench-engines.sh                          zen, every engine, every scenario
#   scripts/bench-engines.sh 00-hello                 one scenario
#   scripts/bench-engines.sh --target codex           the ChatGPT subscription
#   scripts/bench-engines.sh --record                 run, then rewrite the baseline
#   scripts/bench-engines.sh --engines tomo,tomo-cx
#   scripts/bench-engines.sh --report-only            re-read the last runs, no sweep
#   scripts/bench-engines.sh --harness                run the same presets on pkg/harness
#
# --harness is the A/B for the harness rewrite. It sets TOMO_HARNESS=1 in the
# injected images, so every engine runs its preset on the one turn loop in
# pkg/harness instead of its own package, with the same binary, the same
# scenarios and the same model. The unit goldens already prove the two put
# identical bytes on the wire; this proves they finish the same work.
#
# Flags:
#   --target zen|codex   which model to run against (default zen)
#   --model NAME         override the target's model
#   --effort E           reasoning effort for codex (default high)
#   --engines LIST       comma separated tomo-labs tool names
#   --record             write the baseline instead of checking it
#   --report-only        skip the sweep and read what is already on disk
#   --publish            let tomo-labs mirror the runs to its public dataset
#   --force              record or compare even when the upstream throttled runs
#   --harness            run the presets on pkg/harness, compared to the same baseline
#
# Environment:
#   TOMO_LABS          path to the tomo-labs checkout (default ../tomo-labs)
#   OPENCODE_API_KEY   required by the zen target
#   BENCH_TOKEN_SLACK  how much token growth passes, in percent (default 10)
#   BENCH_GOARCH       architecture to build the injected binary for
#   BENCH_PORT         port the codex bridge listens on (default 8790)
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
labs="${TOMO_LABS:-$(cd "$repo/.." && pwd)/tomo-labs}"
slack="${BENCH_TOKEN_SLACK:-10}"
port="${BENCH_PORT:-8790}"

engines="tomo,tomo-cx,tomo-oi,tomo-kata"
target="zen"
model=""
effort="high"
scenario=""
record=0
report_only=0
publish=0
force=0
harness=0

while [ $# -gt 0 ]; do
	case "$1" in
	--record) record=1 ;;
	--report-only) report_only=1 ;;
	--publish) publish=1 ;;
	--force) force=1 ;;
	--harness) harness=1 ;;
	--target)
		target="$2"
		shift
		;;
	--target=*) target="${1#--target=}" ;;
	--model)
		model="$2"
		shift
		;;
	--model=*) model="${1#--model=}" ;;
	--effort)
		effort="$2"
		shift
		;;
	--effort=*) effort="${1#--effort=}" ;;
	--engines)
		engines="$2"
		shift
		;;
	--engines=*) engines="${1#--engines=}" ;;
	-h | --help)
		awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
		exit 0
		;;
	-*)
		echo "bench-engines: unknown flag $1" >&2
		exit 2
		;;
	*) scenario="$1" ;;
	esac
	shift
done

for need in jq go; do
	command -v "$need" >/dev/null || {
		echo "bench-engines: $need is required" >&2
		exit 1
	}
done
[ -d "$labs/cmd/lab" ] || {
	echo "bench-engines: no tomo-labs checkout at $labs, set TOMO_LABS" >&2
	exit 1
}

# Each target gets its own model, its own data dir and its own baseline. Mixing
# two models in one data dir would let the report average a flagship run and a
# cheap-model run into a single row, which is not a number about anything.
case "$target" in
zen)
	model="${model:-deepseek-v4-flash-free}"
	upstream="https://opencode.ai/zen"
	;;
codex)
	model="${model:-gpt-5.6-sol}"
	# The bridge runs on the host; the proxy that calls it runs in a container,
	# so the upstream has to be the host as the container sees it.
	upstream="http://host.containers.internal:$port"
	;;
*)
	echo "bench-engines: unknown target $target, expected zen or codex" >&2
	exit 2
	;;
esac

baseline="$repo/bench/$target-$model.json"
export LAB_DATA="${LAB_DATA:-$HOME/data/tomo-bench/$target-$model}"
export LAB_UPSTREAM="$upstream"
export LAB_MODEL="$model"

# tomo-labs mirrors every run to a public dataset when HF_TOKEN is set. A sweep
# of an unmerged branch is not a result anybody should be reading, so publishing
# is off unless it is asked for.
[ "$publish" -eq 1 ] || export TOMO_LABS_PUBLISH=0

IFS=',' read -r -a engine_list <<<"$engines"

# arm names which loop the sweep ran, so a report scrolled back to later is not
# ambiguous about what produced it.
arm=""
[ "$harness" -eq 1 ] && arm="harness"

# stage puts a binary built from this working tree into a tool image instead of
# the published module the image normally installs. Without it the sweep would
# measure whatever commit the Dockerfile pins, which is the one thing a
# pre-merge benchmark must not do. The original Dockerfile is restored on the
# way out, including on a failure, so a checkout of tomo-labs is never left
# holding a generated file.
staged=()
bridge_pid=""

cleanup() {
	for tool in "${staged[@]:-}"; do
		[ -n "$tool" ] || continue
		dir="$labs/tools/$tool"
		[ -f "$dir/Dockerfile.bench-orig" ] && mv -f "$dir/Dockerfile.bench-orig" "$dir/Dockerfile"
		rm -f "$dir/tomo-local"
	done
	[ -n "$bridge_pid" ] && kill "$bridge_pid" 2>/dev/null
	return 0
}
trap cleanup EXIT

stage() {
	local tool="$1" bin="$2"
	local dir="$labs/tools/$tool"
	[ -d "$dir" ] || {
		echo "bench-engines: tomo-labs has no tool named $tool" >&2
		exit 1
	}
	cp -f "$dir/Dockerfile" "$dir/Dockerfile.bench-orig"
	cp -f "$bin" "$dir/tomo-local"
	staged+=("$tool")
	cat >"$dir/Dockerfile" <<'EOF'
# Generated by tomo's scripts/bench-engines.sh. The published image installs
# tomo from its module at a pinned ref; this one injects a binary built from the
# working tree so a sweep measures the code under review. The adapter is the
# checked-in one, so the only thing that differs from the published image is
# which tomo is inside it.
FROM tomolab-base
COPY tomo-local /usr/local/bin/tomo
COPY adapter.sh /usr/local/bin/adapter
RUN chmod +x /usr/local/bin/tomo /usr/local/bin/adapter
EOF
	# The harness arm differs from the engine arm by this one line, which is the
	# point: same binary, same adapter, same scenarios, one loop apart.
	[ "$harness" -eq 1 ] && echo 'ENV TOMO_HARNESS=1' >>"$dir/Dockerfile"
	echo 'ENTRYPOINT ["/usr/local/bin/adapter"]' >>"$dir/Dockerfile"
}

# start_bridge brings up the codex bridge and waits for it to answer. The bridge
# drives one subscription, so the sweep runs one container at a time: two callers
# on the same account rate-limit each other and the run that loses reads as the
# engine being slow.
start_bridge() {
	[ -f "$HOME/.codex/auth.json" ] || {
		echo "bench-engines: no ~/.codex/auth.json, log in with codex first" >&2
		exit 1
	}
	echo "[bench] starting the codex bridge on $model, effort $effort, port $port"
	# LAB_RUNTIME=noop because the lab binary checks for a container runtime at
	# startup and the bridge subcommand never uses one.
	(cd "$labs" && LAB_RUNTIME=noop go run ./cmd/lab bridge --model "$model" --effort "$effort" --port "$port") \
		>"${TMPDIR:-/tmp}/bench-bridge-$port.log" 2>&1 &
	bridge_pid=$!
	for _ in $(seq 1 60); do
		if curl -fsS -m 2 "http://127.0.0.1:$port/v1/models" >/dev/null 2>&1; then
			echo "[bench] bridge is up"
			export LAB_CONCURRENCY=1
			return 0
		fi
		kill -0 "$bridge_pid" 2>/dev/null || {
			echo "bench-engines: the bridge exited, see ${TMPDIR:-/tmp}/bench-bridge-$port.log" >&2
			exit 1
		}
		sleep 1
	done
	echo "bench-engines: the bridge did not come up on port $port" >&2
	exit 1
}

if [ "$report_only" -eq 0 ]; then
	if [ "$target" = "zen" ]; then
		[ -n "${OPENCODE_API_KEY:-}" ] || {
			echo "bench-engines: OPENCODE_API_KEY is not set" >&2
			exit 1
		}
	else
		start_bridge
	fi

	# One static binary, shared by every engine image. The engines differ by the
	# --engine flag the adapter passes, not by the build, so building once keeps
	# the comparison honest and saves three compiles.
	bin="$(mktemp -d)/tomo"
	arch="${BENCH_GOARCH:-$(go env GOARCH)}"
	echo "[bench] building tomo for linux/$arch"
	(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$bin" ./cmd/tomo)

	for tool in "${engine_list[@]}"; do
		stage "$tool" "$bin"
		echo "[bench] building image for $tool"
		(cd "$labs" && go run ./cmd/lab build "$tool")
	done

	for tool in "${engine_list[@]}"; do
		echo "[bench] running $tool on $model${arm:+ ($arm)}, ${scenario:-every scenario}"
		(cd "$labs" && go run ./cmd/lab run "$tool" ${scenario:+"$scenario"})
	done
fi

echo "[bench] reading results for $model"
report="$(cd "$labs" && go run ./cmd/lab report ${scenario:+"$scenario"} --json)"

# Keep only the engines this sweep covers, and only the columns a regression
# would show up in. Everything else the report carries (install size, latency,
# cache rates) belongs to the cross-tool comparison, not to a check on whether
# one engine got worse than the engine it replaces.
current="$(jq --arg want "$engines" '
  ($want | split(",")) as $keep
  | [ .tools[]
      | select(.tool as $t | $keep | index($t))
      | {tool, scenarios, runs, passed,
         tokens: .fresh_tokens.median, reqs: .reqs_median,
         throttled: (.rate_limit_runs // 0), stream_fails: (.stream_fail_runs // 0)} ]
  | sort_by(.tool)
' <<<"$report")"

if [ "$(jq 'length' <<<"$current")" -eq 0 ]; then
	echo "bench-engines: the report has no rows for $engines" >&2
	exit 1
fi

printf '%-10s %7s %7s %10s %6s %10s\n' tool runs passed tokens reqs throttled
jq -r '.[] | [.tool, .runs, .passed, .tokens, .reqs, .throttled] | @tsv' <<<"$current" |
	while IFS=$'\t' read -r tool runs passed tokens reqs throttled; do
		printf '%-10s %7s %7s %10s %6s %10s\n' "$tool" "$runs" "$passed" "$tokens" "$reqs" "$throttled"
	done

# A run the upstream throttled says nothing about the engine that made it. The
# free tiers these sweeps use run out, and a report full of zero-token failures
# looks exactly like an engine that stopped working, so a throttled sweep is
# refused rather than written down. --force is there for the case where the
# throttling is known and the numbers are wanted anyway.
throttled_total="$(jq '[.[].throttled] | add' <<<"$current")"
if [ "$throttled_total" -gt 0 ] && [ "$force" -eq 0 ]; then
	echo "bench-engines: $throttled_total runs were rate limited by the upstream, these numbers are not about the engines" >&2
	echo "bench-engines: wait for the quota, switch --target or --model, or pass --force" >&2
	exit 1
fi

if [ "$record" -eq 1 ]; then
	# The baseline is what the engines scored. Recording a harness sweep over it
	# would move the bar to whatever the replacement happens to do, which is the
	# one thing a baseline must not do.
	[ "$harness" -eq 1 ] && {
		echo "bench-engines: --harness cannot record the baseline, it is the arm being measured against it" >&2
		exit 2
	}
	mkdir -p "$(dirname "$baseline")"
	jq --arg target "$target" --arg model "$model" --arg scenario "${scenario:-all}" \
		'{target: $target, model: $model, scenario: $scenario, engines: .}' <<<"$current" >"$baseline"
	echo "[bench] baseline written to ${baseline#"$repo"/}"
	exit 0
fi

[ -f "$baseline" ] || {
	echo "bench-engines: no baseline at ${baseline#"$repo"/}, run with --record to create one" >&2
	exit 1
}

# A pass count that dropped is a straight failure. Tokens get slack because the
# model is sampled and two runs of the same engine are never identical, but the
# slack is small enough that a loop which started re-reading its own context
# still trips it.
jq -e -n --slurpfile base "$baseline" --argjson now "$current" --argjson slack "$slack" '
  ($base[0].engines | map({key: .tool, value: .}) | from_entries) as $was
  | [ $now[]
      | . as $n
      | ($was[$n.tool] // null) as $w
      | if $w == null then
          "\($n.tool): no baseline row, run with --record"
        elif $n.passed < $w.passed then
          "\($n.tool): passed \($n.passed) of \($n.runs), baseline passed \($w.passed)"
        elif $w.tokens > 0 and $n.tokens > ($w.tokens * (1 + $slack / 100)) then
          "\($n.tool): \($n.tokens) tokens, baseline \($w.tokens), over the \($slack)% slack"
        else empty end ]
  | if length == 0 then true else (.[] | stderr) | false end
' >/dev/null || {
	echo "[bench] regression against ${baseline#"$repo"/}" >&2
	exit 1
}

echo "[bench] no regression against ${baseline#"$repo"/}${arm:+ ($arm)}"
