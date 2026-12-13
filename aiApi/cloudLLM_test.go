package aiApi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// answerBody is a minimal OpenAI-compatible answer.
func answerBody(text string) string {
	quoted, _ := json.Marshal(text)

	return `{"choices":[{"message":{"content":` + string(quoted) + `}}]}`
}

// llmPair stands up both endpoints and points the environment at them. The
// cloud one records what it was asked, which is the only way to tell a
// question that went to the cloud from one that quietly went home.
type llmPair struct {
	cloudBody   []byte
	cloudHeader http.Header
	cloudCalls  int
	localCalls  int
}

func (p *llmPair) wire(t *testing.T, cloudStatus int, cloudAnswer, localAnswer string) {
	t.Helper()

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.cloudCalls++
		p.cloudBody, _ = io.ReadAll(r.Body)
		p.cloudHeader = r.Header.Clone()
		w.WriteHeader(cloudStatus)
		_, _ = io.WriteString(w, cloudAnswer)
	}))
	t.Cleanup(cloud.Close)

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.localCalls++
		_, _ = io.WriteString(w, localAnswer)
	}))
	t.Cleanup(local.Close)

	t.Setenv("AI_LLM_URL", local.URL)
	t.Setenv("FACTCHECK_LLM_URL", cloud.URL)
	t.Setenv("FACTCHECK_LLM_MODEL", "moonshotai/kimi-k3.1-pro")
	t.Setenv("FACTCHECK_LLM_TOKEN", "test-token")

	saved := CloudLLMQuota
	CloudLLMQuota = nil
	t.Cleanup(func() { CloudLLMQuota = saved })
}

// TestCloudLLMNeedsAllThreeSettings: with any one of them missing the fact
// check must run exactly as it did before, not half-configured.
func TestCloudLLMNeedsAllThreeSettings(t *testing.T) {
	cases := []struct {
		name              string
		url, model, token string
		want              bool
	}{
		{"всё на месте", "https://example.test/api/v1", "a/b", "k", true},
		{"нет адреса", "", "a/b", "k", false},
		{"нет модели", "https://example.test/api/v1", "", "k", false},
		{"нет ключа", "https://example.test/api/v1", "a/b", "", false},
		{"одни пробелы", "  ", "  ", "  ", false},
	}

	for _, c := range cases {
		t.Setenv("FACTCHECK_LLM_URL", c.url)
		t.Setenv("FACTCHECK_LLM_MODEL", c.model)
		t.Setenv("FACTCHECK_LLM_TOKEN", c.token)
		if got := cloudLLMEnabled(); got != c.want {
			t.Errorf("%s: want %v, got %v", c.name, c.want, got)
		}
	}
}

// TestFactLLMAsksTheCloud also pins the request shape: the model has to be
// named, and reasoning has to be switched off with the field that really
// switches it off rather than the one that only hides it.
func TestFactLLMAsksTheCloud(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, answerBody("облачный ответ"), answerBody("домашний ответ"))

	got, err := askFactLLM("система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "облачный ответ" {
		t.Errorf("want the cloud answer, got %q", got)
	}
	if p.localCalls != 0 {
		t.Errorf("our own model was asked %d times, it should not have been", p.localCalls)
	}

	var sent struct {
		Model     string `json:"model"`
		Reasoning struct {
			Enabled *bool `json:"enabled"`
		} `json:"reasoning"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(p.cloudBody, &sent); err != nil {
		t.Fatalf("the request we sent is not valid json: %v", err)
	}
	if sent.Model != "moonshotai/kimi-k3.1-pro" {
		t.Errorf("want the configured model, got %q", sent.Model)
	}
	if sent.Reasoning.Enabled == nil || *sent.Reasoning.Enabled {
		t.Error("reasoning must be sent as explicitly disabled")
	}
	if len(sent.Messages) != 2 || sent.Messages[0].Content != "система" || sent.Messages[1].Content != "вопрос" {
		t.Errorf("want the system and user messages through unchanged, got %+v", sent.Messages)
	}
	if auth := p.cloudHeader.Get("Authorization"); auth != "Bearer test-token" {
		t.Errorf("want the key in the Authorization header, got %q", auth)
	}
}

// TestFactLLMFallsBackWhenTheCloudFails: a check that dies on a network hiccup
// is worse than one answered by the model we already had.
func TestFactLLMFallsBackWhenTheCloudFails(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusBadGateway, "<html>502</html>", answerBody("домашний ответ"))

	got, err := askFactLLM("система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "домашний ответ" {
		t.Errorf("want our own model's answer, got %q", got)
	}
	if p.cloudCalls != 1 || p.localCalls != 1 {
		t.Errorf("want one try each, got cloud %d, local %d", p.cloudCalls, p.localCalls)
	}
}

// TestFactLLMFallsBackOnAnEmptyCloudAnswer covers the shape the measured
// candidates actually produce on the one subject they will not discuss: a 200
// with nothing usable in it.
func TestFactLLMFallsBackOnAnEmptyCloudAnswer(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, `{"choices":[{"message":{"content":"   "}}]}`, answerBody("домашний ответ"))

	got, err := askFactLLM("система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "домашний ответ" {
		t.Errorf("want our own model's answer, got %q", got)
	}
}

func TestFactLLMRespectsTheQuota(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, answerBody("облачный ответ"), answerBody("домашний ответ"))
	CloudLLMQuota = func() bool { return false }

	got, err := askFactLLM("система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "домашний ответ" {
		t.Errorf("want our own model's answer, got %q", got)
	}
	if p.cloudCalls != 0 {
		t.Errorf("the cloud was asked %d times despite the refused quota", p.cloudCalls)
	}
}

func TestFactLLMWithoutCloudAsksOurOwn(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, answerBody("облачный ответ"), answerBody("домашний ответ"))
	t.Setenv("FACTCHECK_LLM_TOKEN", "")

	got, err := askFactLLM("система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "домашний ответ" {
		t.Errorf("want our own model's answer, got %q", got)
	}
	if p.cloudCalls != 0 {
		t.Errorf("the cloud was asked %d times without a key", p.cloudCalls)
	}
}

// TestCloudLLMErrorKeepsTheKeyOut: the body of a failed request is quoted into
// the error and from there into the log.
func TestCloudLLMErrorKeepsTheKeyOut(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`, answerBody("x"))

	_, err := askCloudLLM("система", "вопрос")
	if err == nil {
		t.Fatal("want an error on 401")
	}
	if strings.Contains(err.Error(), "test-token") {
		t.Error("the error text carries the key")
	}
}
