# StegaChat

**A local, AI-powered text steganography simulator.** Person A and Person B hold an ordinary-looking chat while secret messages travel inside the cover text. An LLM writes each reply so that the first letter of every word spells the sender's secret — then a strict Go validator proves the round trip (or flags the exact broken letters).

Built with **Go's standard library** and **vanilla HTML/CSS/JS**. No frameworks, no build step, no external CDN.

```
Secret:  M   E   E   T
         │   │   │   └── Tacos
         │   │   └────── Enjoy
         │   └────────── Everyone
         └────────────── Maybe

Public chat:  "Maybe everyone enjoys tacos."
```

---

## Quick start (zero config, Mock Mode)

Requires **Go 1.22+**.

```bash
go run .
# → StegaChat listening on http://localhost:8080
```

Open <http://localhost:8080>. With no `.env` and no `LLM_API_KEY`, StegaChat automatically runs in **Mock Mode**: it generates deterministic covers that always match the target letters, so you can try the three-column UI, X-Ray highlighting, decoded logs, and regeneration immediately at zero API cost. A handful of demo secrets (`MEET`, `HELLO`, `PIZZA`, `TEST`, `SECRET`, …) have hand-written natural covers; any other secret falls back to deterministic A–Z stub word banks.

Type a secret on either side (for example `MEET`), press **Send as A** — the mock cover is *"Maybe everyone eats tacos."* — then flip **X-Ray mode** on.

---

## Live LLM setup

Copy the example environment file and fill in a provider:

```bash
cp .env.example .env
# edit .env
go run .
```

StegaChat loads `.env` on startup (variables already set in your shell win). `LLM_BASE_URL` is any OpenAI-compatible base URL; `/chat/completions` is appended automatically (a full `…/chat/completions` URL is also accepted).

| Provider | `LLM_BASE_URL` | `LLM_MODEL` example | Notes |
| --- | --- | --- | --- |
| OpenAI | `https://api.openai.com/v1` | `gpt-4o-mini` | Set `LLM_API_KEY` |
| Google Gemini (OpenAI compat) | `https://generativelanguage.googleapis.com/v1beta/openai` | a Gemini model available to your key | Set `LLM_API_KEY` |
| Ollama (local, keyless) | `http://localhost:11434/v1` | model you pulled, e.g. `llama3.1` | Leave `LLM_API_KEY` empty and set **`MOCK_MODE=false`** |
| OpenRouter | `https://openrouter.ai/api/v1` | e.g. `openai/gpt-4o-mini` | Set `LLM_API_KEY` to your OpenRouter key |
| Any other compatible gateway | your base URL | your model | Bearer auth is sent when a key is set |

Example Ollama `.env`:

```dotenv
MOCK_MODE=false
LLM_API_KEY=
LLM_BASE_URL=http://localhost:11434/v1
LLM_MODEL=llama3.1
```

### Mock mode precedence

| `MOCK_MODE` | `LLM_API_KEY` | Result |
| --- | --- | --- |
| empty / `auto` | empty | Mock Mode (automatic fallback) |
| empty / `auto` | set | Live LLM |
| `true` | anything | Mock Mode (forced) |
| `false` | empty or set | Live LLM (keyless endpoints such as Ollama work) |

### Environment variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `PORT` | `8080` | HTTP port |
| `MOCK_MODE` | `auto` | `true`, `false`, or empty/`auto` |
| `LLM_API_KEY` | empty | Bearer token; omit for keyless local endpoints |
| `LLM_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible API base |
| `LLM_MODEL` | `gpt-4o-mini` | Model name used in live mode |
| `LLM_TIMEOUT_SECONDS` | `45` | Per-attempt HTTP timeout (1–600) |
| `LLM_TEMPERATURE` | `0.8` | Sampling temperature (0–2) |
| `LLM_MAX_TOKENS` | `256` | Base completion-token budget (32–8192); each request adds 96 tokens per secret letter and can escalate up to 16384 when a response is truncated |

`GET /api/config` never returns the API key or base URL. In Mock Mode the active model is reported as `mock-stega-v1`.

---

## How it works

The LLM is not trusted to count letters on its own. Every request runs through a deterministic pipeline in the Go backend:

```
normalize secret
      ↓
build exact numbered letter template + recent public history (last 12 messages)
      ↓
call LLM ──► clean formatting noise ──► strict validate
      ↑                                     │
      └──── feedback with exact mismatches ─┘   (up to 3 total attempts)
      ↓
return validated cover + decoded proof + highlight positions
```

### 1. Normalize the secret

`normalizeSecret(input)` in `stega.go`:

- trims/collapses all whitespace (spaces are removed, since each payload letter needs its own word),
- strips punctuation, digits, symbols, and emoji,
- folds accented Latin letters to plain A–Z (`café` → `CAFE`, `ß` → `SS`, `Æ` → `AE`, `Ł` → `L`),
- drops characters outside the Latin alphabet,
- uppercases the result and splits it into `[]rune` target letters.

The same normalization runs when decoding, so encode/decode round trips are consistent. The UI mirrors it for its live preview. Secrets may be up to **64 normalized letters** (the UI shows a soft-cap warning above **36** because longer payloads need more words and retries).

### 2. Prompt construction

The user prompt includes the cover scenario, the last 12 public cover messages, the sender (`A` or `B`), the exact numbered letter template, and an explicit instruction to output only the words:

```text
Write a natural, realistic chat reply continuing the conversation.
You MUST output EXACTLY 4 words, one word per line, matching the starting letter strictly:
1. [M] - ...
2. [E] - ...
3. [E] - ...
4. [T] - ...
Do not add extra words, greetings, or explanations.
```

### 3. Strict validation

`validateCoverMessage(text, targets, formula)` splits the cover into words, ignores attached punctuation when reading initials (including leading quotes/brackets), requires exactly `len(targets)` words, and checks each normalized initial. It also derives:

- `decoded` — the string actually read from the generated cover, independent of the intended secret,
- `highlights` — `{ word_index, char_index }` for every encoded letter (rune/code-point index, so `"Maybe` points at char `1`),
- `mismatched_indices` — zero-based positions that are wrong, missing, or extra,
- exact retry feedback such as `Word #3 started with 'A', must start with 'E'.`

Before validation, a small cleanup pass (`cleanCover`) removes common LLM formatting noise — code fences, list numbers, bullets, echoed `[M] -` template prefixes, and wrapping quotes/markdown — without adding, removing, or rewriting real words.

### 4. Retry and best-attempt fallback

- Failed attempts are sent back with the rejected output and exact mismatch feedback, up to **3 total attempts** (the initial call plus up to two repairs).
- If none validates, the closest attempt is returned with `validation_ok: false` and `mismatched_indices`. The UI keeps the bubble, marks mismatched letters in red under X-Ray, and shows a warning explaining what was expected versus what the cover actually decodes to.
- Upstream/network/HTTP errors are returned as JSON errors (`502 Bad Gateway`) so the composer keeps the draft and shows a toast.

### Output-token budget (why long covers are not cut off)

There is no word-count cap in prompt generation, response parsing, or word splitting. The response parser never slices or drops words, and the validator always expects all `len(targets)` words.

The limit that could previously cut long covers short was the provider's completion-token allowance: a reasoning-capable model can spend most of a small fixed `max_tokens` budget before printing the cover, return `finish_reason: "length"`, and leave only ~10 words. The backend now handles this explicitly:

- Every request gets `configured base + 96 × number of secret letters` completion tokens (capped at 16384) via `generationTokenBudget`. For example, a 19-letter secret with `LLM_MAX_TOKENS=512` requests `512 + 96×19 = 2336` tokens, not 512.
- `OpenAIClient` detects `finish_reason` values of `length`, `max_tokens`, or `max_output_tokens` and returns a typed truncation error instead of silently handing a partial cover to the validator.
- The engine retries the same attempt with a doubled token budget (up to 16384, at most four escalations). Only after that does it surface an error; a truncated response is never mistaken for a complete cover or counted as a wording retry.
- The prompts also explicitly say not to shorten or summarize the word list.

### Regenerating one message

Each bubble has a **↻** button. It calls `POST /api/generate` with the same sender, secret, formula, current scenario, and only the history **before** that message, plus a `variation` counter so both mock and live prompts produce fresh wording. Only that bubble is replaced; later messages and the decoded secret log stay untouched.

---

## UI guide

The interface is intentionally minimal: a plain light page with system fonts, thin borders, no branding header, no decorative animations, and no footer. Runtime mode/model information is not shown in the UI (use `GET /api/config` or the server logs if you need it).

- **Top controls**
  - **Scenario preset / Cover scenario** — pick a preset and/or edit the topic text. Custom text is sent as typed.
  - **Decoding formula** — currently `first_letter` (1st letter of each word); the selector is populated from `/api/config`.
  - **X-Ray mode** — highlights the encoded character of each word with a yellow background, bold text, and an underline; valid bubbles add a `Decodes to: …` line, and mismatches are flagged in red. Off = the public view.
- **Person A / Person B panels**
  - Secret textarea with live normalized preview and counter (`n / 36`, highlighted above the soft cap, red above the hard limit).
  - **Send as A / Send as B** (or `Ctrl`/`⌘` + `Enter` in a textarea).
  - **Decoded secret log** — the clean intended secrets in order, with an `exact` or `mismatch` status. Both panels mirror the shared transcript; mismatched entries also show what the cover actually decoded to.
- **Center — Public chat**
  - A bubbles align left, B bubbles align right, with a plain row showing sender, position, and the per-message **↻** regenerate button.
  - The empty feed contains only the line `No messages yet.`; there is no chat footer.
  - Messages are rendered with DOM text nodes, never raw HTML from the LLM.
- **Persistence** — messages, logs, scenario, formula, and X-Ray state are saved in `localStorage` under `stegachat.v1`. The backend API itself is stateless. Composer drafts stay in the page; when you send, the secret, scenario, and recent history go to this local backend and, in live mode, to your configured LLM endpoint.

The layout is a three-column desktop view and stacks on narrower screens. It uses a strict Content-Security-Policy and has no external runtime assets.

---

## API reference

### `GET /api/config`

Returns non-secret runtime defaults.

```json
{
  "model": "mock-stega-v1",
  "mock_mode": true,
  "mode": "mock",
  "formulas": [
    {
      "id": "first_letter",
      "label": "First letter of each word",
      "description": "Each cover word starts with the next letter of the secret."
    }
  ],
  "available_formulas": ["first_letter"],
  "default_formula": "first_letter",
  "soft_secret_limit": 36,
  "max_secret_length": 64,
  "scenarios": [
    "Two devs debugging Docker",
    "Friends planning pizza night",
    "Colleagues discussing deadlines",
    "Roommates picking a movie",
    "Travel buddies planning a weekend"
  ],
  "max_attempts": 3
}
```

### `POST /api/generate`

Request:

```json
{
  "sender": "A",
  "secret": "MEET",
  "scenario": "Two coworkers talking about lunch",
  "formula": "first_letter",
  "history": [
    { "sender": "A", "cover": "Maybe everyone eats tacos." },
    { "sender": "B", "cover": "Sounds good." }
  ]
}
```

`variation` (optional integer, default `0`) requests fresh wording for regeneration. `history` is truncated server-side to the last 12 valid messages. `formula` defaults to `first_letter` if omitted.

Success response:

```json
{
  "cover": "Maybe everyone eats tacos.",
  "normalized_secret": "MEET",
  "decoded": "MEET",
  "validation_ok": true,
  "attempts": 1,
  "highlights": [
    { "word_index": 0, "char_index": 0 },
    { "word_index": 1, "char_index": 0 },
    { "word_index": 2, "char_index": 0 },
    { "word_index": 3, "char_index": 0 }
  ],
  "mismatched_indices": []
}
```

All-failed response (example):

```json
{
  "cover": "Maybe everyone adores tacos.",
  "normalized_secret": "MEET",
  "decoded": "MEAT",
  "validation_ok": false,
  "attempts": 3,
  "highlights": [
    { "word_index": 0, "char_index": 0 },
    { "word_index": 1, "char_index": 0 },
    { "word_index": 2, "char_index": 0 },
    { "word_index": 3, "char_index": 0 }
  ],
  "mismatched_indices": [2]
}
```

Errors use JSON and an appropriate status:

```json
{ "error": "sender must be \"A\" or \"B\"" }
```

| Status | Meaning |
| --- | --- |
| `400` | Invalid JSON, sender, scenario, formula, or empty/overlong secret |
| `405` | Wrong HTTP method (`Allow` header set) |
| `413` | Request body larger than 64 KiB |
| `502` | LLM endpoint unreachable, non-2xx, malformed, or empty response |
| `504` | Generation timed out or client canceled |

Try it with `curl`:

```bash
curl -s http://localhost:8080/api/config

curl -s -X POST http://localhost:8080/api/generate \
  -H 'Content-Type: application/json' \
  -d '{
    "sender": "A",
    "secret": "meet me at 8!",
    "scenario": "Two devs debugging Docker",
    "formula": "first_letter",
    "history": []
  }'
```

---

## Extending decoding formulas

The MVP ships with `first_letter` fully implemented. The formula layer is deliberately registry-driven so `nth_letter` and `every_kth_word` can be added without touching the HTTP or UI plumbing:

1. Start from the reserved enum constants in `stega.go` (`FormulaNthLetter`, `FormulaEveryKthWord`) or add a new one.
2. Add a `formulaDef` to `formulaRegistry` and its ID to `formulaOrder` (unregistered formulas are rejected with `400 unsupported decoding formula`):
   - `Info` — label/description shown in the selector via `/api/config`,
   - `Validate` — a word-level validator returning `OK`, `Decoded`, `Highlights`, `MismatchedIndices`, and `Feedback`,
   - `Template` — the numbered prompt constraints (and, if needed, parameter-aware prompt/request fields),
   - `MockWords` — deterministic mock-mode words for the rule.
3. Add tests next to the existing validator/prompt/engine tests.

The frontend fetches the available formulas from `/api/config`, renders their labels, and highlights whatever `{word_index, char_index}` pairs the backend returns, so custom highlight positions keep working automatically. The preview and help copy in `static/app.js` currently describe the first-letter rule.

---

## Project structure

```text
.
├── main.go          # config + .env loader, HTTP server, handlers, embedded static files
├── stega.go         # normalization, formula registry, validators, prompts, decomp→generate→validate→retry engine
├── llm.go           # stdlib OpenAI-compatible /chat/completions client
├── mock.go          # deterministic A–Z mock cover generator
├── main_test.go     # config, .env, handlers, API, static assets, headers
├── stega_test.go    # normalization, validation, cleanup, prompts, mock, retry/best-attempt
├── llm_test.go      # client request shape, content parts, provider errors, key handling
├── static/
│   ├── index.html   # minimal three-column UI + templates (no inline JS/CSS)
│   ├── styles.css   # plain light theme, responsive layout, X-Ray/mismatch styles
│   └── app.js       # state, localStorage, rendering, regeneration, toasts, preview
├── .env.example
├── go.mod
└── README.md
```

The frontend is embedded into the Go binary with `//go:embed static`, so `go build` produces a single self-contained executable. There are no third-party Go modules.

---

## Development

```bash
go run .              # start on :8080
go test ./...         # unit + httptest coverage
go test -race ./...   # race detector
go vet ./...
go build -o stegachat .
```

Useful local checks:

```bash
# Force mock mode even if a key is present
MOCK_MODE=true go run .

# Run against a local fake OpenAI-compatible server
MOCK_MODE=false LLM_BASE_URL=http://127.0.0.1:9099/v1 LLM_MODEL=fake LLM_API_KEY=test go run .
```

---

## Notes and limits

- **Local simulator, not production crypto.** The hidden message is plaintext in the side panels and the decoded log; anyone with X-Ray (or the formula) can read it. There is no authentication or rate limiting.
- **LLM quality varies.** Small/local models may fail the strict word-initial constraint more often, especially for long secrets or rare initials (`X`, `Q`, `Z`). The pipeline reports those honestly instead of pretending the cover is valid.
- **Word count is exact.** A secret with N normalized letters requires exactly N cover words, which is why the UI warns above 36 normalized letters and hard-caps at 64.
- **Mock covers are deterministic**: a small phrasebook covers common demo secrets, while arbitrary secrets use stub word banks rather than coherent prose. The UI does not display whether mock or live mode is active; `GET /api/config` reports the current mode and active model. Live mode sends the prompt to your configured provider only.
- **State lives in the browser.** Clearing site data or using another browser starts with an empty chat. The backend keeps no session history.
- **Adding a reverse proxy?** The browser calls same-origin `/api/*` and the CSP allows only `'self'`, so serve the app and API from the same origin (or update the CSP in `main.go`).
