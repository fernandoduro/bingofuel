package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fernandoduro/bingofuel/internal/config"
	"github.com/fernandoduro/bingofuel/internal/model"
)

func TestParseUSD(t *testing.T) {
	for _, s := range []string{"NaN", "Inf", "-Inf", "-1", "", "1,000.50"} {
		if _, err := parseUSD(s); err == nil {
			t.Errorf("parseUSD(%q) accepted", s)
		}
	}
	for _, s := range []string{"5", "$5.00", " 5.00 "} {
		if got, err := parseUSD(s); err != nil || got != 5 {
			t.Errorf("parseUSD(%q) = %v, %v", s, got, err)
		}
	}
}

func TestPlaceProvider(t *testing.T) {
	order := []string{"claude", "codex", "cursor", "openrouter", "typesafe"}
	got := placeProvider(order, "grok", "cursor")
	if strings.Join(got, ",") != "claude,codex,cursor,grok,openrouter,typesafe" {
		t.Errorf("insert = %v", got)
	}
	again := placeProvider(got, "grok", "codex")
	if strings.Join(again, ",") != strings.Join(got, ",") {
		t.Errorf("second insert changed the order: %v", again)
	}
	if strings.Join(placeProvider(nil, "grok", "codex"), ",") != "grok" {
		t.Error("missing anchor should append")
	}
}

func TestRingSelectionRequiresOne(t *testing.T) {
	if atLeastOne(nil) == nil {
		t.Error("empty selection accepted")
	}
	if err := atLeastOne([]string{"session"}); err != nil {
		t.Fatal(err)
	}
}

func TestCountdown(t *testing.T) {
	for d, want := range map[time.Duration]string{
		3*time.Hour + 22*time.Minute:  "03:22",
		75*time.Hour + 10*time.Minute: "3d 3h",
		-time.Minute:                  "00:00",
		23*time.Hour + 59*time.Minute: "23:59",
		24 * time.Hour:                "1d 0h",
	} {
		if got := Countdown(d); got != want {
			t.Errorf("Countdown(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestRenderStatus(t *testing.T) {
	now := time.Now()
	out := model.Output{ConfigFound: true, Groups: []model.Group{
		{ID: "openrouter", Title: "OpenRouter", Status: model.StatusOK, Meters: []model.Meter{
			{ID: "credits", Kind: model.KindCredit, Label: "Credits", Show: true, Percent: 0.7, Remaining: model.F(9.93), Total: model.F(10), Currency: "USD"}}},
		{ID: "typesafe", Title: "JEV", Status: model.StatusOK, Meters: []model.Meter{
			{ID: "credits", Kind: model.KindCredit, Label: "Credits", Show: true, Percent: 1, Remaining: model.F(4.98), Total: model.F(5), Currency: "USD", Estimate: true}}},
		{ID: "claude", Title: "Claude", Status: model.StatusAuthExpired, Message: "run claude", LastSuccess: model.T(now.Add(-2 * time.Hour))},
	}}
	var b bytes.Buffer
	renderStatus(&b, out, now, false)
	s := b.String()
	for _, want := range []string{"$9.93 left", "≈$4.98 left", "! run claude (last good data 2.0 h ago)"} {
		if !strings.Contains(s, want) {
			t.Errorf("status output missing %q:\n%s", want, s)
		}
	}
}

func TestSetupDetectsCursorWithoutTheKeyring(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"sqlite3":       `: >"${0%/*}/db-read"; echo cursor-safe-storage:v1:djExAAAAAAAAAAAAAAAAAAAAAA==`,
		"kwallet-query": `: >"${0%/*}/keyring-read"; echo pw`,
		"secret-tool":   `: >"${0%/*}/keyring-read"; echo pw`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfg := config.Defaults()
	cfg.Cursor.DB = filepath.Join(dir, "state.vscdb")
	if err := os.WriteFile(cfg.Cursor.DB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(marker string) bool {
		_, err := os.Stat(filepath.Join(dir, marker))
		return err == nil
	}

	cfg.Found, cfg.Cursor.Enabled = true, false
	if got := detectCursor(cfg); got != errNotChecked || read("db-read") {
		t.Errorf("disabled: err %v, database read %v", got, read("db-read"))
	}
	cfg.Cursor.Enabled = true
	if err := detectCursor(cfg); err != nil || !read("db-read") {
		t.Errorf("enabled: err %v", err)
	}
	if read("keyring-read") {
		t.Error("detection read the keyring")
	}
}
