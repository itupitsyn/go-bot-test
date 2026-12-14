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

// Every question the bot asks a language model goes to a cloud model, with our
// own as the fallback. It started with the fact check on 13.12.2026 and covers
// everything since: the owner's call, taken after a blind comparison in which
// our own model's jokes were picked last of five.
//
// Measured 13.12.2026 over routerai.ru. Volume is from our own llama-server's
// log over 32.8 days — 3333 requests, 1.384M input and 0.308M output tokens a
// month, moderation and the avatar included:
//
//	moonshotai/kimi-k3.1-pro  23 tok/s, ~306 RUB/month at that volume
//	deepseek/deepseek-v4.1-flash  78 tok/s, ~20 RUB/month, invented a fact
//	z-ai/glm-5.4  leaks mid-sentence ("Оба знака ruled Венерой") — rejected
//
// Kimi costs what it costs because its output is 871.82 RUB per million tokens
// against 30 for the flash model; at our 0.308M that is 269 of the 306. The
// owner chose it on taste, knowing the bill is about what the freed cards save
// in electricity and that it is no faster than the model it replaces.
//
// Which one is used is config, not code: CLOUD_LLM_MODEL.
//
// Two measured reasons the fallback below is not decoration. Every candidate
// refuses or evades one subject — what happened on Tiananmen Square in 1989 —
// and states Beijing's position on Taiwan and Xinjiang as fact, where our own
// model has no such hole. And on long Russian text Kimi drops an English word
// about once in six answers ("легче, чем solitary усилие" in an astrology
// forecast), which is why callers that must stay in one language check the
// answer themselves rather than trust the prompt.
const (
	// cloudLLMTimeout covers one cloud question. Longer than llmTimeout: the
	// fastest measured candidate does 78 tok/s and the slowest 23, and the
	// longest answers we ask for (a fact check's JSON, a forecast) take ~26 s.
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
//
// The FACTCHECK_LLM_* names are still read: they went to the bot host before
// this file covered anything but the fact check, and a deploy that silently
// stopped finding them would fall back to our own model without an error —
// visible only as a bill that stops growing.
func cloudLLMConfig() (base, model, token string) {
	return strings.TrimRight(cloudLLMSetting("URL"), "/"),
		cloudLLMSetting("MODEL"),
		cloudLLMSetting("TOKEN")
}

func cloudLLMSetting(name string) string {
	if value := strings.TrimSpace(os.Getenv("CLOUD_LLM_" + name)); value != "" {
		return value
	}

	return strings.TrimSpace(os.Getenv("FACTCHECK_LLM_" + name))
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
	_, model, _ := cloudLLMConfig()

	return askCloudModel(model, systemPrompt, userText)
}

// askCloudModel asks one named model at the configured endpoint. The model is
// separate from the rest of the config because the spare model below is asked
// through the same account and the same key — only the name differs.
func askCloudModel(model, systemPrompt, userText string) (string, error) {
	base, _, token := cloudLLMConfig()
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

	return postCloud(body)
}

// postCloudFirst sends a request that is already built — one with an image in
// it — to the cloud model, and to our own when the cloud cannot answer. The
// body is the one our own model takes, so the model name and the reasoning
// switch are put in here and reasoning_effort, which is our server's, is taken
// out.
func postCloudFirst(task string, requestBody []byte) (string, error) {
	if !cloudLLMEnabled() {
		return postLLM(requestBody)
	}
	if CloudLLMQuota != nil && !CloudLLMQuota() {
		log.Printf("%s: cloud llm budget is spent, asking our own model", task)

		return postLLM(requestBody)
	}

	_, model, _ := cloudLLMConfig()

	var request map[string]any
	err := json.Unmarshal(requestBody, &request)
	if err == nil {
		request["model"] = model
		request["reasoning"] = map[string]bool{"enabled": false}
		delete(request, "reasoning_effort")

		var body []byte
		body, err = json.Marshal(request)
		if err == nil {
			var answer string
			answer, err = postCloud(body)
			if err == nil {
				return answer, nil
			}
		}
	}

	log.Printf("[warn] %s: cloud llm failed, asking our own model: %v", task, err)

	return postLLM(requestBody)
}

// postCloud sends one request body to the configured endpoint.
func postCloud(body []byte) (string, error) {
	base, _, token := cloudLLMConfig()
	if base == "" || token == "" {
		return "", fmt.Errorf("cloud llm is not configured")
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

// askCloudFirst is what every caller asks. It tries the cloud model and falls
// back to our own on any failure, because an answer from the model we already
// had beats no answer at all on a network hiccup.
//
// task names the caller ("translation", "fact check", ...) and exists only for
// the log: the fallback is silent to the person, and with eight callers sharing
// this path a line saying only "cloud llm failed" would not say whose video
// prompt came from the other model.
func askCloudFirst(task, systemPrompt, userText string) (string, error) {
	if !cloudLLMEnabled() {
		return askLLM(systemPrompt, userText)
	}
	if CloudLLMQuota != nil && !CloudLLMQuota() {
		log.Printf("%s: cloud llm budget is spent, asking our own model", task)

		return askLLM(systemPrompt, userText)
	}

	answer, err := askCloudLLM(systemPrompt, userText)
	if err == nil {
		return answer, nil
	}

	// A spare cloud model, asked before our own. Our own host is being switched
	// off now that everything runs in the cloud, so a fallback that only knows
	// how to reach it is a fallback to nothing: one provider's bad minute would
	// take out translation, prompts, summaries and the fact check at once. The
	// spare is config, not code — CLOUD_LLM_FALLBACK_MODEL. Measured candidate:
	// deepseek/deepseek-v4.1-flash, ~20 RUB/month at our volume, Russian clean.
	if spare := cloudLLMSetting("FALLBACK_MODEL"); spare != "" {
		log.Printf("[warn] %s: cloud llm failed, asking %s: %v", task, spare, err)

		spareAnswer, spareErr := askCloudModel(spare, systemPrompt, userText)
		if spareErr == nil {
			return spareAnswer, nil
		}

		err = fmt.Errorf("%w; spare %s also failed: %v", err, spare, spareErr)
	}

	log.Printf("[warn] %s: cloud llm failed, asking our own model: %v", task, err)

	return askLLM(systemPrompt, userText)
}
