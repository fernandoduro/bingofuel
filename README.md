# Bingo Fuel

In aviation, *bingo fuel* is the fuel level at which a pilot has to turn for home or won't make it back. Bingo Fuel is the same warning for AI work: rings on your desktop that show how much of your Claude, Codex, Cursor, Grok, Antigravity and Gemini API plan limits you've used, and how much prepaid OpenRouter and JEV credit is left, before you start a task you can't finish.

![Bingo Fuel rings on the desktop](docs/screenshots/rings.png)

Single-row layout, and the popup with every limit, exact reset times and the JEV balance field:

![Single-row layout](docs/screenshots/rings-row.png)

<img src="docs/screenshots/popup.png" alt="Popup" width="424">

- **Quota rings** (Claude, Codex, Cursor, Grok, Antigravity, Gemini API) show the share of the window used, its name and the time until it resets. Past the warning threshold the arc and the name take the warning colour.
- **Credit rings** (OpenRouter, JEV) fill with the share of the credit spent, and show only what's left.
- One poll cycle for every provider, with a cache: a 5-minute floor between calls, the last figures held for 30 minutes after a rate limit, and a refetch when a window resets.
- Failures never show as 0%. A provider whose data is old or whose login expired is dimmed, with the reason on hover.

## What it reads, and what it never does

| Provider | Source | Notes |
|---|---|---|
| Claude | `~/.claude/.credentials.json` (or `$CLAUDE_CONFIG_DIR`); `GET api.anthropic.com/api/oauth/usage` | The same usage endpoint Claude Code's `/usage` reads. Undocumented. |
| Codex | `~/.codex/auth.json` (or `$CODEX_HOME`); `GET chatgpt.com/backend-api/wham/usage` | Undocumented. Needs a ChatGPT login, not API-key mode. |
| Cursor | Cursor's `state.vscdb` (`cursorAuth/accessToken`, read with the `sqlite3` CLI), then cursor-agent's `auth.json`; `GET cursor.com/api/usage-summary` | Undocumented; the dashboard's own endpoint. Cursor 3.x encrypts the token with Electron safeStorage: on Linux the key is read from KWallet (`Chromium Keys`) or, untested so far, the Secret Service; it is used in memory and never stored. macOS encrypted tokens are not supported yet. That key is shared by every Chromium-based app on the desktop. Cursor is on by default, including for configs written before it was added; set `enabled = false` under `[cursor]` in `config.toml`, or deselect it in `bingofuel setup`, to stop the lookup. |
| Grok | `~/.grok/auth.json` (or `$GROK_HOME`); `GET cli-chat-proxy.grok.com/v1/billing?format=credits` | The same billing call the Grok CLI's `/usage` panel reads. Undocumented. Needs a grok.com login (`grok login`), not API-key mode. One shared weekly or monthly pool; no separate session window. Grok used inside Cursor draws on the Cursor pools instead, and is not copied here. |
| Antigravity | `agy -p '/usage' --output-format text`; local quota RPC fallback | Reads the CLI's own quota report without a model call. Shows the Gemini pool and the separate Claude/GPT pool with only the windows actually reported. The local RPC fallback needs Antigravity running and may require a CSRF token. |
| Gemini API | Hermes `gemini-free` profile database and agent logs | Estimates AI Studio free-tier usage locally by model. |
| OpenRouter | API key; `GET /api/v1/credits` and `/api/v1/key` | Documented. |
| JEV (TypeSafe) | A balance you type in; JEV calls found in local usage logs | No documented API balance endpoint has been found; this figure is calculated locally, with that distinction explained in the tooltip and popup. |

- **Read-only.** It never refreshes or rewrites another tool's login behind that tool's back: refresh tokens rotate, and doing so can log it out. Antigravity's own `agy` command manages its login when Bingo Fuel invokes `/usage`. An expired login shows "run claude to refresh it", "run grok to refresh it", or "open Cursor to sign in again".
- **No usage quota spent.** These endpoints report usage; they don't call a model.
- **Nothing leaves the machine** except those requests. API keys go in the OS keyring (Secret Service, macOS Keychain, Windows Credential Manager), or a 0600 file when no keyring is reachable.
- **Allow-listed output.** Provider payloads carry personal fields (Codex includes your email and account ids); only usage figures reach the cache and the widget.

## Install (Arch / KDE Plasma 6)

Needs Go 1.24+ and Plasma 6.

```bash
make install          # bingofuel -> ~/.local/bin, widget -> your Plasma applets
bingofuel setup       # choose providers and rings, store keys
bingofuel doctor      # check everything
```

Then right-click the desktop → **Add Widgets…** → **Bingo Fuel**. Colours, thresholds and layout are in the widget's settings.

## Commands

```
bingofuel fetch [--max-age S] [--pretty]   JSON for front-ends (always exits 0)
bingofuel status                           terminal summary
bingofuel setup                            interactive setup
bingofuel doctor                           check every provider and explain problems
bingofuel jev balance <USD>                record the TypeSafe balance after a top-up
bingofuel secret set <openrouter|typesafe> store a key read from stdin
```

## Grok

The ring is the shared grok.com usage pool (SuperGrok and the other consumer tiers), not the xAI API team's prepaid balance. Grok models used from inside Cursor draw on the Cursor Auto and API pools. Those stay on the Cursor ring; this provider does not read them again.

1. Install the [Grok CLI](https://github.com/xai-org/grok-build) and sign in with `grok login`, or `grok login --device-auth` on a machine without a browser. That writes `~/.grok/auth.json`.
2. Run `bingofuel setup` and enable Grok if a config already exists.
3. `grok login --api-key` and `XAI_API_KEY` are a different product. They have no subscription window, and Bingo Fuel will not spend them on a model call to invent one.
4. When the login expires, run `grok` so the CLI can refresh it. Bingo Fuel never refreshes or rewrites that file.

The billing call is the one the CLI's `/usage` panel makes. A usage period with no `creditUsagePercent` is 0% used: proto3 leaves a zero out, and the CLI's own billing code (`credit_balance_from_config`) maps that absence to 0. A response with no period is a failure, not 0%. The endpoint is not a docs.x.ai contract. The popup's "by product" line is a breakdown of that one pool, not a separate limit per product.

## Antigravity

Install and sign in to the Antigravity CLI (`agy`). Bingo Fuel asks `agy` for its `/usage` report, which lists remaining quota and reset time for each reported model pool. The app converts remaining quota to percent used for its rings. Gemini and Claude/GPT are separate Antigravity pools; the Claude/GPT pool here is distinct from a Claude Code subscription. Some accounts report only a weekly window, so Bingo Fuel does not add a five-hour ring unless the backend reports one. Run `bingofuel setup` to enable or disable the provider; set `[antigravity].meters` in `config.toml` to select specific reported meter IDs from `bingofuel fetch`.

## Gemini API

Enable the Gemini API provider in `bingofuel setup` or set `[gemini_api].enabled = true` in `config.toml`. It needs the `sqlite3` CLI. Set `profile_dir` if the Hermes profile lives outside `$HERMES_HOME/profiles/gemini-free`, `$XDG_DATA_HOME/hermes/profiles/gemini-free` (defaulting to `~/.local/share/hermes`), or `~/.hermes/profiles/gemini-free`.

The widget shows the model selected by `default_model` (Gemini 3.5 Flash-Lite by default). The popup lists each configured model separately. Set limits under `[gemini_api.limits."model-name"]` with `rpd`, `rpm`, and `tpm` for daily requests, requests in the last 60 seconds, and input tokens in the last 60 seconds. A zero or omitted limit in a model override hides that meter unless a quota error supplies the limit.

The provider compares recorded Gemini calls in the agent logs with the totals that Hermes can place wholly inside each window, taking the larger count to avoid counting a call twice. Log rotation, calls outside the profile, and work Hermes records only as aggregates spanning a window boundary can leave the figures below the service’s actual usage. Local and DeepSeek calls are excluded. A recorded quota error fills that model’s daily meter until Pacific midnight. Limits reported in the error take precedence for their window. Plasma refreshes the Gemini group every 10 seconds using `bingofuel fetch --gemini-api`, which reads local records without contacting any provider.

## JEV balance

TypeSafe's API has no balance endpoint. Bingo Fuel keeps a small ledger instead:

1. Enter the balance shown at console.typesafe.ai after each top-up: in `bingofuel setup`, with `bingofuel jev balance 4.98`, or in the widget's popup.
2. It subtracts `input_tokens × $0.042 / M` for every JEV call in the usage logs you list (the Hermes Agent delegation-tiers log is detected automatically; any JSONL with `ts` and `input_tokens` works).
3. A billing error (HTTP 402) in a log sets the balance to $0.

## Layout

```
cmd/bingofuel/          CLI entry point
internal/providers/     one file per provider; lenient, allow-listed parsers
internal/engine/        fetch-or-serve decisions and the cache
internal/cli/           fetch, status, setup wizard, doctor
frontends/plasma/       the KDE Plasma 6 widget (draws only; all logic is in the core)
```

`make test` runs the Go tests and the QML tests. `frontends/plasma/tools/preview.qml` and `preview-popup.qml` render the widget offscreen from `bingofuel fetch` output; the screenshots above come from them. Other desktops (GNOME, macOS, Windows) can be added as further front-ends reading `bingofuel fetch --json`.

## Credits

The ring gauge with the value, window name and countdown inside grew out of [p3kj/plasma-applet-claudemeter](https://github.com/p3kj/plasma-applet-claudemeter) (MIT). [Arzaroth/TokenGauge](https://github.com/Arzaroth/TokenGauge) documented many of the endpoint pitfalls this project designs around.

MIT licence.
