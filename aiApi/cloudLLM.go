package aiApi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// The fact check may ask a cloud model instead of our own. Nothing else does:
// translation and prompt enhancement sit in the hot path before a generation,
// where a network round trip buys nothing, and the fact check is the one place
// where the person is already waiting ~40 s for an answer and where being right
// matters more than being fast.
//
// Measured 13.12.2026 over routerai.ru on our own probes (21 prompts for
// language leaking, 18 for refusals):
//
//	moonshotai/kimi-k3.1-pro  no real language leaking, 23 tok/s, ~136 RUB/month
//	deepseek/deepseek-v4.1-flash  the same, 78 tok/s, ~10 RUB/month
//	z-ai/glm-5.4  leaks mid-sentence ("Оба знака ruled Венерой") — rejected
//
// Which one is used is config, not code: FACTCHECK_LLM_MODEL. All of them
// refuse or evade one subject — what happened on Tiananmen Square in 1989 —
// and state Beijing's position on Taiwan and Xinjiang as fact. That is why the
// fallback below is not decoration: on a claim about those, the cloud model may
// return nothing usable, and our own model has no such hole.
const (
	// cloudLLMTimeout covers one cloud question. Longer than llmTimeout: the
	// fastest measured candidate does 78 tok/s and the slowest 23, and a fact
	// check asks for a few hundred tokens of JSON.
	cloudLLMTimeout = 2 * time.Minute
)

var cloudLLMClient = &http.Client{Timeout: cloudLLMTimeout}

// CloudLLMQuota, when set, is asked before every cloud question and may refuse
// it; the question then goes to our own model. Unlike Brave, a missing hook is
// safe here: the account is prepaid, so the bill cannot run past what was put
// on it. The hook is for spending the balance at a chosen pace, not for
// avoiding a surprise invoice.
var CloudLLMQuota func() bool

// cloudLLMConfig is read per request, not cached, so the model can be changed
// in the environment without rebuilding the image.
func cloudLLMConfig() (base, model, token string) {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("FACTCHECK_LLM_URL")), "/"),
		strings.TrimSpace(os.Getenv("FACTCHECK_LLM_MODEL")),
		strings.TrimSpace(os.Getenv("FACTCHECK_LLM_TOKEN"))
}

// cloudLLMEnabled says whether a cloud model is configured at all. With any of
// the three missing the fact check runs exactly as it did before.
func cloudLLMEnabled() bool {
	base, model, token := cloudLLMConfig()

	return base != "" && model != "" && token != ""
}

type cloudMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type cloudRequest struct {
	Model    string         `json:"model"`
	Messages []cloudMessage `json:"messages"`
	Stream   bool           `json:"stream"`
	// Reasoning off, and off for real. include_reasoning:false only hides the
	// thinking and still bills it: measured 13.12.2026, 20 output tokens
	// against 8 for the same question with this field. The fact check wants
	// JSON, not deliberation.
	Reasoning struct {
		Enabled bool `json:"enabled"`
	} `json:"reasoning"`
}

// askCloudLLM asks the configured cloud model one question.
func askCloudLLM(systemPrompt, userText string) (string, error) {
	base, model, token := cloudLLMConfig()
	if base == "" || model == "" || token == "" {
		return "", fmt.Errorf("cloud llm is not configured")
	}

	body, err := json.Marshal(cloudRequest{
		Model: model,
		Messages: []cloudMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userText},
		},
	})
	if err != nil {
		return "", err
	}

	request, err := http.NewRequest(http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)

	res, err := cloudLLMClient.Do(request)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	resBytes, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}

	// The body is quoted in the error, so it must never carry the key back. It
	// does not: the key travels in a header, and an endpoint that echoed it
	// would be the thing to fix, not to hide.
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cloud llm request failed with status %d: %s", res.StatusCode, string(resBytes))
	}

	return contentOf(resBytes)
}

// askFactLLM is what the fact check asks. It tries the cloud model and falls
// back to our own on any failure, because a check that dies on a network
// hiccup is worse than a check answered by the model we already had.
//
// The fallback is silent to the person on purpose: both models run the same
// prompts, and the verdict is arithmetic over quotes verified against the
// snippets they are attributed to (validEvidence), so neither model can
// confirm anything on its own say-so. Which one answered is in the log.
func askFactLLM(systemPrompt, userText string) (string, error) {
	if !cloudLLMEnabled() {
		return askLLM(systemPrompt, userText)
	}
	if CloudLLMQuota != nil && !CloudLLMQuota() {
		log.Println("fact check: cloud llm budget is spent, asking our own model")

		return askLLM(systemPrompt, userText)
	}

	answer, err := askCloudLLM(systemPrompt, userText)
	if err == nil {
		return answer, nil
	}

	log.Println("[warn] fact check: cloud llm failed, asking our own model:", err)

	return askLLM(systemPrompt, userText)
}
