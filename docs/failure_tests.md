# Local failure regression tests

Run the deterministic pipeline checks without mpv or any public swarm:

```sh
go test -race ./src ./src/download -run 'TestStartup|TestFailure|TestCancellation|TestRetries' -count=1 -timeout 60s
```

The tests create loopback HTTP trackers and TCP peers on ephemeral ports. A child copy of the Go test executable acts as the player over a temporary Unix socket. A valid sample is the positive control. Failure cases cover malformed metadata, an unreachable tracker, no peers, corrupted bytes, a truncated peer response, and a player exiting while a peer withholds a requested block. A corrupt stream also exercises termination of a player that remains alive after EOF.

Assertions cover bounded retry counts, errors without unverified playback bytes, closed peer connections, reaped player processes, and removal of the Unix socket. Cancellation during a stalled handshake is tested separately. The production piece source retains its configured network deadlines in addition to cancellation.

CI runs this subset with the race detector, then the full suite. The full playback suite additionally uses mpv when installed. On macOS, use `TMPDIR=/tmp` for the full suite if long system temporary paths exceed the Unix socket path limit.

This PR is based on the end-to-end pipeline in PR #24; it does not depend on multitrack playback.
