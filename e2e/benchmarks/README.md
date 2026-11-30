# Delivery latency benchmark

Run the real SDK against the same three-PDS Docker harness as the correctness suite:

```sh
npm run bench:latency

# Reuse an image built from this checkout.
npm run bench:latency -- --no-build

# Short validation run, or select a subset.
npm run bench:latency -- --no-build --samples=2 --delays=0,100 --topologies=split
```

The default matrix has four topologies, two client modes, three request delays,
and 20 samples per cell: **480 rounds and 720 measured recipient deliveries**.
It runs separately from correctness tests and has no performance pass/fail threshold.
Every delivery must still complete through SDK verification and retention.

| Topology    | Senders     | Recipients             | Work per round                          |
| ----------- | ----------- | ---------------------- | --------------------------------------- |
| `colocated` | PDS A       | PDS A, another account | One message, one delivery               |
| `split`     | PDS A       | PDS B                  | One message, one delivery               |
| `fan-out`   | PDS A       | PDS B and C            | One message, two deliveries             |
| `fan-in`    | PDS A and B | PDS C                  | Two concurrent messages, two deliveries |

Optional arguments use `--name=value`:

- `--samples=20`: measured rounds per cell, from 1 to 100.
- `--delays=0,25,100`: milliseconds added once before forwarding each HTTPS request.
- `--topologies=colocated,split,fan-out,fan-in`: layouts to run.
- `--modes=cold,warm`: client cache modes to run.
- `--poll-ms=50`: SDK watch interval. This deliberately replaces the normal 30-second
  interval so the benchmark exposes transport and import costs.

## Measurement

One monotonic clock in the benchmark process timestamps all SDK events, without
cross-container clock synchronization. Timing starts immediately before starting
the recipient watchers and concurrent sends. The same `AtmailClient` public
constructor and real network adapter used by the integration suite do the work.
Internal wrappers observe calls and forward them unchanged.

- **Publication:** the sender receives a successful delivery-create response from
  its PDS, before the SDK saves publication bookkeeping and the outgoing copy.
- **Discovery:** the recipient SDK receives a verified mailbox snapshot or delta
  containing the delivery. Full snapshots can include envelopes inline; deltas
  may require a later envelope fetch.
- **Retention:** `watchMailbox()` yields the imported mail after verifying and copying
  its attachment and committing the mail/state pair into the recipient store.
- **Send returned:** `send()` completes, including the outgoing copy.

These are cumulative timings from the same start. They are not additive phase
costs. Sender acknowledgment and recipient processing overlap; discovery can occur
before the publication acknowledgment. Per-round metrics use the last required
delivery, so fan-in/out measures completion of all recipients/messages. Raw data
also records each delivery's milestones independently.

Each round uses fresh spaces with one previously retained message per sender.
Warmup sends and syncs finish before timing. Warm clients keep their SDK instances,
Spaces credentials, and sync progress. Cold clients replace those instances, keeping
the same authenticated sessions and equivalent small history. This measures SDK
startup/cache cost, not OAuth login, cold servers, fresh processes or new TLS pools.
Sessions use real PDS-issued bearer tokens; OAuth/DPoP request signing is not
measured. Cold/warm order alternates each round. Topologies and delay levels run serially.

Recipients are addressed by DID; handle lookup is not included. Each measured
message has 1 KiB of Markdown text and a unique 16 KiB plain-text attachment.
The attachment has a stable text prefix so PDS file-signature sniffing cannot
randomly reinterpret its MIME type.
Pagination uses the SDK's normal 100-record page size, rather than the correctness
fixture's one-record stress setting. Account creation, declarations, spaces,
payload generation, and report writing are outside timing.

## Delay model and limits

The existing HTTPS fault proxy adds 0, 25, or 100 ms per request on all participating
PDS and DID-document routes, including PDS-to-PDS calls. It asserts that measured
routes encountered the configured delay. Each request is delayed once, regardless
of how many physical links it would traverse in a deployment. This is **added
request latency**, not a simulation of TCP RTT, bandwidth, congestion, jitter,
packet loss or geographic distance.

The recipient actively watches at 50 ms by default. Normal background watching can
add up to roughly 30 seconds of polling wait under healthy, idle conditions; these
results do not include that wait. Increasing `--poll-ms` starts a watcher at send
time, not at a randomized point in an already-running polling cycle.

Containers share one Docker host. The runs are serial apart from the concurrent
senders/recipients required by a topology. Twenty samples give a descriptive p95
(the second-largest sample using nearest rank), not a production latency SLO or
load/capacity result. Request counts expose repeated HTTP work but do not replace
server-side profiling.

## Artifacts

The usual per-run directory contains:

- `latency.md`: p50/p95 tables for publication, discovery, retention, and send completion.
- `latency.json`: configuration, pinned source/image metadata, runtime, sample counts,
  and min/p50/p95/max for each cell. `completed` is true only after the whole matrix finishes.
- `latency-samples.jsonl`: individual rounds, per-delivery milestones, and request counts
  by source, destination, and RPC path. Samples survive an interrupted run.
- `tests.log`, `network.jsonl`, and `services.log`: benchmark output and supporting traces.

The runner removes its containers, network, volumes, and generated secrets after
success or failure. A partial or failed run retains `completed: false` and the error
in its report. Failed deliveries are not included as successful latency samples.
