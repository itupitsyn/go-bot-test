package aiApi

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	t.Setenv("CLOUD_LLM_URL", cloud.URL)
	t.Setenv("CLOUD_LLM_MODEL", "moonshotai/kimi-k3.1-pro")
	t.Setenv("CLOUD_LLM_TOKEN", "test-token")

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
		t.Setenv("CLOUD_LLM_URL", c.url)
		t.Setenv("CLOUD_LLM_MODEL", c.model)
		t.Setenv("CLOUD_LLM_TOKEN", c.token)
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

	got, err := askCloudFirst("test", "система", "вопрос")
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

	got, err := askCloudFirst("test", "система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "домашний ответ" {
		t.Errorf("want our own model's answer, got %q", got)
	}
	if p.cloudCalls != cloudLLMAttempts || p.localCalls != 1 {
		t.Errorf("want %d cloud tries and one local, got cloud %d, local %d",
			cloudLLMAttempts, p.cloudCalls, p.localCalls)
	}
}

// TestGatewayRefusalIsAskedAgain and the test below it are the two halves of
// the rule added on 15.12.2026, after one dropped connection to routerai cost
// a person their video: a failure that never reached a model is repeated, and
// one that did is not. Telling them apart is the whole point — repeating a
// question the model already answered pays for it twice.
func TestGatewayRefusalIsAskedAgain(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusServiceUnavailable, "<html>503</html>", answerBody("домашний ответ"))

	_, err := askCloudFirst("test", "система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if p.cloudCalls != cloudLLMAttempts {
		t.Errorf("want the cloud asked %d times, got %d", cloudLLMAttempts, p.cloudCalls)
	}
}

func TestAnAnsweredRefusalIsNotAskedAgain(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusPaymentRequired, `{"error":"the balance is spent"}`, answerBody("домашний ответ"))

	_, err := askCloudFirst("test", "система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if p.cloudCalls != 1 {
		t.Errorf("want the cloud asked once, got %d", p.cloudCalls)
	}
}

// TestAFilteredPlanIsARefusal is the answer of 17.12.2026: status 200, an empty
// text and finish_reason "content_filter". The bot took it for a breakage, asked
// twice more and told the person the server had died.
func TestAFilteredPlanIsARefusal(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK,
		`{"choices":[{"finish_reason":"content_filter","index":0,"message":{"content":"","refusal":null,"role":"assistant"}}]}`,
		answerBody("домашний ответ"))

	_, _, err := buildVideoPrompt("кот спит на подоконнике", 5, "")

	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Category != RefusalLLM {
		t.Fatalf("want a refusal of the llm, got %v", err)
	}
	if p.cloudCalls != 1 || p.localCalls != 0 {
		t.Errorf("want one cloud question and no local one, got cloud %d, local %d",
			p.cloudCalls, p.localCalls)
	}

	_, err = postCloudFirst("test", []byte(`{"messages":[]}`))
	if !errors.Is(err, ErrRefused) || p.localCalls != 0 {
		t.Errorf("a question with a picture must be refused too, got %v, local %d", err, p.localCalls)
	}
}

// TestASpokenRefusalIsARefusal is the other half of the same day. Seven times
// on 17.12.2026 the model did not go quiet — it answered in words, and words
// are not json, so the bot called it a breakage, asked a second time, got the
// same answer and told the person the server had died.
func TestASpokenRefusalIsARefusal(t *testing.T) {
	spoken := "I can't create a prompt depicting explicit sexual activity or " +
		"nudity involving a real person from a photograph. I can help rewrite " +
		"this as non-explicit political satire."

	p := &llmPair{}
	p.wire(t, http.StatusOK, answerBody(spoken), answerBody("домашний ответ"))

	_, _, err := buildVideoPrompt("кот спит на подоконнике", 5, "")

	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Category != RefusalLLM {
		t.Fatalf("want a refusal of the llm, got %v", err)
	}

	// Asking again is the part that cost the person the wait: the same words
	// get the same answer, so the question must not be repeated at all.
	if p.cloudCalls != 1 || p.localCalls != 0 {
		t.Errorf("want one cloud question and no local one, got cloud %d, local %d",
			p.cloudCalls, p.localCalls)
	}
}

// TestADroppedConnectionIsWorthAnotherTry covers the failure that actually
// happened: not a status at all, but a connection the bot host could not open
// for half a minute.
func TestADroppedConnectionIsWorthAnotherTry(t *testing.T) {
	dropped := &url.Error{Op: "Post", URL: "https://routerai.ru/api/v1/chat/completions",
		Err: &net.OpError{Op: "dial", Err: errors.New("i/o timeout")}}
	if !worthAskingAgain(dropped) {
		t.Error("a connection that was never opened must be worth another try")
	}

	// A connection that broke while the answer was coming back is a different
	// thing: the model may have written it, and the bill may already have it.
	broken := &url.Error{Op: "Post", URL: "https://routerai.ru/api/v1/chat/completions",
		Err: &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}}
	if worthAskingAgain(broken) {
		t.Error("an answer that broke in flight must not be asked for again")
	}
}

// TestFactLLMFallsBackOnAnEmptyCloudAnswer covers the shape the measured
// candidates actually produce on the one subject they will not discuss: a 200
// with nothing usable in it.
func TestFactLLMFallsBackOnAnEmptyCloudAnswer(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, `{"choices":[{"message":{"content":"   "}}]}`, answerBody("домашний ответ"))

	got, err := askCloudFirst("test", "система", "вопрос")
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

	got, err := askCloudFirst("test", "система", "вопрос")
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
	// Both names: an empty CLOUD_LLM_TOKEN alone would still find a key in
	// FACTCHECK_LLM_TOKEN, which cloudLLMSetting reads on purpose.
	t.Setenv("CLOUD_LLM_TOKEN", "")
	t.Setenv("FACTCHECK_LLM_TOKEN", "")

	got, err := askCloudFirst("test", "система", "вопрос")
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

// TestSpareCloudModelIsAskedBeforeOurOwn: with our own host switched off, a
// fallback that only knows how to reach it is a fallback to nothing.
func TestSpareCloudModelIsAskedBeforeOurOwn(t *testing.T) {
	var asked []string
	localCalls := 0

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &sent)
		asked = append(asked, sent.Model)

		// The first model is down, the spare answers.
		if len(asked) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"model is overloaded"}`)

			return
		}
		_, _ = io.WriteString(w, answerBody("запасной ответ"))
	}))
	t.Cleanup(cloud.Close)

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		localCalls++
		_, _ = io.WriteString(w, answerBody("домашний ответ"))
	}))
	t.Cleanup(local.Close)

	t.Setenv("AI_LLM_URL", local.URL)
	t.Setenv("CLOUD_LLM_URL", cloud.URL)
	t.Setenv("CLOUD_LLM_MODEL", "moonshotai/kimi-k3.1-pro")
	t.Setenv("CLOUD_LLM_TOKEN", "test-token")
	t.Setenv("CLOUD_LLM_FALLBACK_MODEL", "deepseek/deepseek-v4.1-flash")

	saved := CloudLLMQuota
	CloudLLMQuota = nil
	t.Cleanup(func() { CloudLLMQuota = saved })

	got, err := askCloudFirst("test", "система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "запасной ответ" {
		t.Errorf("want the spare model's answer, got %q", got)
	}
	if len(asked) != 2 || asked[1] != "deepseek/deepseek-v4.1-flash" {
		t.Errorf("models asked: %v, want the spare second", asked)
	}
	if localCalls != 0 {
		t.Errorf("our own model was asked %d times though the spare answered", localCalls)
	}
}

// TestCloudLLMStillReadsTheOldNames: FACTCHECK_LLM_* went to the bot host
// before the cloud covered anything but the fact check. Dropping them would
// move every question back to our own model with no error anywhere — the kind
// of outage that shows up only as a bill that stopped growing.
func TestCloudLLMStillReadsTheOldNames(t *testing.T) {
	p := &llmPair{}
	p.wire(t, http.StatusOK, answerBody("облачный ответ"), answerBody("домашний ответ"))

	cloudURL := os.Getenv("CLOUD_LLM_URL")
	t.Setenv("CLOUD_LLM_URL", "")
	t.Setenv("CLOUD_LLM_MODEL", "")
	t.Setenv("CLOUD_LLM_TOKEN", "")
	t.Setenv("FACTCHECK_LLM_URL", cloudURL)
	t.Setenv("FACTCHECK_LLM_MODEL", "moonshotai/kimi-k3.1-pro")
	t.Setenv("FACTCHECK_LLM_TOKEN", "test-token")

	got, err := askCloudFirst("test", "система", "вопрос")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if got != "облачный ответ" {
		t.Errorf("want the cloud's answer under the old names, got %q", got)
	}
	if p.cloudCalls != 1 {
		t.Errorf("the cloud was asked %d times under the old names, want 1", p.cloudCalls)
	}
}

// TestCloudLLMPrefersTheNewNames: with both sets present the new ones win, so
// the host can be moved to CLOUD_LLM_* without first deleting the old lines.
func TestCloudLLMPrefersTheNewNames(t *testing.T) {
	t.Setenv("CLOUD_LLM_MODEL", "новая/модель")
	t.Setenv("FACTCHECK_LLM_MODEL", "старая/модель")

	if got := cloudLLMSetting("MODEL"); got != "новая/модель" {
		t.Errorf("want the new name to win, got %q", got)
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

// TestVideoPhotoIsDescribedInTheCloud: our own model is switched off since
// 13.12.2026, and a photo it was still asked about went undescribed every time.
func TestVideoPhotoIsDescribedInTheCloud(t *testing.T) {
	var pair llmPair
	pair.wire(t, http.StatusOK, answerBody("A cat sleeps on a windowsill."), answerBody("local"))

	got := describeVideoPhoto([]byte("\x89PNG\r\n\x1a\n fake image"))
	if got != "A cat sleeps on a windowsill." {
		t.Fatalf("описание не из облака: %q", got)
	}
	if pair.cloudCalls != 1 || pair.localCalls != 0 {
		t.Fatalf("облако %d, своя модель %d", pair.cloudCalls, pair.localCalls)
	}

	var sent map[string]any
	if err := json.Unmarshal(pair.cloudBody, &sent); err != nil {
		t.Fatalf("в облако ушёл не json: %v", err)
	}
	if sent["model"] != "moonshotai/kimi-k3.1-pro" {
		t.Errorf("модель не указана: %v", sent["model"])
	}
	if _, ok := sent["reasoning_effort"]; ok {
		t.Error("reasoning_effort нашего сервера ушёл в облако")
	}
	if !strings.Contains(string(pair.cloudBody), `"enabled":false`) {
		t.Errorf("рассуждение не выключено: %s", pair.cloudBody)
	}
	if !strings.Contains(string(pair.cloudBody), "data:image/png;base64,") {
		t.Error("картинка не доехала")
	}
}

func TestVideoPhotoFallsBackWhenTheCloudFails(t *testing.T) {
	var pair llmPair
	pair.wire(t, http.StatusBadGateway, "bad gateway", answerBody("A dog runs on a beach."))

	if got := describeVideoPhoto([]byte("\x89PNG\r\n\x1a\n fake image")); got != "A dog runs on a beach." {
		t.Fatalf("своя модель не выручила: %q", got)
	}
	if pair.localCalls != 1 {
		t.Errorf("своя модель спрошена %d раз", pair.localCalls)
	}
}
