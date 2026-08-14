# bench

Baselines for the harness work tracked in [#132](https://github.com/tamnd/tomo/issues/132).

Each file here is what the four tomo engines scored on one model before the rewrite started, recorded by `scripts/bench-engines.sh`.
The script builds tomo from the working tree, injects that binary into the tomo-labs images for `tomo`, `tomo-cx`, `tomo-oi` and `tomo-kata`, runs the scenarios in throwaway containers, and compares the result against the file for the model it ran on.

```sh
scripts/bench-engines.sh --target codex --record    # write the baseline
scripts/bench-engines.sh --target codex             # check against it
```

Two targets, both real models, because a cheap model and a flagship fail an engine in different ways.
`codex` is the ChatGPT subscription reached through the `lab bridge` subcommand, which translates the chat dialect to the Responses wire the subscription answers.
`zen` is the OpenCode Zen endpoint, which is where the published tomo-labs comparison numbers come from.

A recorded row is `runs`, `passed`, the median effective tokens, and the median request count per run.
The check fails when an engine's pass count drops, or when its token median grows past `BENCH_TOKEN_SLACK` percent, which defaults to 10 because the model is sampled and two runs of the same engine are never identical.

A sweep the upstream throttled is refused rather than recorded.
A rate-limited run leaves a zero-token failure that looks exactly like an engine that stopped working, and a baseline made of those is worse than no baseline at all.
