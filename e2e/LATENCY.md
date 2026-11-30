# Delivery latency: 2026-11-29

The real SDK completed **480 benchmark rounds and 720 recipient deliveries** across
four topologies, warm/cold clients, and 0/25/100 ms added request delays. Each of the
24 configurations has 20 successful measured samples. No measured delivery failed.

All three real Spaces PDSes and the clients shared one Docker Desktop VM with
**2 CPUs and 8,322,838,528 bytes of memory** (about 7.75 GiB). Runtime: Node
v24.22.2 on Linux ARM64; Docker Engine 29.2.1. Containers used
private DNS, temporary did:web accounts, real HTTPS, and PDS-issued bearer sessions.
OAuth/DPoP request signing is not measured.

## Results

Values are **p50 / p95 in milliseconds from send/watch start**. Publication is the
source PDS acknowledgment, discovery is receipt of a verified mailbox snapshot or
delta containing the delivery, and retention is the SDK yielding committed mail.
Send returned also includes the outgoing copy. These are cumulative milestones,
not additive phase durations.

Fan-out is A sending to B and C; fan-in is A and B concurrently sending to C.
Their timings measure completion of **both deliveries**. Colocated and split each
measure one sender and one recipient.

| Topology  | Clients | Added delay/request (ms) | Publication |   Discovery |   Retention | Send returned |
| --------- | ------- | -----------------------: | ----------: | ----------: | ----------: | ------------: |
| colocated | cold    |                        0 |   209 / 299 |   289 / 441 |   467 / 707 |     443 / 677 |
| colocated | warm    |                        0 |   158 / 229 |   275 / 350 |   419 / 588 |     340 / 504 |
| colocated | cold    |                       25 |   336 / 551 |  655 / 1018 | 1040 / 1764 |    713 / 1128 |
| colocated | warm    |                       25 |   338 / 521 |   474 / 748 |  847 / 1167 |     606 / 957 |
| colocated | cold    |                      100 |  979 / 1214 | 1913 / 2214 | 2939 / 3248 |   1960 / 2297 |
| colocated | warm    |                      100 |  969 / 1030 | 1388 / 1431 | 2369 / 2498 |   1600 / 1685 |
| split     | cold    |                        0 |   166 / 359 |   273 / 455 |   396 / 704 |     345 / 682 |
| split     | warm    |                        0 |   138 / 215 |   227 / 524 |   375 / 775 |     286 / 685 |
| split     | cold    |                       25 |   368 / 447 |   693 / 801 | 1060 / 1188 |     757 / 962 |
| split     | warm    |                       25 |   406 / 534 |   568 / 754 |  930 / 1175 |     684 / 874 |
| split     | cold    |                      100 | 1076 / 1163 | 1891 / 2106 | 2883 / 3311 |   2051 / 2685 |
| split     | warm    |                      100 | 1063 / 1112 | 1375 / 1471 | 2346 / 2540 |   1686 / 1870 |
| fan-out   | cold    |                        0 |   542 / 804 |  630 / 1014 |  855 / 1169 |    803 / 1136 |
| fan-out   | warm    |                        0 |   456 / 768 |   555 / 932 |  684 / 1220 |     611 / 999 |
| fan-out   | cold    |                       25 |  874 / 1088 | 1027 / 1260 | 1417 / 1671 |   1297 / 1562 |
| fan-out   | warm    |                       25 |  853 / 1044 | 1001 / 1236 | 1329 / 1699 |   1141 / 1469 |
| fan-out   | cold    |                      100 | 2352 / 2462 | 2664 / 2887 | 3697 / 3966 |   3400 / 3460 |
| fan-out   | warm    |                      100 | 2335 / 2568 | 2781 / 3021 | 3781 / 4151 |   3088 / 3361 |
| fan-in    | cold    |                        0 |   259 / 312 |   609 / 807 |  737 / 1114 |     492 / 731 |
| fan-in    | warm    |                        0 |   214 / 378 |   545 / 825 |   639 / 967 |     432 / 704 |
| fan-in    | cold    |                       25 |   382 / 523 | 1138 / 1485 | 1491 / 1819 |    762 / 1015 |
| fan-in    | warm    |                       25 |   414 / 543 | 1011 / 1281 | 1346 / 1638 |     685 / 952 |
| fan-in    | cold    |                      100 | 1112 / 1208 | 3201 / 3311 | 4210 / 4359 |   2118 / 2265 |
| fan-in    | warm    |                      100 | 1121 / 1482 | 2642 / 3212 | 3636 / 4240 |   1774 / 2192 |

## Conditions and interpretation

- Each message contains 1 KiB of Markdown and a unique 16 KiB plain-text attachment; recipients
  are addressed by DID. Attachment copying and verification are included in retention.
- Each round uses fresh spaces with one existing retained message per sender.
  Warm clients keep the SDK instances used to send/sync that history; cold clients
  replace them. Account login, setup, and warmup are excluded. The servers, process,
  authenticated sessions, and underlying HTTP/TLS pools are already warm.
- Watch polls every **50 ms** here. The SDK's normal **30-second polling interval**
  can add substantial waiting; these measurements do not include that background wait.
- The proxy adds the configured delay once per HTTPS request, including DID lookups
  and PDS-to-PDS traffic. This is not physical network RTT or a bandwidth/packet-loss
  simulation. Requests are checked against the active delay rules.
- SDK full snapshots include envelopes; incremental sync can fetch them separately.
  Warming credentials and sync state does not guarantee fewer requests on every path.
- Topologies and delay levels run serially, with cold/warm ordering alternated each
  round. The p95 uses nearest rank (the second-largest of 20 samples). This is a
  small local benchmark, not a load test or production latency guarantee.

## Fixture correction

An earlier run stopped during warmup after 96 measured rounds with
`BlobReferenceMismatch`. The pinned PDS MIME classifier identifies its random
binary header as `audio/mpeg` (`mp1`), while the fixture declared
`application/octet-stream`. The SDK rejects that metadata change. The
[classification check](artifacts/2026-11-29T21-49-15.710Z-6c950b5d/mime-diagnosis.json)
confirmed the cause.
The final run uses a stable text prefix and `text/plain` for its unique 16 KiB
attachments. No samples from the earlier run are included above. The
[incomplete run](artifacts/2026-11-29T21-49-15.710Z-6c950b5d/latency.json) and
[failure output](artifacts/2026-11-29T21-49-15.710Z-6c950b5d/tests.log) are preserved.

## Reproduce and inspect

```sh
npm run bench:latency
# Reuse images already built from this checkout:
npm run bench:latency -- --no-build
```

See the [benchmark guide](benchmarks/README.md) for subset selection and measurement
boundaries. The benchmark's statistical tests and fault-controller tests passed
(4 tests), and lint, formatting, and TypeScript checks passed. The ordinary
same-PDS and split-PDS SDK correctness tests also passed after the runner changes.

Local artifacts:

- [Full summary and configuration](artifacts/2026-11-29T21-54-06.969Z-ee065992/latency.json),
  [raw samples](artifacts/2026-11-29T21-54-06.969Z-ee065992/latency-samples.jsonl),
  [console output](artifacts/2026-11-29T21-54-06.969Z-ee065992/tests.log),
  [network trace](artifacts/2026-11-29T21-54-06.969Z-ee065992/network.jsonl).
- [Runtime and source pin](artifacts/2026-11-29T21-54-06.969Z-ee065992/run.json),
  [Docker resources](artifacts/2026-11-29T21-54-06.969Z-ee065992/docker-info.json),
  [build checks](artifacts/2026-11-29T21-54-06.969Z-ee065992/suite-build.log),
  [unit tests](artifacts/2026-11-29T21-54-06.969Z-ee065992/unit-tests.log).
- [Correctness-mode regression](artifacts/2026-11-29T21-53-44.180Z-8f4bb18e/tests.log).

Pinned Spaces revision: `355b73380411a24c751b9896ee9e17f5b593bca7`.
Harness image: `sha256:efa29a362770e3571da3e9d071a135a99875b81c72cbceeb0cf6005f7efa4eed`.
