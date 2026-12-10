package providers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fernandoduro/bingofuel/internal/config"
	"github.com/fernandoduro/bingofuel/internal/model"
)

type GeminiAPI struct {
	Cfg config.GeminiAPI
	// Hermes' log timestamps use the logging process's local time.
	LogLocation *time.Location
}

func (GeminiAPI) ID() string          { return "gemini_api" }
func (GeminiAPI) Title() string       { return "Gemini API" }
func (GeminiAPI) Color() string       { return "#669DF6" }
func (GeminiAPI) Local() bool         { return true }
func (GeminiAPI) Selection() []string { return nil }

func (p GeminiAPI) ProfileDir() string {
	if p.Cfg.ProfileDir != "" {
		return config.Expand(p.Cfg.ProfileDir)
	}
	home := os.Getenv("HERMES_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("XDG_DATA_HOME"), "hermes")
		if !filepath.IsAbs(home) {
			home = config.Expand("~/.local/share/hermes")
		}
		if _, err := os.Stat(filepath.Join(home, "profiles", "gemini-free")); errors.Is(err, os.ErrNotExist) {
			home = config.Expand("~/.hermes")
		}
	}
	return filepath.Join(config.Expand(home), "profiles", "gemini-free")
}

type geminiTotals struct {
	Model  string
	Today  int64
	Minute int64
	Tokens int64
}

type geminiUsage struct {
	geminiTotals
	rpd, rpm, tpm                        int64
	dailyLimited, rpmLimited, tpmLimited bool
}

func geminiDay(now time.Time, loc *time.Location) (time.Time, time.Time) {
	y, m, d := now.In(loc).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, loc)
	return day, day.AddDate(0, 0, 1)
}

func (p GeminiAPI) Fetch(ctx context.Context, now time.Time) (model.Group, error) {
	g := model.Group{ID: p.ID(), Title: p.Title(), Color: p.Color()}
	if p.Cfg.DefaultModel == "" {
		return g, errf(model.StatusNotConfigured, "set gemini_api.default_model")
	}
	pacific, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return g, errf(model.StatusError, "cannot load Pacific timezone")
	}
	day, reset := geminiDay(now, pacific)
	minute := now.Add(-time.Minute)
	profile := p.ProfileDir()
	db := filepath.Join(profile, "state.db")
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		return g, errf(model.StatusNotConfigured, "gemini-free state.db is missing")
	}

	usage := make(map[string]*geminiUsage, len(p.Cfg.Limits)+1)
	for name := range p.Cfg.Limits {
		usage[name] = &geminiUsage{}
	}
	if usage[p.Cfg.DefaultModel] == nil {
		usage[p.Cfg.DefaultModel] = &geminiUsage{}
	}

	totals, err := readGeminiDB(ctx, db, day, minute, now)
	if err != nil {
		return g, err
	}
	loc := p.LogLocation
	if loc == nil {
		loc = time.Local
	}
	logErr := readGeminiLogs(filepath.Join(profile, "logs"), loc, day, minute, now, usage)
	for _, row := range totals {
		if u := usage[row.Model]; u != nil {
			// The same main calls can be present in both sources.
			u.Today = max(u.Today, row.Today)
			u.Minute = max(u.Minute, row.Minute)
			u.Tokens = max(u.Tokens, row.Tokens)
		}
	}

	names := make([]string, 0, len(usage))
	for name := range usage {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		u, limits := usage[name], p.Cfg.Limits[name]
		var counts []string
		for _, window := range []struct {
			id, label, unit            string
			used, configured, observed int64
			limited                    bool
			reset                      *time.Time
		}{
			{"rpd", "Requests today", "requests today", u.Today, limits.RPD, u.rpd, u.dailyLimited, model.T(reset)},
			{"rpm", "Requests/min", "requests in the last minute", u.Minute, limits.RPM, u.rpm, u.rpmLimited, nil},
			{"tpm", "Input tokens/min", "input tokens in the last minute", u.Tokens, limits.TPM, u.tpm, u.tpmLimited, nil},
		} {
			limit := window.configured
			if window.observed > 0 {
				limit = window.observed
			}
			if limit <= 0 {
				continue
			}
			counts = append(counts, fmt.Sprintf("%d/%d %s", window.used, limit, window.unit))
			if name == p.Cfg.DefaultModel {
				pct := clampPct(float64(window.used) / float64(limit) * 100)
				if window.limited {
					pct = 100
				}
				g.Meters = append(g.Meters, model.Meter{
					ID: window.id, Label: window.label, Kind: model.KindWindow,
					Show: true, Percent: pct, ResetsAt: window.reset,
				})
			}
		}
		detail := strings.Join(counts, ", ")
		if u.dailyLimited && (limits.RPD > 0 || u.rpd > 0) {
			detail += "; daily meter held at 100% after a quota error"
		}
		g.Details = append(g.Details, model.Detail{Label: name, Value: detail})
	}
	g.Plan = p.Cfg.DefaultModel
	if logErr != nil {
		return g, errf(model.StatusStale, "could not read Hermes agent logs; showing recorded database totals only where available")
	}
	if u := usage[p.Cfg.DefaultModel]; u.dailyLimited && (p.Cfg.Limits[p.Cfg.DefaultModel].RPD > 0 || u.rpd > 0) || u.rpmLimited || u.tpmLimited {
		return g, errf(model.StatusRateLimited, "Hermes recorded a Gemini quota error for %s", p.Cfg.DefaultModel)
	}
	return g, nil
}

func readGeminiDB(ctx context.Context, db string, day, minute, now time.Time) ([]geminiTotals, error) {
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		return nil, errf(model.StatusNotConfigured, "reading Gemini API usage needs the sqlite3 command")
	}
	// first_seen/last_seen bound cumulative rows. Only sum rows wholly inside a window.
	query := fmt.Sprintf(
		"SELECT model, SUM(CASE WHEN first_seen >= %.3f THEN api_call_count ELSE 0 END) AS today, "+
			"SUM(CASE WHEN first_seen > %.3[2]f THEN api_call_count ELSE 0 END) AS minute, "+
			"SUM(CASE WHEN first_seen > %.3[2]f THEN input_tokens + cache_read_tokens + cache_write_tokens ELSE 0 END) AS tokens "+
			"FROM session_model_usage WHERE billing_provider = 'gemini' "+
			"AND last_seen >= MIN(%.3[1]f, %.3[2]f) AND last_seen <= %.3[3]f GROUP BY model",
		float64(day.UnixMilli())/1000, float64(minute.UnixMilli())/1000, float64(now.UnixMilli())/1000)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-readonly", "-batch", "-json", db, query).Output()
	if err != nil {
		return nil, errf(model.StatusStale, "could not read Gemini API usage from Hermes state.db")
	}
	var rows []geminiTotals
	if len(out) > 0 && json.Unmarshal(out, &rows) != nil {
		return nil, errf(model.StatusError, "invalid Gemini API usage in Hermes state.db")
	}
	return rows, nil
}

func readGeminiLogs(dir string, loc *time.Location, day, minute, now time.Time, usage map[string]*geminiUsage) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	files := map[int]string{0: "agent.log"}
	var indices []int
	for _, entry := range entries {
		if n, ok := strings.CutPrefix(entry.Name(), "agent.log."); ok {
			if i, err := strconv.Atoi(n); err == nil && i > 0 {
				indices = append(indices, i)
				files[i] = entry.Name()
			}
		}
	}
	slices.Sort(indices)
	slices.Reverse(indices)
	for _, i := range append(indices, 0) {
		path := filepath.Join(dir, files[i])
		stat, err := os.Stat(path)
		if err != nil {
			return err
		}
		if stat.ModTime().Before(day) && stat.ModTime().Before(minute) {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(file)
		sc.Buffer(make([]byte, 64*1024), 8<<20)
		for sc.Scan() {
			scanGeminiLine(sc.Text(), loc, day, minute, now, usage)
		}
		file.Close()
		if err := sc.Err(); err != nil {
			return err
		}
	}
	return nil
}

var (
	geminiCall    = regexp.MustCompile(" agent\\.conversation_loop: API call #[0-9]+: model=([a-zA-Z0-9._-]+) provider=gemini in=([0-9]+) ")
	geminiFailure = regexp.MustCompile(" agent\\.conversation_loop: API call failed \\(attempt [0-9]+/[0-9]+\\) [^\\n]*?\\bprovider=gemini (?:base_url=\\S+ )?model=([a-zA-Z0-9._-]+) summary=(.*)")
	geminiQuota   = regexp.MustCompile("(?i)(?:limit:\\s*|\"quotaValue\"\\s*:\\s*\"?)([0-9]+)")
)

func scanGeminiLine(line string, loc *time.Location, day, minute, now time.Time, usage map[string]*geminiUsage) {
	const stamp = "2006-01-02 15:04:05,000"
	if len(line) <= len(stamp) || !strings.Contains(line, "provider=gemini ") {
		return
	}
	at, err := time.ParseInLocation(stamp, line[:len(stamp)], loc)
	if err != nil || at.After(now) || (at.Before(day) && !at.After(minute)) {
		return
	}
	if match := geminiCall.FindStringSubmatch(line); match != nil {
		if u := usage[match[1]]; u != nil {
			if !at.Before(day) {
				u.Today++
			}
			if at.After(minute) {
				input, _ := strconv.ParseInt(match[2], 10, 64)
				u.Minute++
				u.Tokens += input
			}
		}
		return
	}
	match := geminiFailure.FindStringSubmatch(line)
	if match == nil || (!strings.Contains(match[2], "Gemini HTTP 429") && !strings.Contains(match[2], "RESOURCE_EXHAUSTED")) {
		return
	}
	u := usage[match[1]]
	if u == nil {
		return
	}
	summary := strings.ToLower(match[2])
	limit := int64(0)
	if match := geminiQuota.FindStringSubmatch(summary); match != nil {
		limit, _ = strconv.ParseInt(match[1], 10, 64)
	}
	isDaily := strings.Contains(summary, "per day") || strings.Contains(summary, "perday") || strings.Contains(summary, "_per_day")
	isToken := strings.Contains(summary, "input token") || strings.Contains(summary, "inputtoken") || strings.Contains(summary, "input_token")
	isMinute := strings.Contains(summary, "per minute") || strings.Contains(summary, "perminute") || strings.Contains(summary, "_per_minute")
	if !at.Before(day) {
		u.dailyLimited = true
		if limit > 0 && (isDaily || !isMinute && !isToken) {
			u.rpd = limit
		}
	}
	switch {
	case isToken && !isDaily:
		u.tpmLimited = u.tpmLimited || at.After(minute)
		if limit > 0 {
			u.tpm = limit
		}
	case isMinute && !isDaily:
		u.rpmLimited = u.rpmLimited || at.After(minute)
		if limit > 0 {
			u.rpm = limit
		}
	}
}
