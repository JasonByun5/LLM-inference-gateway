# Running the gateway

The [fake-worker demo](../README.md#try-it-locally-w-llama-worker) shows requests moving through the gateway without running a model. To try it with a real model and see KV-cache reuse, follow the steps below. Run the Go commands from the repo root.

## Run against llama.cpp

1. **Start the workers.** 

- Install `llama-server` from [llama.cpp](https://github.com/ggml-org/llama.cpp) and download a model in GGUF format. 
- The command below uses the Gemma model from the benchmark. 
- Change the model path to wherever you saved it. Run the command in three terminals: use port `9001` in the first, `9002` in the second, and `9003` in the third.

```sh
llama-server -m ~/Models/gemma-4-E2B-it-Q4_0.gguf \
  --host 127.0.0.1 --port 9001 \
  --ctx-size 8192 --parallel 4 -ngl 99 --no-webui \
  --swa-full --cache-ram 0
```

2. **Check that the workers are ready.** This checks all three ports.

```sh
for port in 9001 9002 9003; do
  curl -fsS "http://127.0.0.1:$port/health" || break
done
```

3. **Start the gateway.** Use `-llama` to tell the gateway it's talking to llama.cpp, and set `-slots` to the same number as `--parallel`.

```sh
go run ./cmd/gateway \
  -backends http://127.0.0.1:9001,http://127.0.0.1:9002,http://127.0.0.1:9003 \
  -policy cache-aware \
  -slots 4 \
  -llama \
  -cache-block-size 256 \
  -overlap-weight 6 \
  -load-penalty 5
```

4. **Send a prompt.** Use the same `curl` request from the [demo](../README.md#try-it-locally-w-llama-worker). You still send it to `/generate` on port `8080`, but now the response comes from a real model.

To see how much work the model reuses, [repeat the benchmark](benchmarks.md#reproduce-the-policy-benchmark).

What these settings do

- `--parallel 4` gives each worker four slots for requests. With `--ctx-size 8192`, each slot gets room for 2,048 tokens in this setup.
- `--swa-full` lets this Gemma setup reuse work on the start of a prompt when the ending changes. Without it, the workers in the first tests didn't reuse those long shared openings.
- `--cache-ram 0` turns off the extra prompt cache in system memory. That way, the benchmark measures what workers can reuse from their active slots.
- `-ngl` controls how many model layers go on the GPU. Adjust it for your hardware.
- `-llama` is a gateway flag. It turns `/generate` into a request to llama.cpp's `/v1/chat/completions` and asks the worker to stream the reply and use its prompt cache.



## Cache-aware routing

When the gateway sends a prompt to a worker, it makes a note of it. Next time, that note helps the gateway guess how much of a new prompt the worker has already processed. The worker might have dropped the cache in the meantime, so it's only a guess.

The gateway first looks for healthy workers with room for another request. It gives each worker points for matching blocks at the start of the prompt and takes away points for each request the worker is already handling.

Scoring and tuning details

```text
score = overlap-weight * matched_blocks - load-penalty * inflight
```

The gateway picks the highest score among healthy workers with room. If none have room, it compares scores across all healthy workers. In a tie, it picks the worker with fewer blocks recorded in the gateway's notes. If that's also a tie, it picks the one listed first in `-backends`.

With the benchmark settings, a worker gets 6 points per matching block and loses 5 per active request. Three matches are worth 18 points. With three active requests, the worker still has 3 points and beats an idle worker with no match. At four active requests, it has no free slots, so the idle worker wins.

Use `-cache-block-size` to change how much text goes into each block. `-cache-blocks` and `-cache-ttl` control how many blocks the gateway remembers per worker and how long it keeps those notes. They don't change the model's actual cache.



## CLI flags

### gateway

| Flag | Default | Meaning |
|---|---|---|
| `-backends` | `http://localhost:9001` | Worker URLs, separated by commas |
| `-policy` | `round-robin` | How to pick a worker: `round-robin`, `least-inflight`, or `cache-aware` |
| `-llama` | off | Send requests in llama.cpp's format |
| `-slots` | `1` | How many requests each worker is expected to handle at once |
| `-queue-size` | `8` | How many requests can wait for a free slot |
| `-max-wait` | `2s` | Turn away new requests if the wait is likely to be longer than this |
| `-cache-block-size` | `64` | How many bytes of prompt text go in each block |
| `-overlap-weight` | `10` | Score added per matching block |
| `-load-penalty` | `1` | Score subtracted per in-flight request |
| `-cache-blocks` | `256` | How many blocks the gateway tracks per worker |
| `-cache-ttl` | `30s` | How long the gateway remembers a prompt it sent |

The gateway listens on port `8080`. `429` means the line is full or the wait looks too long. `502` can mean no worker is healthy or the gateway couldn't get a reply from one.

### fakellm

| Flag | Default | Meaning |
|---|---|---|
| `-port` | `9001` | Listen port |
| `-name` | `fakellm` | Worker name shown in the reply |
| `-slots` | `1` | How many requests the worker can handle at once |
| `-slow` | `1` | How much to slow down the 50 ms pause between reply tokens |

Before replying, the fake worker waits 1 ms per prompt byte to mimic the time a model spends reading the prompt.

### loadgen

| Flag | Default | Meaning |
|---|---|---|
| `-rate` | `1` | How many requests to try to send each second |
| `-duration` | `20s` | How long to keep sending requests |
| `-url` | `http://localhost:8080/generate` | Where to send requests |
| `-workload` | `mixed` | What kind of prompts to send: `mixed`, `shared`, `sessions`, or `unique` |
| `-max-tokens` | `16` | Longest reply allowed for `shared`, `sessions`, and `unique` |
| `-sessions` | `6` | How many chats to keep open at once in `sessions` |
| `-turns` | `4` | How many questions to ask in each chat |
| `-policy` | empty | Name of the policy in the results; doesn't change the gateway |
| `-label` | empty | Optional note about the test |
| `-csv` | `loadgen.csv` | Where to save results; use `-csv ""` to skip saving |

## Build and test

```sh
go build ./...
go test ./...
```

If you want to read the code, start in [gateway](../cmd/gateway), [fakellm](../cmd/fakellm), or [loadgen](../cmd/loadgen). The [balancer](../internal/balancer) picks the worker, the [radix tree](../internal/radix) tracks matching prompt openings, and the [queue](../internal/queue) decides which requests can wait when workers are busy.
