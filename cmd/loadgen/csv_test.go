package main

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"llm-inference-gateway/internal/metrics"
)

func TestAppendCSVAddsPolicyColumn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "loadgen.csv")
	old := "label,rate,sent,ok,err_429,err_502,ttft_p50,ttft_p99,total_p50,total_p99\n" +
		"\"3x fakellm, slots=1\",2,60,60,0,0,31.00,47.00,796.00,1070.00\n"
	if err := os.WriteFile(path, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}

	st := &stats{}
	st.sent.Store(60)
	st.ok.Store(36)
	if err := appendCSV(path, "cache-aware run", "cache-aware", "shared", 3, st, metrics.New(), metrics.New()); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if rows[0][1] != "policy" {
		t.Fatalf("header[1] = %q, want policy", rows[0][1])
	}
	if rows[1][1] != "" {
		t.Fatalf("old row policy = %q, want empty", rows[1][1])
	}
	if rows[1][0] != "3x fakellm, slots=1" || rows[1][3] != "2" {
		t.Fatalf("old row shifted: %v", rows[1])
	}
	if rows[2][1] != "cache-aware" {
		t.Fatalf("new row policy = %q", rows[2][1])
	}
	if rows[0][2] != "workload" {
		t.Fatalf("header[2] = %q, want workload", rows[0][2])
	}
	if rows[1][2] != "" {
		t.Fatalf("old row workload = %q, want empty", rows[1][2])
	}
	if rows[2][2] != "shared" {
		t.Fatalf("new row workload = %q", rows[2][2])
	}
}

func TestWorkloads(t *testing.T) {
	sharedA, _ := requestBody("shared", 16, nil)
	sharedB, _ := requestBody("shared", 16, nil)
	if sharedA == sharedB {
		t.Fatal("shared requests should differ in the question number")
	}
	var a, b struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(sharedA), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(sharedB), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.Prompt, conversationPrefix(0)) || !strings.HasPrefix(b.Prompt, conversationPrefix(0)) {
		t.Fatal("shared prompts must start with the same prefix")
	}
	if !strings.Contains(a.Prompt, runSalt) {
		t.Fatal("shared prompts must carry the run salt")
	}

	uniqueA, _ := requestBody("unique", 16, nil)
	uniqueB, _ := requestBody("unique", 16, nil)
	var u, v struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(uniqueA), &u); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(uniqueB), &v); err != nil {
		t.Fatal(err)
	}
	if u.Prompt[0] == v.Prompt[0] {
		t.Fatalf("unique prompts share a first byte: %q and %q", u.Prompt, v.Prompt)
	}
	if !strings.Contains(u.Prompt, runSalt) {
		t.Fatal("unique prompts must carry the run salt")
	}
}

func TestSessionsWorkload(t *testing.T) {
	const open, turns = 2, 3
	c := newConversations(open, turns)

	asked := map[string]int{}
	for i := 0; i < 20; i++ {
		prompt, answered := c.nextPrompt()
		answered()
		prefix, _, ok := strings.Cut(prompt, " Question ")
		if !ok {
			t.Fatal("prompt has no question")
		}
		asked[prefix]++
	}

	if len(asked) <= open {
		t.Fatalf("saw %d conversations, want finished ones to be replaced", len(asked))
	}
	for prefix, n := range asked {
		if n > turns {
			t.Fatalf("conversation asked %d questions, want at most %d: %q", n, turns, prefix[:40])
		}
	}
	seen := map[string]bool{}
	for prefix := range asked {
		if seen[prefix[:32]] {
			t.Fatalf("two conversations share their first 32 bytes: %q", prefix[:32])
		}
		seen[prefix[:32]] = true
	}
}

func TestSessionsSameOrderEveryRun(t *testing.T) {
	a, b := newConversations(3, 4), newConversations(3, 4)
	for i := 0; i < 30; i++ {
		pa, answeredA := a.nextPrompt()
		pb, answeredB := b.nextPrompt()
		answeredA()
		answeredB()
		if pa != pb {
			t.Fatalf("request %d differs between two runs:\n%q\n%q", i, pa[:48], pb[:48])
		}
	}
}

func TestSessionsWaitForAnswer(t *testing.T) {
	c := newConversations(2, 10)
	prefixOf := func(prompt string) string {
		prefix, _, _ := strings.Cut(prompt, " Question ")
		return prefix
	}

	first, firstAnswered := c.nextPrompt()
	second, _ := c.nextPrompt()
	if prefixOf(first) == prefixOf(second) {
		t.Fatal("a conversation asked again before its answer arrived")
	}

	third, _ := c.nextPrompt()
	if p := prefixOf(third); p == prefixOf(first) || p == prefixOf(second) {
		t.Fatal("a waiting conversation asked again")
	}

	firstAnswered()
	fourth, _ := c.nextPrompt()
	if prefixOf(fourth) != prefixOf(first) {
		t.Fatal("the answered conversation did not ask next")
	}
}

func TestFindPromptTimings(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"Blue\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{}}],\"timings\":{\"cache_n\":177,\"prompt_n\":7,\"prompt_ms\":75.2}}\n\n" +
		"data: [DONE]\n\n"
	got, ok := findPromptTimings([]byte(body))
	if !ok || got.CacheN != 177 || got.PromptN != 7 {
		t.Fatalf("got %+v ok=%v, want cache_n=177 prompt_n=7", got, ok)
	}

	if _, ok := findPromptTimings([]byte("data: {\"token\":\"hi\",\"worker\":\"w1\"}\n\ndata: [DONE]\n\n")); ok {
		t.Fatal("found timings in a stream that has none")
	}
}

func TestCachedPct(t *testing.T) {
	st := &stats{}
	if got := cachedPct(st); got != "" {
		t.Fatalf("no reports: got %q, want empty", got)
	}
	st.promptCached.Store(150)
	st.promptEvaluated.Store(50)
	if got := cachedPct(st); got != "75.0" {
		t.Fatalf("got %q, want 75.0", got)
	}
}
