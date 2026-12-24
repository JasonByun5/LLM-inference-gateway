# Benchmark results

[Back to the README](../README.md) · [How to read the numbers](#how-to-read-the-numbers) · [Run a load test](#run-a-load-test) · [Repeat the benchmark](#reproduce-the-policy-benchmark)

## Policy comparison

**Picking a worker that had already read the start of a prompt helped replies start sooner.** In simulated chats, the typical wait was **90–94 ms** with cache-aware routing, compared with **263–281 ms** with round robin or least in-flight. Short prompts with different openings didn't show a clear speedup.

### What we tested

We ran three llama.cpp workers on one computer. Each ran Gemma-4-E2B-it-Q4 and had four slots for requests. The three routing policies used all three workers. The `control` used just one worker as a reference.

We sent 0.5, 1, or 2 requests per second. We repeated each test three times for 30 seconds. All 2,520 requests across 72 runs succeeded. See the [raw results](../bench-fixed-pt2.csv)

![Median first-response-byte latency by policy for the sessions and unique workloads](ttft.png)

### Simulated chats

Six chats ran at once. Each chat asked four questions about its own long piece of text. The text at the beginning of each prompt stayed the same; only the question at the end changed. We didn't add previous replies to the next prompt.

At one request per second, workers reused work for **67% of the prompt tokens** with cache-aware routing, compared with **34–40%** with the other two policies. At two requests per second, a typical reply took about **400 ms** to finish, down from **704–741 ms**.

The slowest replies didn't consistently start sooner. Each run had just 15–60 requests, so a few slow replies can change that number a lot.

![Cached prompt-token share and median total latency by policy for the sessions workload](cache-and-latency.png)

Full results for simulated chats

| req/s | Policy | Cached | First byte p50 | First byte p99 | Total p50 | Total p99 |
|---|---|---|---|---|---|---|
| 0.5 | control | 48.0% | 266.0 | 285.2 | 548.1 | 575.8 |
| 0.5 | round-robin | 29.8% | 267.8 | 289.5 | 552.0 | 573.7 |
| 0.5 | least-inflight | 48.9% | 264.6 | 276.8 | 548.7 | 579.5 |
| 0.5 | **cache-aware** | **60.9%** | **94.1** | 280.5 | **405.4** | 576.4 |
| 1 | control | 39.7% | 264.3 | 270.6 | 550.2 | 571.5 |
| 1 | round-robin | 33.9% | 268.4 | 277.5 | 555.3 | 574.6 |
| 1 | least-inflight | 39.6% | 262.7 | 271.6 | 548.3 | 594.1 |
| 1 | **cache-aware** | **66.6%** | **91.5** | 280.3 | **394.2** | 574.1 |
| 2 | control | 50.1% | 161.8 | 307.6 | 559.3 | 1057.5 |
| 2 | round-robin | 32.7% | 280.7 | 341.1 | 741.1 | 1012.6 |
| 2 | least-inflight | 38.6% | 271.3 | 329.9 | 704.1 | 965.5 |
| 2 | **cache-aware** | **69.5%** | **90.1** | 312.4 | **399.9** | 843.1 |

The single-worker test at 2 requests per second varied a lot: the median time for a reply to start ranged from about 106 to 269 ms between runs.



### Short prompts with different openings

The user text started differently each time, so there wasn't much work for the gateway to help reuse. The model still adds the same opening when it formats every chat prompt. That explains why around 28% of the tokens were cached even here.

Compare the policies on the same set of prompts. The short prompts take less work to read than the long chat prompts, even without caching.

Full results for short prompts

| req/s | Policy | Cached | First byte p50 | First byte p99 | Total p50 | Total p99 |
|---|---|---|---|---|---|---|
| 0.5 | control | 28.1% | 80.6 | 85.0 | 382.4 | 408.0 |
| 0.5 | round-robin | 28.2% | 80.5 | 82.6 | 376.8 | 395.7 |
| 0.5 | least-inflight | 28.6% | 79.9 | 80.4 | 381.0 | 399.6 |
| 0.5 | cache-aware | 28.2% | 80.6 | 85.6 | 387.5 | 402.2 |
| 1 | control | 29.0% | 76.6 | 79.5 | 380.6 | 404.7 |
| 1 | round-robin | 28.3% | 81.0 | 84.6 | 377.7 | 405.4 |
| 1 | least-inflight | 28.9% | 76.6 | 78.6 | 376.4 | 398.2 |
| 1 | cache-aware | 28.1% | 79.1 | 86.2 | 376.1 | 403.3 |
| 2 | control | 28.3% | 77.1 | 80.3 | 375.2 | 400.5 |
| 2 | round-robin | 28.4% | 76.7 | 81.0 | 372.5 | 398.6 |
| 2 | least-inflight | 28.1% | 78.3 | 82.0 | 374.9 | 413.3 |
| 2 | cache-aware | 28.1% | 76.3 | 86.3 | 374.9 | 403.8 |



### How to read the numbers

- **First byte** (`ttft` in `loadgen`): how long it took for the first bit of the reply to arrive. This can happen before the model sends its first word or piece of a word.
- **Total**: how long it took for the whole reply to finish.
- **p50** (median): half the waits are this long or shorter. **p99**: about 99% of waits are this long or shorter. We counted only successful requests and averaged each measurement across three runs.
- **Cached**: the share of prompt tokens the workers reused from cache. It's not the share of requests that got a cache hit.

Times in the policy tables are in milliseconds.

### Earlier runs

The [first benchmarks](../bench.csv) ran without `--swa-full`, so the workers didn't reuse the long shared opening. I also ran a few tests to see what happened when I sent more requests than the workers could keep up with.

Earlier test results

**Fake workers.** Three workers with one slot each took turns handling requests. At 2–3 requests per second, a typical reply took about 800 ms to finish. At 5 or more requests per second, the gateway handled about four per second and the rest were rejected or failed.

| req/s | Sent | OK | Errors | First byte p50 | First byte p99 | Total p50 | Total p99 |
|---|---|---|---|---|---|---|---|
| 2 | 60 | 60 | 0 | 31 ms | 47 ms | 796 ms | 1.07 s |
| 3 | 90 | 90 | 0 | 31 ms | 170 ms | 797 ms | 1.13 s |
| 5 | 150 | 120 | 30 | 1.61 s | 1.98 s | 2.34 s | 2.97 s |
| 8 | 240 | 122 | 118 | 1.80 s | 1.99 s | 2.54 s | 3.01 s |
| 10 | 300 | 121 | 179 | 1.86 s | 1.99 s | 2.59 s | 2.96 s |

**llama.cpp smoke test.** Three Gemma-4-E2B-it-Q4 workers with round robin:

```text
sent=30   errors=0
ttft:  p50=119.11ms p95=162.59ms p99=288.04ms
total: p50=406.10ms p95=560.05ms p99=579.05ms
```

A later 30-second run at 5 requests per second with `-slots 1` finished all 150 requests, but the middle wait for a reply to start was 6.69 seconds (p99: 14.11 seconds). For the whole reply, it was 7.54 seconds (p99: 14.65 seconds).



## Reproduce the policy benchmark

Start the three [llama.cpp workers](running.md#run-against-llamacpp), but leave the gateway off. The [script](../scripts/bench-policies.sh) starts one for you on port `8080`. You'll need Go, `curl`, Bash, and Python 3. From the repo root, run:

```sh
CSV=bench-local.csv bash scripts/bench-policies.sh
```

The script sends two prompts with the same long opening to each worker. If most of the second prompt doesn't come from cache, the script stops. If you're using the Gemma setup above, check that you started every worker with `--swa-full`.

Want a shorter test? Use 10-second runs with no repeats:

```sh
RATES="1 2" REPS=1 DURATION=10s CSV=bench-quick.csv bash scripts/bench-policies.sh
```

Use a new CSV name each time. The script adds rows to the file and includes earlier results in its summary if they have cache data.

Script defaults and test details

- `WORKLOADS="sessions unique"`: test simulated chats and short prompts with different openings.
- `RATES="0.5 1 2"`, `REPS=3`, `DURATION=30s`: try three rates for 30 seconds each, repeating each test three times.
- `PORTS="9001 9002 9003"`, `SLOTS=4`: where to find the workers and how many slots each has. Match `SLOTS` to `llama-server --parallel`.
- `OVERLAP_WEIGHT=6`, `LOAD_PENALTY=5`: [how the gateway scores each worker](running.md#cache-aware-routing).
- `CSV=loadgen.csv`: where the script writes results if you don't pick another file.

The script changes the order of the routing policies between repeats. It leaves the model workers running but adds a fresh marker near the start of the prompts so they don't reuse long openings from earlier runs.



## Run a load test

With the [fake-worker demo](../README.md#try-it-locally-w-llama-worker) running, try sending two requests per second for 30 seconds:

```sh
go run ./cmd/loadgen \
  -rate 2 \
  -duration 30s \
  -workload mixed \
  -policy round-robin \
  -label "fake workers" \
  -csv ""
```

Pick what kind of requests to send with `-workload`:

- `mixed`: cycle through four short prompts.
- `shared`: start every prompt with the same long text. Once each worker has seen it, there's little difference in where you send the next request.
- `sessions`: give each chat its own long text. A chat waits for its current reply before asking its next question. Use `-sessions` to choose the number of chats and `-turns` to choose how many questions each one asks.
- `unique`: start each prompt with different text.

`loadgen` reports how many requests worked or failed and how long they took. With llama.cpp, it also shows how much prompt work the workers reused when the workers report it. `-policy` just labels the test; change the gateway's own `-policy` flag to try a different routing policy. `-csv ""` prints results without saving them. See the [other options](running.md#loadgen).
