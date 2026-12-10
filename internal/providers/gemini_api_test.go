package providers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fernandoduro/bingofuel/internal/config"
	"github.com/fernandoduro/bingofuel/internal/model"
)

func TestGeminiAPIWindows(t *testing.T) {
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is required for the state.db fixture")
	}
	profile := t.TempDir()
	db := filepath.Join(profile, "state.db")
	schema := `
CREATE TABLE session_model_usage (
	session_id TEXT, model TEXT, billing_provider TEXT, api_call_count INTEGER,
	input_tokens INTEGER, cache_read_tokens INTEGER, cache_write_tokens INTEGER,
	first_seen REAL, last_seen REAL
);
INSERT INTO session_model_usage VALUES
 ('older', 'gemini-3.5-flash-lite', 'gemini', 300, 200000, 0, 0, unixepoch('2026-12-10 07:57:00'), unixepoch('2026-12-10 08:00:05')),
 ('today', 'gemini-3.5-flash-lite', 'gemini', 5, 20000, 0, 0, unixepoch('2026-12-10 08:00:10'), unixepoch('2026-12-10 08:50:00')),
 ('recent', 'gemini-3.5-flash-lite', 'gemini', 1, 1500, 500, 0, unixepoch('2026-12-10 08:59:25'), unixepoch('2026-12-10 08:59:25')),
 ('fallback', 'gemini-3.1-flash-lite', 'gemini', 4, 90000, 0, 0, unixepoch('2026-12-10 08:59:40'), unixepoch('2026-12-10 08:59:49')),
 ('local', 'gemini-3.5-flash-lite', 'custom', 200, 90000, 0, 0, unixepoch('2026-12-10 08:59:40'), unixepoch('2026-12-10 08:59:49')),
 ('deepseek', 'deepseek-v4-flash', 'deepseek', 3, 10000, 0, 0, unixepoch('2026-12-10 08:59:40'), unixepoch('2026-12-10 08:59:49'));
`
	if out, err := exec.Command(sqlite, db, schema).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %s: %v", out, err)
	}
	logDir := filepath.Join(profile, "logs")
	if err := os.Mkdir(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	for filename, lines := range map[string]string{
		"agent.log.1": "2026-12-10 08:59:00,000 INFO agent.conversation_loop: API call #3: model=gemini-3.5-flash-lite provider=gemini in=999999 out=10 total=1000009\n",
		"agent.log": `2026-12-10 08:59:25,000 INFO agent.conversation_loop: API call #4: model=gemini-3.5-flash-lite provider=gemini in=2000 out=62000 total=64000
2026-12-10 08:59:59,000 INFO agent.conversation_loop: API call #5: model=gemini-3.5-flash-lite provider=gemini in=23000 out=10 total=23010
2026-12-10 08:59:59,100 INFO agent.conversation_loop: API call #6: model=gemini-3.5-flash-lite provider=custom in=999999 out=10 total=1000009
2026-12-10 08:59:59,200 WARNING [session] agent.conversation_loop: API call failed (attempt 1/3) error_type=GeminiAPIError thread=worker provider=gemini base_url=https://generativelanguage.googleapis.com/v1beta model=gemini-3.1-flash-lite summary=Gemini HTTP 429 (too_many_requests): Rate limit exceeded (limit: 17 requests per day on Free Tier).
`,
	} {
		if err := os.WriteFile(filepath.Join(logDir, filename), []byte(lines), 0600); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Defaults().GeminiAPI
	cfg.ProfileDir = profile
	p := GeminiAPI{Cfg: cfg, LogLocation: time.UTC}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	g, err := p.Fetch(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	want := []float64{6.0 / 500 * 100, 2.0 / 15 * 100, 10}
	if len(g.Meters) != len(want) {
		t.Fatalf("default model meters: %+v", g.Meters)
	}
	for i, meter := range g.Meters {
		if diff := meter.Percent - want[i]; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%s = %g%%, want %g%%", meter.ID, meter.Percent, want[i])
		}
	}
	reset := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	if got := g.Meters[0].ResetsAt; got == nil || !got.Equal(reset) {
		t.Fatalf("daily reset = %v, want %v", got, reset)
	}
	p.Cfg.DefaultModel = "gemini-3.1-flash-lite"
	fallback, err := p.Fetch(context.Background(), now.Add(time.Minute))
	if status, _ := StatusOf(err); status != model.StatusRateLimited {
		t.Fatalf("fallback quota status: %v", err)
	}
	if len(fallback.Meters) != 3 || fallback.Meters[0].Percent != 100 || fallback.Meters[1].Percent != 0 || fallback.Meters[2].Percent != 0 {
		t.Fatalf("fallback after minute elapsed: %+v", fallback.Meters)
	}
	for _, detail := range g.Details {
		if detail == (model.Detail{Label: "gemini-3.1-flash-lite", Value: "4/17 requests today, 4/15 requests in the last minute, 90000/250000 input tokens in the last minute; daily meter held at 100% after a quota error"}) {
			return
		}
	}
	t.Fatalf("fallback detail missing: %+v", g.Details)
}

func TestGeminiAPIDailyQuotaClearsAtPacificMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 8, 23, 59, 59, 0, loc)
	day, reset := geminiDay(now, loc)
	if reset.Sub(day) != 23*time.Hour {
		t.Fatalf("spring-forward day lasted %v", reset.Sub(day))
	}

	line := "2026-03-08 23:59:30,000 WARNING agent.conversation_loop: API call failed (attempt 1/3) error_type=GeminiAPIError provider=gemini model=gemini-3.5-flash-lite summary=Gemini HTTP 429 (RESOURCE_EXHAUSTED): {\"quotaId\":\"GenerateRequestsPerDayPerProjectPerModel-FreeTier\",\"quotaValue\":\"42\"}"
	usage := map[string]*geminiUsage{"gemini-3.5-flash-lite": {}}
	scanGeminiLine(line, loc, day, now.Add(-time.Minute), now, usage)
	if got := usage["gemini-3.5-flash-lite"]; got.rpd != 42 || !got.dailyLimited {
		t.Fatalf("daily quota override not recorded: %+v", *got)
	}
	usage["gemini-3.5-flash-lite"] = &geminiUsage{}
	scanGeminiLine(line, loc, reset, reset.Add(-time.Minute), reset, usage)
	if got := usage["gemini-3.5-flash-lite"]; got.rpd != 0 || got.dailyLimited {
		t.Fatalf("yesterday's daily limit leaked into new day: %+v", *got)
	}
}
