package providers

import "testing"

func TestParseAntigravityCLI(t *testing.T) {
	input := "Gemini Models\tWeekly Limit Remaining\t0%\t2026-12-07T18:23:45Z\n" +
		"Claude and GPT models\tWeekly Limit Remaining\t100%\t2026-12-07T19:12:26Z\n" +
		"bad\tWeekly\tunknown\t2026-12-07T19:12:26Z\n"
	got := parseAntigravityCLI([]byte(input))
	if len(got) != 2 {
		t.Fatalf("got %d meters, want 2", len(got))
	}
	if got[0].ID != "gemini_models_weekly" || got[0].Label != "Gemini" || got[0].Percent != 100 || got[0].ResetsAt == nil {
		t.Fatalf("Gemini weekly quota not parsed: %+v", got[0])
	}
	if got[1].ID != "claude_and_gpt_models_weekly" || got[1].Label != "Others" || got[1].Percent != 0 {
		t.Fatalf("third-party weekly quota not parsed: %+v", got[1])
	}
}

func TestParseAntigravitySummaryDoesNotInventWindows(t *testing.T) {
	got := parseAntigravitySummary([]byte(`{"response":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","window":"weekly","remainingFraction":0,"resetTime":"2026-12-07T18:23:45Z"}]}]}}`))
	if len(got) != 1 || got[0].ID != "gemini_models_weekly" || got[0].Label != "Gemini" || got[0].Percent != 100 {
		t.Fatalf("unexpected summary: %+v", got)
	}
}
