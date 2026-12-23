package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"llm-inference-gateway/internal/metrics"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const sharedPrefix = "You are a careful assistant for the inference gateway benchmark. " +
	"Use the glossary exactly. Alpha means the first worker. Beta means the second worker. " +
	"Gamma means the third worker. A slot is one sequence in the KV cache. " +
	"A prefix hit skips prefill for the bytes already cached on that worker. " +
	"Round robin spreads requests with no regard for that cache. " +
	"Least inflight spreads requests toward the worker with the fewest active requests. " +
	"Cache aware routing sends a prompt to the worker predicted to hold the longest matching prefix, " +
	"unless that worker is busy enough that the load penalty wins. " +
	"The glossary continues. Delta means queue wait. Epsilon means time to first token. " +
	"Zeta means total latency. Eta means a shed request. Theta means a healthy backend. " +
	"Repeat the definitions when asked, and answer the question that follows them. "

var promptSeq atomic.Int64

var runSalt = strconv.FormatInt(time.Now().UnixNano(), 36)

func conversationPrefix(id int64) string {
	return fmt.Sprintf("Conversation %d of run %s. ", id, runSalt) + sharedPrefix
}

type conversations struct {
	mu    sync.Mutex
	rng   *rand.Rand
	open  []conversation
	turns int
	next  int64
}

type conversation struct {
	id      int64
	asked   int
	waiting bool
}

func newConversations(open, turns int) *conversations {
	c := &conversations{rng: rand.New(rand.NewSource(1)), turns: turns}
	for i := 0; i < open; i++ {
		c.next++
		c.open = append(c.open, conversation{id: c.next})
	}
	return c
}

func (c *conversations) nextPrompt() (prompt string, answered func()) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var ready []int
	for i := range c.open {
		if !c.open[i].waiting {
			ready = append(ready, i)
		}
	}
	if len(ready) == 0 {
		c.next++
		return conversationPrefix(c.next) + " Question 1.", noAnswer
	}

	i := ready[c.rng.Intn(len(ready))]
	conv := &c.open[i]
	conv.asked++
	prompt = conversationPrefix(conv.id) + fmt.Sprintf(" Question %d.", conv.asked)
	if conv.asked >= c.turns {
		c.next++
		*conv = conversation{id: c.next}
		return prompt, noAnswer
	}

	id := conv.id
	conv.waiting = true
	return prompt, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.open[i].id == id {
			c.open[i].waiting = false
		}
	}
}

func noAnswer() {}

func marshalPrompt(prompt string, maxTokens int) string {
	b, err := json.Marshal(map[string]any{
		"prompt":     prompt,
		"max_tokens": maxTokens,
	})
	if err != nil {
		return `{"prompt":"fallback","max_tokens":16}`
	}
	return string(b)
}

func requestBody(workload string, maxTokens int, convs *conversations) (body string, answered func()) {
	switch workload {
	case "shared":
		n := promptSeq.Add(1)
		return marshalPrompt(conversationPrefix(0)+fmt.Sprintf(" Question %d.", n), maxTokens), noAnswer
	case "sessions":
		prompt, done := convs.nextPrompt()
		return marshalPrompt(prompt, maxTokens), done
	case "unique":
		n := promptSeq.Add(1)
		return marshalPrompt(fmt.Sprintf("%d-%s is a standalone request about subject %d and salt %d.", n, runSalt, n, n), maxTokens), noAnswer
	default:
		return requests[rand.Intn(len(requests))], noAnswer
	}
}

var requests = []string{
	`{"prompt":"This is prompt 1 from loadgen","max_tokens":15}`,
	`{"prompt":"This is prompt 2 from loadgen and is longer", "max_tokens":20}`,
	`{"prompt":"Prompt 3 from loadgen","max_tokens":10}`,
	`{"prompt":"This is prompt 4 from loadgen","max_tokens":15}`,
}

type stats struct {
	sent            atomic.Int64
	ok              atomic.Int64
	err429          atomic.Int64
	err502          atomic.Int64
	errOther        atomic.Int64
	promptCached    atomic.Int64
	promptEvaluated atomic.Int64
}

type promptTimings struct {
	CacheN  int64 `json:"cache_n"`
	PromptN int64 `json:"prompt_n"`
}

func findPromptTimings(body []byte) (promptTimings, bool) {
	for _, line := range bytes.Split(body, []byte("\n")) {
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok || !bytes.Contains(data, []byte(`"timings"`)) {
			continue
		}
		var chunk struct {
			Timings *promptTimings `json:"timings"`
		}
		if json.Unmarshal(data, &chunk) == nil && chunk.Timings != nil {
			return *chunk.Timings, true
		}
	}
	return promptTimings{}, false
}

func cachedPct(st *stats) string {
	cached, evaluated := st.promptCached.Load(), st.promptEvaluated.Load()
	if cached+evaluated == 0 {
		return ""
	}
	return strconv.FormatFloat(100*float64(cached)/float64(cached+evaluated), 'f', 1, 64)
}

func sendOne(url string, request string, ttft *metrics.Recorder, total *metrics.Recorder, st *stats, wg *sync.WaitGroup) {
	defer wg.Done()

	body := strings.NewReader(request)
	t0 := time.Now()

	resp, err := http.Post(url, "application/json", body)
	if err != nil {
		st.errOther.Add(1)
		return
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			st.err429.Add(1)
		case http.StatusBadGateway:
			st.err502.Add(1)
		default:
			st.errOther.Add(1)
		}
		io.Copy(io.Discard, resp.Body)
		return
	}

	buf := make([]byte, 4096)
	var stream bytes.Buffer
	gotFirst := false
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 && !gotFirst {
			ttft.Record(time.Since(t0))
			gotFirst = true
		}
		stream.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			st.errOther.Add(1)
			return
		}
	}

	total.Record(time.Since(t0))
	st.ok.Add(1)
	if t, ok := findPromptTimings(stream.Bytes()); ok {
		st.promptCached.Add(t.CacheN)
		st.promptEvaluated.Add(t.PromptN)
	}
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d.Microseconds())/1000.0, 'f', 2, 64)
}

func csvHeader() []string {
	return []string{
		"label", "policy", "workload", "rate", "sent", "ok", "err_429", "err_502", "err_other",
		"ttft_p50", "ttft_p99", "total_p50", "total_p99", "cached_pct",
	}
}

func hasColumn(header []string, name string) bool {
	for _, c := range header {
		if c == name {
			return true
		}
	}
	return false
}

func insertAt(row []string, i int, v string) []string {
	if i > len(row) {
		i = len(row)
	}
	out := make([]string, 0, len(row)+1)
	out = append(out, row[:i]...)
	out = append(out, v)
	out = append(out, row[i:]...)
	return out
}

func ensureColumn(rows [][]string, name string, at int) [][]string {
	if hasColumn(rows[0], name) {
		return rows
	}
	rows[0] = insertAt(rows[0], at, name)
	for i := 1; i < len(rows); i++ {
		rows[i] = insertAt(rows[i], at, "")
	}
	return rows
}

func appendCSV(path string, label string, policy string, workload string, rate float64, st *stats, ttft, total *metrics.Recorder) error {
	var rows [][]string
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		recs, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
		if err != nil {
			return err
		}
		rows = recs
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}

	if len(rows) == 0 {
		rows = [][]string{csvHeader()}
	} else {
		rows = ensureColumn(rows, "policy", 1)
		rows = ensureColumn(rows, "workload", 2)
		rows = ensureColumn(rows, "err_other", 8)
		rows = ensureColumn(rows, "cached_pct", len(rows[0]))
	}

	rows = append(rows, []string{
		label,
		policy,
		workload,
		strconv.FormatFloat(rate, 'f', -1, 64),
		strconv.FormatInt(st.sent.Load(), 10),
		strconv.FormatInt(st.ok.Load(), 10),
		strconv.FormatInt(st.err429.Load(), 10),
		strconv.FormatInt(st.err502.Load(), 10),
		strconv.FormatInt(st.errOther.Load(), 10),
		ms(ttft.Percentile(0.50)),
		ms(ttft.Percentile(0.99)),
		ms(total.Percentile(0.50)),
		ms(total.Percentile(0.99)),
		cachedPct(st),
	})

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	return w.Error()
}

func main() {
	rate := flag.Float64("rate", 1, "requests per second")
	duration := flag.Duration("duration", 20*time.Second, "how long (in sec) requests will be sent")
	url := flag.String("url", "http://localhost:8080/generate", "where the requests will be sent")
	csvPath := flag.String("csv", "loadgen.csv", "append a results row to this CSV file (empty to skip)")
	label := flag.String("label", "", "what this run is (e.g. \"3x gemma-4-e2b-it-q4, slots=1\")")
	policy := flag.String("policy", "", "routing policy this run measured (round-robin, least-inflight, cache-aware)")
	workload := flag.String("workload", "mixed", "mixed (old prompts), shared (one common prefix), sessions (one prefix per conversation), or unique (no common prefix)")
	maxTokens := flag.Int("max-tokens", 16, "generation length for shared, sessions, and unique workloads")
	sessions := flag.Int("sessions", 6, "conversations open at once in the sessions workload")
	turns := flag.Int("turns", 4, "questions per conversation in the sessions workload before a new one replaces it")
	flag.Parse()

	var convs *conversations
	switch *workload {
	case "mixed", "shared", "unique":
	case "sessions":
		if *sessions < 1 || *turns < 1 {
			log.Fatalf("sessions and turns must be positive, got %d and %d", *sessions, *turns)
		}
		convs = newConversations(*sessions, *turns)
	default:
		log.Fatalf("unknown workload %q", *workload)
	}

	if *rate <= 0 {
		log.Fatalf("rate must be positive, got %v", *rate)
	}
	ticker := time.NewTicker(time.Duration(float64(time.Second) / *rate))
	defer ticker.Stop()

	stop := time.After(*duration)
	var wg sync.WaitGroup
	ttft := metrics.New()
	total := metrics.New()
	var st stats

	for {
		select {
		case <-stop:
			ticker.Stop()
			wg.Wait()
			if *label != "" {
				fmt.Printf("label=%s\n", *label)
			}
			if *policy != "" {
				fmt.Printf("policy=%s\n", *policy)
			}
			fmt.Printf("workload=%s\n", *workload)
			fmt.Printf("sent=%d  ok=%d  err_429=%d  err_502=%d  err_other=%d\n",
				st.sent.Load(), st.ok.Load(), st.err429.Load(), st.err502.Load(), st.errOther.Load())
			fmt.Printf("ttft:  p50=%v p95=%v p99=%v\n",
				ttft.Percentile(0.50), ttft.Percentile(0.95), ttft.Percentile(0.99))
			fmt.Printf("total:  p50=%v p95=%v p99=%v\n",
				total.Percentile(0.50), total.Percentile(0.95), total.Percentile(0.99))
			if pct := cachedPct(&st); pct != "" {
				fmt.Printf("prompt tokens:  cached=%d  evaluated=%d  (%s%% from cache)\n",
					st.promptCached.Load(), st.promptEvaluated.Load(), pct)
			}

			if *csvPath != "" {
				if err := appendCSV(*csvPath, *label, *policy, *workload, *rate, &st, ttft, total); err != nil {
					fmt.Fprintf(os.Stderr, "csv: %v\n", err)
					os.Exit(1)
				}
			}
			return
		case <-ticker.C:
			st.sent.Add(1)
			wg.Add(1)
			request, answered := requestBody(*workload, *maxTokens, convs)
			go func() {
				defer answered()
				sendOne(*url, request, ttft, total, &st, &wg)
			}()
		}
	}
}
