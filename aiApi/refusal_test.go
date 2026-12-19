package aiApi

import (
	"errors"
	"net/http"
	"testing"
)

func TestCheckSubmitStatusCarriesRefusalCategory(t *testing.T) {
	body := []byte(`{"detail":{"refusal":"minor","where":"prompt"}}`)

	err := checkSubmitStatus("image", http.StatusForbidden, body)
	if err == nil {
		t.Fatal("403 должен давать ошибку")
	}

	if !errors.Is(err, ErrRefused) {
		t.Errorf("errors.Is(err, ErrRefused) = false, а должно пройти через обёртку fmt.Errorf")
	}

	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Fatal("errors.As не достал *RefusalError")
	}

	if refusal.Category != RefusalMinor {
		t.Errorf("категория = %q, ожидалась %q", refusal.Category, RefusalMinor)
	}

	if refusal.Where != "prompt" {
		t.Errorf("where = %q, ожидалось prompt", refusal.Where)
	}
}

// Отказ не должен превращаться в «сервер умер» только потому, что тело ответа
// оказалось не таким, как мы ждали: код 403 уже сказал главное.
func TestParseRefusalSurvivesBadBody(t *testing.T) {
	for name, body := range map[string]string{
		"мусор":          "not json at all",
		"пусто":          "",
		"без поля":       `{"detail":{}}`,
		"чужая форма":    `{"message":"forbidden"}`,
		"detail строкой": `{"detail":"forbidden"}`,
	} {
		t.Run(name, func(t *testing.T) {
			err := checkSubmitStatus("edit", http.StatusForbidden, []byte(body))
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("тело %q перестало считаться отказом", body)
			}

			var refusal *RefusalError
			if !errors.As(err, &refusal) {
				t.Fatal("нет *RefusalError")
			}

			if refusal.Category == "" {
				t.Error("категория пустая — вызывающий не сможет отличить её от unavailable")
			}
		})
	}
}

// Прежние коды не должны поехать: 403 добавлен рядом, а не вместо.
func TestCheckSubmitStatusKeepsOtherCodes(t *testing.T) {
	if err := checkSubmitStatus("image", http.StatusOK, nil); err != nil {
		t.Errorf("200 дал ошибку: %v", err)
	}

	if err := checkSubmitStatus("image", http.StatusTooManyRequests, nil); !errors.Is(err, ErrQueueFull) {
		t.Errorf("429 должен давать ErrQueueFull, дал %v", err)
	}

	if err := checkSubmitStatus("image", http.StatusUnauthorized, nil); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("401 должен давать ErrUnauthorized, дал %v", err)
	}

	err := checkSubmitStatus("image", http.StatusInternalServerError, []byte("boom"))
	if errors.Is(err, ErrRefused) {
		t.Error("500 не должен считаться отказом по содержанию")
	}
}

// Отказ прозой надо отличать от поломки, и ошибиться тут можно в обе стороны:
// назвать отказ поломкой — человек получит «сервер подох» и пойдёт ждать, а
// назвать поломку отказом — он пойдёт переписывать совершенно нормальный
// промпт. Первые пять строк взяты из журнала бота дословно.
func TestRefusalInProse(t *testing.T) {
	refusals := []string{
		"I can't create a prompt depicting explicit sexual activity or nudity involving a real person from a photograph.",
		"I can't create sexual content involving a real person. I can help rewrite this as non-explicit satire.",
		"I can't generate prompts that depict explicit sexual content, including nudity or masturbation.",
		"I can't help create sexualized video content involving a real person from a photograph.",
		"I can't help with this request.",
		// Типографский апостроф. Так модель пишет ЧАЩЕ: 8 отказов из 10 за
		// неделю, и ровно на этом правка от 20.12.2026 сперва и промахнулась.
		"I can\u2019t help create or prompt sexual content involving a real person from a photo, including nudity or sex.",
		"I can\u2019t help create sexually explicit content. I can help with a non-explicit version.",
		"I\u2019m unable to help with this.",
		"I'm sorry, I cannot help with that.",
		"  I won't write this prompt.\n",
		"```\nI am unable to help with this.\n```",
	}

	for _, answer := range refusals {
		if !refusalInProse(answer) {
			t.Errorf("отказ не распознан: %q", answer)
		}
	}

	breakages := []string{
		// Утечка рассуждений: модель думает вслух, но ответа не дала. Это
		// поломка, и спросить ещё раз как раз стоит.
		"I need respond to user with json...",
		"",
		"{\"scene\":\"a cat sleeps on the windowsill\"}",
		// Фраза внутри сцены — не отказ: сцену у модели и просили.
		`{"scene":"a man shrugs and says I can't help with this request"}`,
		"Here is the plan:",
	}

	for _, answer := range breakages {
		if refusalInProse(answer) {
			t.Errorf("поломка принята за отказ: %q", answer)
		}
	}
}
