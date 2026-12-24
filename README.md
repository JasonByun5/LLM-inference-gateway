# KV cache aware LLM Load Balancer

A Go gateway that routes LLM requests to workers that can reuse work they've already done, so responses can start sooner.

I built this to explore how AI infrastructure can make LLMs faster without fine-tuning the model. Could the gateway cut the wait for the first token by sending a prompt to a worker that had already processed its opening?

## How it works

Imagine asking two questions about the same long document. Both prompts start with the document; only the question at the end changes. An LLM's KV cache (key-value cache) saves part of the work the model did to process that document. A worker that still has the cache can skip that work on the next request. It reuses prompt computation, not a previous answer.

Send a prompt to `POST /generate` and the gateway picks a healthy worker and streams its response back. You can choose how it routes:

- **Round robin** (`round-robin`): rotate through healthy workers.
- **Least in-flight** (`least-inflight`): pick the healthy worker with the fewest active requests.
- **Cache-aware** (`cache-aware`): favor workers likely to hold more of the prompt's opening, while accounting for how busy they are.

For cache-aware routing, the gateway splits prompt bytes into blocks and indexes their hashes in a radix tree (a prefix tree). That gives it a prediction of which workers have seen the start of an incoming prompt. The model workers hold the actual KV cache; the gateway doesn't know for sure what's still there.

Sticky sessions are another way to keep a conversation on a warm worker. This gateway routes by prompt content rather than session ID, so two different conversations can benefit from a shared prefix. Comparing the two approaches is an open question for this project.

## Results

On simulated chats, we asked several questions about the same long text. When the gateway picked a worker that had already read the text, the typical wait for a response to start was 90 to 94 ms. With the other ways of picking a worker, it was 263 to 281 ms, which is about three times as long.

For the test we ran the test on one computer with three workers running the Gemma model through llama.cpp. We sent anywhere from one request every two seconds to two requests per second.

At one request per second, the worker could skip re-reading about two-thirds of the prompt (67%) because it had already processed that text. With the other ways of picking a worker, it could skip only 34–40%.

Most replies started sooner, but the slowest replies didn’t reliably improve. We also didn’t see a clear speedup for short prompts that started with different text.

See the [benchmark charts, full results, and reproduction steps](docs/benchmarks.md).

## What I learned

I built this project to practice with networking, concurrency, and AI infrastructure. Most of the build went smoothly. The gateway routed requests and the prefix tree tracked which workers had seen which prompts, but when I ran the benchmarks, all three routing policies performed about the same.

With some digging and help from Claude, I traced the problem to the workers. In my Gemma setup, llama.cpp needed --swa-full to reuse the work it had already done on the start of a prompt when only the question at the end changed. The benchmark now checks that each worker can do this before it runs.

## Try it locally w/ Llama Worker

You need Go 1.26.4 or newer and `curl`. This demo uses fake workers to show routing and streaming; they don't have a real KV cache.

From the repo root, start each worker in its own terminal:

```sh
go run ./cmd/fakellm -port 9001 -name w1
go run ./cmd/fakellm -port 9002 -name w2
```

In another terminal, start the gateway:

```sh
go run ./cmd/gateway \
  -backends http://localhost:9001,http://localhost:9002 \
  -policy round-robin
```

Send a request. `-N` lets you see the stream as it arrives:

```sh
curl -N http://localhost:8080/generate \
  -H 'Content-Type: application/json' \
  -d '{"prompt":"hello from the gateway","max_tokens":2}'
```

```text
data: {"token":"hello","worker":"w1"}

data: {"token":"from","worker":"w1"}

data: [DONE]
```

Send it again to see `w2`. To try another policy, stop the gateway and restart it with `-policy least-inflight` or `-policy cache-aware`.

## More details

- [Run against llama.cpp](docs/running.md#run-against-llamacpp): try real KV-cache reuse.
- [Routing settings and CLI flags](docs/running.md#cache-aware-routing): tune the gateway or look up a flag.
- [Load testing](docs/benchmarks.md#run-a-load-test): send traffic with `loadgen` and read the results.
