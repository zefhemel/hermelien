# Hermes recordings

The tests replay real Hermes gateway sessions captured from your own Hermes
install. The `*.jsonl` files are **not committed** (see `.gitignore`): they
contain private details such as your home path, your other profiles and what
they do, the model and provider you use, and lines from your conversations.

Without them the Go tests that need a recording skip, and the Playwright
suite stops with a message pointing here.

To record them, with Hermes running (the probe sends a few short test prompts
to the `default` profile):

```sh
for s in describe chat markdown long tools history replay dupe \
         approval clarify clarify-batch subagent process queue queue-steer; do
  go run ./cmd/hermes-probe -profile default -script $s \
    -out internal/hermes/testdata/recordings/$s.jsonl
done
```

The M2 scripts (`approval` … `process`) wait until the Bot Chat is idle,
answer approvals with "once" (never "always"), and switch the profile to
`/approvals manual` for the `approval` recording only, restoring
`/approvals smart` afterwards. The mode switch runs on unrecorded side
connections so the recording replays for a client that only resumes, submits
and answers.

The queue scripts (`queue`, `queue-steer`) also wait until the Bot Chat is
idle; each runs a 20-second turn and sends short queued prompts behind it.

The translator's golden files (`internal/translate/testdata/golden/`) are
derived from these recordings; after re-recording, regenerate them with
`go test ./internal/translate -update`.
