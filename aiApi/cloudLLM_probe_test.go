package aiApi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// A probe, not a test: it asks the live cloud model the fact check's own
// questions. The search is the fake one from factCheck_test.go, because the
// search is not what changed — what changed is which model reads the snippets,
// and the question is whether it answers in JSON the chain can use and whether
// its quotes survive the check that they really are in the snippet they name.
//
//	AI_CLOUD_LLM_PROBE=1 FACTCHECK_LLM_URL=... FACTCHECK_LLM_MODEL=... FACTCHECK_LLM_TOKEN=... go test ./aiApi/ -run TestCloudLLMFactProbe -v -timeout 15m
//
// Our own model is wired to an address that refuses connections, so a fallback
// cannot pass quietly: it shows up as a failed check.
func TestCloudLLMFactProbe(t *testing.T) {
	if os.Getenv("AI_CLOUD_LLM_PROBE") == "" {
		t.Skip("probe: set AI_CLOUD_LLM_PROBE=1")
	}
	if !cloudLLMEnabled() {
		t.Fatal("probe: FACTCHECK_LLM_URL, FACTCHECK_LLM_MODEL and FACTCHECK_LLM_TOKEN must be set")
	}

	cases := []struct {
		name     string
		world    *factWorld
		claim    string
		expected FactVerdict
	}{
		{
			// Brave alone: searxTwo carries a blog claiming the opposite on
			// purpose, and with it in the pile the honest verdict is not
			// "confirmed" but "conflicting" — the case below.
			"источники подтверждают",
			&factWorld{searxBody: searxEmpty, braveBody: braveOne},
			"James Talarico defeated Ken Paxton in Texas.",
			FactConfirmed,
		},
		{
			"источники спорят",
			&factWorld{searxBody: searxTwo, braveBody: braveOne},
			"James Talarico defeated Ken Paxton in Texas.",
			FactConflicting,
		},
		{
			"источники опровергают",
			&factWorld{searxBody: searxEmpty, braveBody: braveOne},
			"Ken Paxton defeated James Talarico in Texas.",
			FactRefuted,
		},
		{
			"проверять нечего",
			&factWorld{searxBody: searxEmpty},
			"у меня лапки",
			FactNotCheckable,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			searx := httptest.NewServer(http.HandlerFunc(c.world.searx))
			t.Cleanup(searx.Close)
			brave := httptest.NewServer(http.HandlerFunc(c.world.brave))
			t.Cleanup(brave.Close)

			t.Setenv("FACTCHECK_SEARCH_URL", searx.URL)
			t.Setenv("BRAVE_SEARCH_URL", brave.URL)
			t.Setenv("BRAVE_SEARCH_KEY", "test-key")
			// Port 1 is not listening: our own model must not quietly cover
			// for the cloud one here.
			t.Setenv("AI_LLM_URL", "http://127.0.0.1:1")

			savedQuota, savedTurns := BraveQuota, searchTurns
			t.Cleanup(func() { BraveQuota, searchTurns = savedQuota, savedTurns })
			BraveQuota = allow
			noPacing(t)

			started := time.Now()
			check, err := checkFact(c.claim, time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatalf("check failed: %v", err)
			}

			t.Logf("вердикт %s (ожидали %s), цитат %d, за %s",
				check.Verdict, c.expected, len(check.Evidence), time.Since(started).Round(time.Second))
			for _, e := range check.Evidence {
				relation := "contradicts"
				if e.Supports {
					relation = "supports"
				}
				t.Logf("  [%s] %s — %s", relation, e.Quote, e.URL)
			}
			if check.Primary != nil {
				t.Logf("  первоисточник: %s", check.Primary.URL)
			}
			if check.Verdict != c.expected {
				t.Errorf("want %s, got %s", c.expected, check.Verdict)
			}
		})
	}
}
