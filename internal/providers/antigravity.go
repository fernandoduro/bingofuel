package providers

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/fernandoduro/bingofuel/internal/config"
	"github.com/fernandoduro/bingofuel/internal/model"
)

const antigravityRPC = "/exa.language_server_pb.LanguageServerService/"

type Antigravity struct{ Cfg config.Antigravity }

func (Antigravity) ID() string            { return "antigravity" }
func (Antigravity) Title() string         { return "Antigravity" }
func (Antigravity) Color() string         { return "#8AB4F8" }
func (Antigravity) Local() bool           { return false }
func (a Antigravity) Selection() []string { return a.Cfg.Meters }

type agServer struct {
	port int
	csrf string
}

// Find only this user's Antigravity processes. No token or process command line
// is returned to callers or written to the cache.
func antigravityServers() []agServer {
	if runtime.GOOS != "linux" {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []agServer
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
		if len(args) == 0 {
			continue
		}
		base := filepath.Base(args[0])
		isCLI := base == "agy" || base == "antigravity-cli"
		isIDE := strings.HasPrefix(base, "language_server_") && strings.Contains(string(data), "antigravity")
		if !isCLI && !isIDE {
			continue
		}
		csrf := ""
		for i, arg := range args {
			if arg == "--csrf_token" && i+1 < len(args) {
				csrf = args[i+1]
			}
			if strings.HasPrefix(arg, "--csrf_token=") {
				csrf = strings.TrimPrefix(arg, "--csrf_token=")
			}
		}
		if isIDE && csrf == "" {
			continue
		}
		for _, port := range processListenPorts(pid) {
			out = append(out, agServer{port, csrf})
		}
	}
	return out
}

// Match listening socket inodes owned by a process to /proc/net/tcp entries.
func processListenPorts(pid int) []int {
	fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return nil
	}
	inodes := map[string]bool{}
	for _, fd := range fds {
		link, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name()))
		if err == nil && strings.HasPrefix(link, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	ports := map[int]bool{}
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" || !inodes[f[9]] {
				continue
			}
			parts := strings.Split(f[1], ":")
			if len(parts) != 2 {
				continue
			}
			port, err := strconv.ParseInt(parts[1], 16, 32)
			if err == nil && port > 0 {
				ports[int(port)] = true
			}
		}
	}
	var out []int
	for port := range ports {
		out = append(out, port)
	}
	return out
}

func agPost(ctx context.Context, server agServer, method string) ([]byte, int, error) {
	payload := []byte(`{"metadata":{"ideName":"antigravity","extensionName":"antigravity","locale":"en"}}`)
	for _, scheme := range []string{"https", "http"} {
		url := fmt.Sprintf("%s://127.0.0.1:%d%s%s", scheme, server.port, antigravityRPC, method)
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		if server.csrf != "" {
			req.Header.Set("X-Codeium-Csrf-Token", server.csrf)
		}
		client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
			Proxy: nil, DialContext: (&net.Dialer{Timeout: time.Second}).DialContext,
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // Antigravity's self-signed loopback server only.
		}}
		resp, err := client.Do(req)
		if err != nil {
			client.CloseIdleConnections()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		client.CloseIdleConnections()
		if readErr == nil {
			return body, resp.StatusCode, nil
		}
	}
	return nil, 0, errf(model.StatusStale, "could not reach Antigravity's local backend")
}

func (a Antigravity) CredentialSource() (string, error) {
	if _, err := exec.LookPath("agy"); err == nil {
		return "installed agy CLI", nil
	}
	if len(antigravityServers()) == 0 {
		return "", errf(model.StatusNotConfigured, "install agy or open Antigravity to expose its quota backend")
	}
	return "running Antigravity backend", nil
}

func (a Antigravity) Fetch(ctx context.Context, now time.Time) (model.Group, error) {
	g := model.Group{ID: a.ID(), Title: a.Title(), Color: a.Color(), Meters: []model.Meter{}}
	// The CLI's print-mode /usage emits tab-separated quota rows without a
	// model call. It handles its own login and refresh safely.
	if bin, err := exec.LookPath("agy"); err == nil {
		cliCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		cmd := exec.CommandContext(cliCtx, bin, "-p", "/usage", "--output-format", "text")
		cmd.Env = append(os.Environ(), "NO_COLOR=1")
		body, cmdErr := cmd.Output()
		cancel()
		if cmdErr == nil {
			if meters := parseAntigravityCLI(body); len(meters) > 0 {
				g.Meters = meters
				return g, nil
			}
		}
	}
	servers := antigravityServers()
	if len(servers) == 0 {
		return g, errf(model.StatusNotConfigured, "run agy or open Antigravity to read its limits")
	}
	for _, server := range servers {
		body, code, err := agPost(ctx, server, "RetrieveUserQuotaSummary")
		if err == nil && code == 200 {
			meters := parseAntigravitySummary(body)
			if len(meters) > 0 {
				g.Meters = meters
				return g, nil
			}
		}
		// IDE builds may not expose the summary. Their model quotas still show
		// reported remaining fractions and reset times, without weekly guesses.
		body, code, err = agPost(ctx, server, "GetUserStatus")
		if err == nil && code == 200 {
			meters := parseAntigravityModels(body)
			if len(meters) > 0 {
				g.Meters = meters
				return g, nil
			}
		}
		if code == 429 {
			return g, errf(model.StatusRateLimited, "Antigravity is rate limiting (429)")
		}
		if code == 401 && !bytes.Contains(body, []byte("CSRF")) {
			return g, errf(model.StatusAuthExpired, "Antigravity login expired; run agy or sign in again")
		}
	}
	return g, errf(model.StatusStale, "Antigravity returned no usable quota; check agy /usage")
}

func parseAntigravityCLI(body []byte) []model.Meter {
	var out []model.Meter
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) != 4 {
			continue
		}
		group, label := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		if group == "" || label == "" {
			continue
		}
		pctText := strings.TrimSuffix(strings.TrimSpace(fields[2]), "%")
		remaining, err := strconv.ParseFloat(pctText, 64)
		if err != nil || remaining < 0 || remaining > 100 {
			continue
		}
		reset := parseTime(strings.TrimSpace(fields[3]))
		window := ""
		switch {
		case strings.Contains(strings.ToLower(label), "weekly"):
			window = "weekly"
		case strings.Contains(strings.ToLower(label), "hour"):
			window = "session"
		default:
			window = slug(label)
		}
		out = append(out, model.Meter{ID: slug(group) + "_" + window, Kind: model.KindWindow, Label: antigravityMeterLabel(group, window), Percent: clampPct(100 - remaining), ResetsAt: reset})
	}
	return out
}

func parseAntigravitySummary(body []byte) []model.Meter {
	var raw struct {
		Response struct {
			Groups []struct {
				DisplayName string `json:"displayName"`
				Buckets     []struct {
					BucketID          string   `json:"bucketId"`
					DisplayName       string   `json:"displayName"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remainingFraction"`
					ResetTime         string   `json:"resetTime"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return nil
	}
	var out []model.Meter
	for _, group := range raw.Response.Groups {
		name := slug(group.DisplayName)
		if name == "" {
			continue
		}
		for _, b := range group.Buckets {
			if b.RemainingFraction == nil || *b.RemainingFraction < 0 || *b.RemainingFraction > 1 {
				continue
			}
			window := slug(b.Window)
			if window == "" {
				window = slug(b.BucketID)
			}
			if window == "5h" {
				window = "session"
			}
			if window == "" {
				continue
			}
			out = append(out, model.Meter{ID: name + "_" + window, Kind: model.KindWindow, Label: antigravityMeterLabel(group.DisplayName, window), Percent: clampPct((1 - *b.RemainingFraction) * 100), ResetsAt: parseTime(b.ResetTime)})
		}
	}
	return out
}

func antigravityMeterLabel(group, window string) string {
	name := group
	switch slug(group) {
	case "gemini_models":
		name = "Gemini"
	case "claude_and_gpt_models":
		name = "Others"
	}
	if window == "weekly" {
		return name
	}
	if window == "session" {
		return name + " 5h"
	}
	return name + " " + titleWords(window)
}

func parseAntigravityModels(body []byte) []model.Meter {
	var raw struct {
		UserStatus struct {
			CascadeModelConfigData struct {
				ClientModelConfigs []struct {
					Label        string `json:"label"`
					ModelOrAlias struct {
						Model string `json:"model"`
					} `json:"modelOrAlias"`
					QuotaInfo struct {
						RemainingFraction *float64 `json:"remainingFraction"`
						ResetTime         string   `json:"resetTime"`
					} `json:"quotaInfo"`
				} `json:"clientModelConfigs"`
			} `json:"cascadeModelConfigData"`
		} `json:"userStatus"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return nil
	}
	var out []model.Meter
	seen := map[string]bool{}
	for _, m := range raw.UserStatus.CascadeModelConfigData.ClientModelConfigs {
		f := m.QuotaInfo.RemainingFraction
		if f == nil || *f < 0 || *f > 1 {
			continue
		}
		id := slug(m.ModelOrAlias.Model)
		if id == "" {
			id = slug(m.Label)
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, model.Meter{ID: "model_" + id, Kind: model.KindWindow, Label: m.Label, Percent: clampPct((1 - *f) * 100), ResetsAt: parseTime(m.QuotaInfo.ResetTime)})
	}
	return out
}
