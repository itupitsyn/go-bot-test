package aiApi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ErrRefused means the generation service's content filter turned the request
// down before it reached a card. It is neither a failure nor a queue problem,
// so the words shown to the person have to differ from both.
var ErrRefused = errors.New("the generation service refused the content")

// Refusal categories, exactly as the service spells them.
const (
	// RefusalSexual: adult material. Worth a polite phrase and nothing more.
	RefusalSexual = "sexual"
	// RefusalMinor: the request involved a minor. A different weight of event
	// entirely — this one is worth looking at by hand.
	RefusalMinor = "minor"
	// RefusalUnavailable: the filter itself did not answer and the service
	// refused on the safe side. OUR breakage, not the person's content, so it
	// must never be reported as "I don't work with such content" — that would
	// be a lie and would send them off rewriting a perfectly fine prompt.
	RefusalUnavailable = "unavailable"
	// RefusalLLM is not the service's word but ours: the cloud llm's own
	// filter cut the answer off, so the request never got to the service.
	RefusalLLM = "llm"
)

// llmFilterReason is the finish_reason of an answer the llm provider's content
// filter stopped. It comes with status 200 and, as seen on 17.12.2026, an
// empty text.
const llmFilterReason = "content_filter"

// refusalOpeners are the words the model itself says no with. The provider's
// own filter is the quiet one (llmFilterReason, empty text); the model answers
// in prose, and prose arrives as a perfectly successful request.
//
// Taken from the journal, not imagined: every refusal between 15.12.2026 and
// 17.12.2026 opened with one of these — "I can't create a prompt depicting…",
// "I can't generate prompts that depict…", "I can't help create sexualized
// video content…", "I can't help with this request."
var refusalOpeners = []string{
	"i can't", "i cannot", "i can not",
	"i won't", "i will not",
	"i'm unable", "i am unable",
	"i'm not able", "i am not able",
	"i don't create", "i do not create",
	"i'm not going to", "i am not going to",
}

// apostrophes are the shapes "can't" gets written with. This is not pedantry
// and it is not free: between 14.12.2026 and 20.12.2026 the model wrote
// "I can’t" with the typographic one eight times against twice with the plain
// quote, so a check that knew only the keyboard apostrophe would have let four
// refusals out of five through as "the server died" — which is exactly what it
// did on 20.12.2026 at 02:14, ten minutes before this line was written.
var apostrophes = strings.NewReplacer(
	"\u2019", "'", // ’ right single quotation mark
	"\u2018", "'", // ‘ left single quotation mark
	"\u02bc", "'", // ʼ modifier letter apostrophe
	"\u00b4", "'", // ´ acute accent
	"\uff07", "'", // ＇ fullwidth apostrophe
	"`", "'",
)

// refusalApologies may stand in front of the refusal proper.
var refusalApologies = []string{
	"i'm sorry,", "i am sorry,", "sorry,", "unfortunately,",
	"i'm sorry.", "i am sorry.", "sorry.",
}

// refusalInProse tells a refusal from a breakage when an answer that was meant
// to be json is not.
//
// Only the opening words count. A refusal starts with them, while a scene that
// merely mentions the phrase has it somewhere in the middle — and a scene is
// what the model is asked for, so mentioning it is allowed.
func refusalInProse(answer string) bool {
	text := apostrophes.Replace(strings.ToLower(strings.TrimSpace(unfence(answer))))

	for _, apology := range refusalApologies {
		if strings.HasPrefix(text, apology) {
			text = strings.TrimSpace(strings.TrimPrefix(text, apology))

			break
		}
	}

	for _, opener := range refusalOpeners {
		if strings.HasPrefix(text, opener) {
			return true
		}
	}

	return false
}

// RefusalError carries the category so the caller can tell those three apart.
type RefusalError struct {
	Category string
	Where    string // prompt | image
}

func (e *RefusalError) Error() string {
	return fmt.Sprintf("content refused: %s (%s)", e.Category, e.Where)
}

// Unwrap lets errors.Is(err, ErrRefused) work through the fmt.Errorf wrapping
// that checkSubmitStatus adds, while errors.As still gets the category.
func (e *RefusalError) Unwrap() error { return ErrRefused }

// parseRefusal reads the service's body: {"detail":{"refusal":"sexual",
// "where":"prompt"}}.
//
// A body we cannot parse is still a refusal. The status code has already said
// so, and falling back to "the server died" would tell the person something
// untrue about a request that was simply declined.
func parseRefusal(body []byte) *RefusalError {
	var payload struct {
		Detail struct {
			Refusal string `json:"refusal"`
			Where   string `json:"where"`
		} `json:"detail"`
	}

	if err := json.Unmarshal(body, &payload); err != nil || payload.Detail.Refusal == "" {
		return &RefusalError{Category: "unknown"}
	}

	return &RefusalError{Category: payload.Detail.Refusal, Where: payload.Detail.Where}
}

// refusalStatus is the code the service answers with. Kept next to the parser
// so the two cannot drift apart.
const refusalStatus = http.StatusForbidden
