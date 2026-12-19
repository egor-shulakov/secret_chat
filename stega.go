package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Formula identifies a decoding rule. Only first_letter is enabled in the MVP,
// but all validation and prompt construction flows through formulaRegistry so
// future rules (nth_letter, every_kth_word) can be added in one place.
type Formula string

const (
	FormulaFirstLetter Formula = "first_letter"

	// Reserved identifiers for planned formulas. They are intentionally absent
	// from formulaRegistry/formulaOrder until their validators exist, so the
	// API rejects them cleanly instead of pretending to support them.
	FormulaNthLetter    Formula = "nth_letter"
	FormulaEveryKthWord Formula = "every_kth_word"
)

const (
	softSecretLimit       = 36
	maxSecretLetters      = 64
	maxGenerationAttempts = 3
	historyPromptLimit    = 12
	maxScenarioRunes      = 240
	maxHistoryCoverRunes  = 500

	// Completion-token budgeting. A low fixed max_tokens (for example 512)
	// can be exhausted by a model's hidden/reasoning tokens before it prints
	// all required words, so the request budget scales with payload length.
	tokenBudgetPerWord       = 96
	maxRequestTokens         = 16384
	maxTruncationEscalations = 4
)

// generationTokenBudget returns the completion-token allowance sent to the LLM
// for a cover of wordCount words. LLM_MAX_TOKENS is treated as a base budget
// plus a per-word allowance, so long secrets are never cut off by a small
// fixed cap.
func generationTokenBudget(configured, wordCount int) int {
	if configured < 1 {
		configured = defaultMaxTokens
	}
	if wordCount < 0 {
		wordCount = 0
	}
	budget := configured + tokenBudgetPerWord*wordCount
	if budget > maxRequestTokens {
		budget = maxRequestTokens
	}
	return budget
}

// nextTokenBudget doubles a truncated request's allowance, capped so a broken
// endpoint cannot make us request an unbounded number of tokens.
func nextTokenBudget(current int) int {
	next := current * 2
	if next > maxRequestTokens {
		next = maxRequestTokens
	}
	return next
}

// FormulaInfo describes a decoding rule for the frontend and /api/config.
type FormulaInfo struct {
	ID          Formula `json:"id"`
	Label       string  `json:"label"`
	Description string  `json:"description"`
}

type formulaDef struct {
	Info FormulaInfo
	// Validate checks already-split cover words against the target letters.
	Validate func(words []string, targets []rune) validationResult
	// Template builds the numbered letter constraints placed in the prompt.
	Template func(targets []rune) string
	// MockWords builds deterministic words for mock mode (optional).
	MockWords func(targets []rune, seed uint64, variant int) []string
}

var formulaOrder = []Formula{FormulaFirstLetter}

var formulaRegistry = map[Formula]formulaDef{
	FormulaFirstLetter: {
		Info: FormulaInfo{
			ID:          FormulaFirstLetter,
			Label:       "First letter of each word",
			Description: "Each cover word starts with the next letter of the secret.",
		},
		Validate:  validateFirstLetter,
		Template:  numberedLetterTemplate,
		MockWords: mockFirstLetterWords,
	},
}

func availableFormulaInfo() []FormulaInfo {
	out := make([]FormulaInfo, 0, len(formulaOrder))
	for _, id := range formulaOrder {
		if def, ok := formulaRegistry[id]; ok {
			out = append(out, def.Info)
		}
	}
	return out
}

// Highlight points at the exact character (rune index) inside a cover word that
// carries a payload letter. The index intentionally skips attached punctuation,
// e.g. the opening quote in `"Maybe` gives char_index 1.
type Highlight struct {
	WordIndex int `json:"word_index"`
	CharIndex int `json:"char_index"`
}

type validationResult struct {
	OK                bool
	Words             []string
	Decoded           string
	Highlights        []Highlight
	MismatchedIndices []int
	Feedback          []string
}

// GenerateRequest is the body accepted by POST /api/generate. Variation is an
// optional extension used by the UI's regenerate button to request fresh
// wording while keeping everything else identical.
type GenerateRequest struct {
	Sender    string           `json:"sender"`
	Secret    string           `json:"secret"`
	Scenario  string           `json:"scenario"`
	Formula   Formula          `json:"formula"`
	History   []HistoryMessage `json:"history"`
	Variation int              `json:"variation,omitempty"`
}

// HistoryMessage is one prior public cover message.
type HistoryMessage struct {
	Sender string `json:"sender"`
	Cover  string `json:"cover"`
}

// GenerateResponse is returned by POST /api/generate.
type GenerateResponse struct {
	Cover             string      `json:"cover"`
	NormalizedSecret  string      `json:"normalized_secret"`
	Decoded           string      `json:"decoded"`
	ValidationOK      bool        `json:"validation_ok"`
	Attempts          int         `json:"attempts"`
	Highlights        []Highlight `json:"highlights"`
	MismatchedIndices []int       `json:"mismatched_indices"`
}

// ConfigResponse is returned by GET /api/config and contains no secrets.
type ConfigResponse struct {
	Model             string        `json:"model"`
	MockMode          bool          `json:"mock_mode"`
	Mode              string        `json:"mode"`
	Formulas          []FormulaInfo `json:"formulas"`
	AvailableFormulas []string      `json:"available_formulas"`
	DefaultFormula    string        `json:"default_formula"`
	SoftSecretLimit   int           `json:"soft_secret_limit"`
	MaxSecretLength   int           `json:"max_secret_length"`
	Scenarios         []string      `json:"scenarios"`
	MaxAttempts       int           `json:"max_attempts"`
}

func defaultScenarios() []string {
	return []string{
		"Two devs debugging Docker",
		"Friends planning pizza night",
		"Colleagues discussing deadlines",
		"Roommates picking a movie",
		"Travel buddies planning a weekend",
	}
}

// ---------------------------------------------------------------------------
// Normalization
// ---------------------------------------------------------------------------

// foldLatinUpper maps a Latin letter (upper or title case) to plain ASCII
// letters. It covers Latin-1 Supplement and the common Latin Extended-A set.
// Characters that are not Latin letters, digits, or punctuation are ignored by
// normalizeSecret; this keeps the alphabet reliably startable by an LLM.
func foldLatinUpper(r rune) string {
	switch r {
	case 'A', 'À', 'Á', 'Â', 'Ã', 'Ä', 'Å', 'Ā', 'Ă', 'Ą', 'Ǎ', 'Ǟ', 'Ǡ', 'Ǻ', 'Ȁ', 'Ȃ', 'Ȧ', 'Ⱥ', 'Ḁ', 'Ạ', 'Ả', 'Ấ', 'Ầ', 'Ẩ', 'Ẫ', 'Ậ', 'Ắ', 'Ằ', 'Ẳ', 'Ẵ', 'Ặ':
		return "A"
	case 'B', 'Ɓ', 'Ƃ', 'Ḃ', 'Ḅ', 'Ḇ':
		return "B"
	case 'C', 'Ç', 'Ć', 'Ĉ', 'Ċ', 'Č', 'Ƈ', 'Ḉ':
		return "C"
	case 'D', 'Ð', 'Ď', 'Đ', 'Ɗ', 'Ƌ', 'Ḋ', 'Ḍ', 'Ḏ', 'Ḑ', 'Ḓ':
		return "D"
	case 'E', 'È', 'É', 'Ê', 'Ë', 'Ē', 'Ĕ', 'Ė', 'Ę', 'Ě', 'Ȅ', 'Ȇ', 'Ȩ', 'Ḕ', 'Ḗ', 'Ḙ', 'Ḛ', 'Ḝ', 'Ẹ', 'Ẻ', 'Ẽ', 'Ế', 'Ề', 'Ể', 'Ễ', 'Ệ':
		return "E"
	case 'F', 'Ƒ', 'Ḟ':
		return "F"
	case 'G', 'Ĝ', 'Ğ', 'Ġ', 'Ģ', 'Ɠ', 'Ǧ', 'Ǵ', 'Ḡ':
		return "G"
	case 'H', 'Ĥ', 'Ħ', 'Ȟ', 'Ḣ', 'Ḥ', 'Ḧ', 'Ḩ', 'Ḫ':
		return "H"
	case 'I', 'Ì', 'Í', 'Î', 'Ï', 'Ĩ', 'Ī', 'Ĭ', 'Į', 'İ', 'Ɨ', 'Ǐ', 'Ȉ', 'Ȋ', 'Ḭ', 'Ḯ', 'Ỉ', 'Ị':
		return "I"
	case 'J', 'Ĵ', 'Ɉ':
		return "J"
	case 'K', 'Ķ', 'Ƙ', 'Ǩ', 'Ḱ', 'Ḳ', 'Ḵ':
		return "K"
	case 'L', 'Ĺ', 'Ļ', 'Ľ', 'Ŀ', 'Ł', 'Ƚ', 'Ḷ', 'Ḹ', 'Ḻ', 'Ḽ':
		return "L"
	case 'M', 'Ḿ', 'Ṁ', 'Ṃ':
		return "M"
	case 'N', 'Ñ', 'Ń', 'Ņ', 'Ň', 'Ŋ', 'Ɲ', 'Ǹ', 'Ṅ', 'Ṇ', 'Ṉ', 'Ṋ':
		return "N"
	case 'O', 'Ò', 'Ó', 'Ô', 'Õ', 'Ö', 'Ø', 'Ō', 'Ŏ', 'Ő', 'Ơ', 'Ǒ', 'Ǫ', 'Ǭ', 'Ǿ', 'Ȍ', 'Ȏ', 'Ȫ', 'Ȭ', 'Ȯ', 'Ȱ', 'Ṍ', 'Ṏ', 'Ṑ', 'Ṓ', 'Ọ', 'Ỏ', 'Ố', 'Ồ', 'Ổ', 'Ỗ', 'Ộ', 'Ớ', 'Ờ', 'Ở', 'Ỡ', 'Ợ':
		return "O"
	case 'P', 'Ƥ', 'Ṕ', 'Ṗ':
		return "P"
	case 'R', 'Ŕ', 'Ŗ', 'Ř', 'Ȑ', 'Ȓ', 'Ɍ', 'Ṙ', 'Ṛ', 'Ṝ', 'Ṟ':
		return "R"
	case 'S', 'Ś', 'Ŝ', 'Ş', 'Š', 'Ș', 'Ṡ', 'Ṣ', 'Ṥ', 'Ṧ', 'Ṩ':
		return "S"
	case 'T', 'Ţ', 'Ť', 'Ŧ', 'Ƭ', 'Ʈ', 'Ț', 'Ṫ', 'Ṭ', 'Ṯ', 'Ṱ':
		return "T"
	case 'U', 'Ù', 'Ú', 'Û', 'Ü', 'Ũ', 'Ū', 'Ŭ', 'Ů', 'Ű', 'Ų', 'Ư', 'Ǔ', 'Ǖ', 'Ǘ', 'Ǚ', 'Ǜ', 'Ȕ', 'Ȗ', 'Ṳ', 'Ṵ', 'Ṷ', 'Ṹ', 'Ṻ', 'Ụ', 'Ủ', 'Ứ', 'Ừ', 'Ử', 'Ữ', 'Ự':
		return "U"
	case 'V', 'Ʋ', 'Ṽ', 'Ṿ':
		return "V"
	case 'W', 'Ŵ', 'Ẁ', 'Ẃ', 'Ẅ', 'Ẇ', 'Ẉ':
		return "W"
	case 'X', 'Ẋ', 'Ẍ':
		return "X"
	case 'Y', 'Ý', 'Ÿ', 'Ƴ', 'Ỳ', 'Ỵ', 'Ỷ', 'Ỹ':
		return "Y"
	case 'Z', 'Ź', 'Ż', 'Ž', 'Ƶ', 'Ẑ', 'Ẓ', 'Ẕ':
		return "Z"
	case 'Æ', 'Ǣ', 'Ǽ':
		return "AE"
	case 'Œ':
		return "OE"
	case 'Þ':
		return "TH"
	case 'Ĳ':
		return "IJ"
	case 'ß', 'ẞ':
		return "SS"
	case 'ﬀ':
		return "FF"
	case 'ﬁ':
		return "FI"
	case 'ﬂ':
		return "FL"
	case 'ﬃ':
		return "FFI"
	case 'ﬄ':
		return "FFL"
	case 'ﬅ', 'ﬆ':
		return "ST"
	default:
		return ""
	}
}

// normalizeSecret trims, strips punctuation/digits/symbols, folds accented
// Latin letters to A-Z, and uppercases everything. It is the single source of
// truth for both encoding and decoding, so round trips stay consistent.
func normalizeSecret(input string) []rune {
	upper := strings.ToUpper(input)
	out := make([]rune, 0, len(upper))
	for _, r := range upper {
		if r >= 'A' && r <= 'Z' {
			out = append(out, r)
			continue
		}
		for _, folded := range foldLatinUpper(r) {
			if folded >= 'A' && folded <= 'Z' {
				out = append(out, folded)
			}
		}
	}
	return out
}

func normalizeSecretString(input string) string {
	return string(normalizeSecret(input))
}

// normalizeLetter converts a single output character into the A-Z alphabet.
// It returns 0 for digits, unsupported scripts, or multi-letter expansions.
func normalizeLetter(r rune) rune {
	upper := unicode.ToUpper(r)
	if upper >= 'A' && upper <= 'Z' {
		return upper
	}
	folded := foldLatinUpper(upper)
	if len(folded) == 1 && folded[0] >= 'A' && folded[0] <= 'Z' {
		return rune(folded[0])
	}
	return 0
}

// inspectWordStart ignores leading punctuation/symbols and returns the rune
// index, raw character, and normalized A-Z letter of the first letter or digit.
// normalized is 0 when the word starts with something that cannot encode a
// payload letter. charIndex is -1 when the word has no letter or digit at all.
func inspectWordStart(word string) (charIndex int, raw rune, normalized rune) {
	for i, r := range []rune(word) {
		if unicode.IsDigit(r) {
			return i, r, 0
		}
		if unicode.IsLetter(r) {
			return i, r, normalizeLetter(r)
		}
	}
	return -1, 0, 0
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

// validateCoverMessage splits the cover text into words (ignoring attached
// punctuation when reading initials), checks every word against the formula,
// and computes the decoded string, highlights, and exact mismatch feedback.
func validateCoverMessage(text string, targets []rune, formula Formula) validationResult {
	words := strings.Fields(text)
	def, ok := formulaRegistry[formula]
	if !ok {
		return validationResult{
			OK:                false,
			Words:             words,
			Highlights:        []Highlight{},
			MismatchedIndices: []int{},
			Feedback:          []string{fmt.Sprintf("Unsupported decoding formula %q.", formula)},
		}
	}
	res := def.Validate(words, targets)
	res.Words = words
	if res.Highlights == nil {
		res.Highlights = []Highlight{}
	}
	if res.MismatchedIndices == nil {
		res.MismatchedIndices = []int{}
	}
	if res.Feedback == nil {
		res.Feedback = []string{}
	}
	return res
}

func validateFirstLetter(words []string, targets []rune) validationResult {
	res := validationResult{
		Highlights:        make([]Highlight, 0, len(words)),
		MismatchedIndices: make([]int, 0),
		Feedback:          make([]string, 0),
	}

	decoded := make([]rune, 0, len(words))
	for i, word := range words {
		charIndex, _, letter := inspectWordStart(word)
		if i < len(targets) && charIndex >= 0 {
			res.Highlights = append(res.Highlights, Highlight{WordIndex: i, CharIndex: charIndex})
		}
		if letter == 0 {
			decoded = append(decoded, '?')
		} else {
			decoded = append(decoded, letter)
		}
	}
	res.Decoded = string(decoded)

	total := len(targets)
	if len(words) > total {
		total = len(words)
	}
	for i := 0; i < total; i++ {
		switch {
		case i >= len(targets):
			res.MismatchedIndices = append(res.MismatchedIndices, i)
			res.Feedback = append(res.Feedback, fmt.Sprintf(
				"Extra word #%d (%q) must be removed; output exactly %d word(s).",
				i+1, words[i], len(targets),
			))
		case i >= len(words):
			res.MismatchedIndices = append(res.MismatchedIndices, i)
			res.Feedback = append(res.Feedback, fmt.Sprintf(
				"Word #%d is missing; it must start with '%c'.",
				i+1, targets[i],
			))
		default:
			_, raw, letter := inspectWordStart(words[i])
			switch {
			case raw == 0:
				res.MismatchedIndices = append(res.MismatchedIndices, i)
				res.Feedback = append(res.Feedback, fmt.Sprintf(
					"Word #%d (%q) contains no letter; it must start with '%c'.",
					i+1, words[i], targets[i],
				))
			case letter != targets[i]:
				res.MismatchedIndices = append(res.MismatchedIndices, i)
				shown := raw
				if letter != 0 {
					shown = letter
				}
				res.Feedback = append(res.Feedback, fmt.Sprintf(
					"Word #%d started with '%c', must start with '%c'.",
					i+1, shown, targets[i],
				))
			}
		}
	}
	res.OK = len(res.MismatchedIndices) == 0
	return res
}

// ---------------------------------------------------------------------------
// Model output cleanup
// ---------------------------------------------------------------------------

var (
	reListMarker   = regexp.MustCompile(`^\s*(?:\d+\s*[\.\):]\s*|[-*•]\s+)`)
	reTemplateEcho = regexp.MustCompile(`^\s*\[[A-Za-z]\]\s*(?:[-–—:]\s*)?`)
)

// cleanCover removes common LLM formatting noise (code fences, list numbering,
// echoed "[M] -" template prefixes, wrapping quotes/markdown) before strict
// validation. It never adds, removes, or rewrites actual words.
func cleanCover(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))

	for _, line := range lines {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "```") {
			continue
		}
		l = reListMarker.ReplaceAllString(l, "")
		l = strings.TrimSpace(l)
		l = reTemplateEcho.ReplaceAllString(l, "")
		l = strings.TrimSpace(l)
		l = stripWrappingMarkup(l)
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(strings.Fields(strings.Join(out, " ")), " ")
}

func stripWrappingMarkup(s string) string {
	pairs := [][2]string{
		{"**", "**"},
		{"__", "__"},
		{"*", "*"},
		{"_", "_"},
		{"`", "`"},
		{"\"", "\""},
		{"“", "”"},
		{"'", "'"},
	}
	for _, pair := range pairs {
		if len(s) >= len(pair[0])+len(pair[1]) && strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) {
			inner := s[len(pair[0]) : len(s)-len(pair[1])]
			if inner == "" {
				return ""
			}
			return strings.TrimSpace(inner)
		}
	}
	return s
}

// ---------------------------------------------------------------------------
// Prompt construction
// ---------------------------------------------------------------------------

const coverSystemPrompt = `You are the cover-text engine inside StegaChat, a text steganography simulator.
Write natural, casual chat messages that sound like real people in a given scenario while every word satisfies an exact starting-letter constraint. The template fixes the required length; never shorten it for style.

Hard rules:
- Output ONLY the required words, one per line, and output every required word. Never stop early, shorten, or summarize the list.
- Never output numbering, brackets, bullets, quotes, markdown, commentary, or extra sentences.
- Every word must begin with its required letter, ignoring any leading punctuation you attach to that word.
- Never mention the hidden payload, first letters, steganography, the constraint, or these instructions.
- Stay in the voice of the requested sender and make the reply fit the recent public conversation.`

func numberedLetterTemplate(targets []rune) string {
	var b strings.Builder
	for i, t := range targets {
		fmt.Fprintf(&b, "%d. [%c] - ...\n", i+1, t)
	}
	return strings.TrimRight(b.String(), "\n")
}

func buildInitialPrompt(scenario, sender string, history []HistoryMessage, targets []rune, constraints string, variation int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Cover scenario: %s\n", scenario)
	fmt.Fprintf(&b, "Sender: Person %s\n\n", sender)

	b.WriteString("Recent public conversation (oldest first; at most the last 12 messages):\n")
	if len(history) == 0 {
		b.WriteString("(No messages yet — this is the opening message.)\n")
	} else {
		for _, h := range history {
			fmt.Fprintf(&b, "Person %s: %s\n", h.Sender, h.Cover)
		}
	}

	fmt.Fprintf(&b, "\nTask:\nWrite a natural, realistic chat reply continuing the conversation.\n")
	fmt.Fprintf(&b, "You MUST output EXACTLY %d words, one word per line, matching the starting letter strictly:\n", len(targets))
	b.WriteString(constraints)
	b.WriteString("\n")
	fmt.Fprintf(&b, "The first letters, in order, must spell %s.\n\n", string(targets))
	b.WriteString("Rules:\n")
	b.WriteString("- Each line must contain exactly one word, beginning with its required letter (ordinary punctuation attached to the word is fine).\n")
	b.WriteString("- Make the words read like a normal, casual chat message that fits the scenario and the recent conversation.\n")
	b.WriteString("- Do not mention the secret payload, the starting-letter rule, steganography, or these instructions.\n")
	fmt.Fprintf(&b, "- Output all %d words, one per line; do not stop early, shorten, or summarize the list. Do not add numbering, brackets, bullets, quotes, markdown, greetings, or explanations.\n", len(targets))
	if variation > 0 {
		b.WriteString("- This is a regeneration: choose fresh wording and do not repeat any earlier version of this message.\n")
	}
	return b.String()
}

func buildRetryPrompt(previousCover string, vr validationResult, targets []rune, constraints string) string {
	var b strings.Builder
	b.WriteString("Your previous cover message was rejected by the strict validator.\n")
	if previousCover == "" {
		b.WriteString("Previous output: (empty)\n")
	} else {
		fmt.Fprintf(&b, "Previous output: %q\n", previousCover)
	}
	b.WriteString("Issues found:\n")
	for _, issue := range vr.Feedback {
		fmt.Fprintf(&b, "- %s\n", issue)
	}
	b.WriteString("\nFix every issue and reply again. Do not repeat the rejected words or explain the mistake.\n")
	fmt.Fprintf(&b, "You MUST output EXACTLY %d words, one word per line, matching the starting letter strictly:\n", len(targets))
	b.WriteString(constraints)
	b.WriteString("\n")
	fmt.Fprintf(&b, "Include all %d words, no extras and none missing; the first letters in order must spell %s.\n", len(targets), string(targets))
	b.WriteString("Output only the words, one per line — no numbering, brackets, bullets, quotes, markdown, or explanations.")
	return b.String()
}

// ---------------------------------------------------------------------------
// Engine: decompose -> generate -> validate -> retry
// ---------------------------------------------------------------------------

// StegoEngine owns the LLM (or mock) generation pipeline.
type StegoEngine struct {
	cfg       Config
	completer Completer // nil in mock mode
}

func NewStegoEngine(cfg Config) *StegoEngine {
	e := &StegoEngine{cfg: cfg}
	if !cfg.MockMode {
		e.completer = NewOpenAIClient(cfg)
	}
	return e
}

func (e *StegoEngine) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	scenario := collapseWhitespace(req.Scenario)
	if scenario == "" {
		return GenerateResponse{}, badRequest("scenario is required")
	}
	if utf8.RuneCountInString(scenario) > maxScenarioRunes {
		return GenerateResponse{}, badRequest("scenario is too long (max %d characters)", maxScenarioRunes)
	}

	sender := strings.ToUpper(strings.TrimSpace(req.Sender))
	if sender != "A" && sender != "B" {
		return GenerateResponse{}, badRequest(`sender must be "A" or "B"`)
	}

	formula := Formula(strings.TrimSpace(string(req.Formula)))
	if formula == "" {
		formula = FormulaFirstLetter
	}
	def, ok := formulaRegistry[formula]
	if !ok {
		return GenerateResponse{}, badRequest("unsupported decoding formula %q", formula)
	}

	targets := normalizeSecret(req.Secret)
	if len(targets) == 0 {
		return GenerateResponse{}, badRequest("secret must contain at least one letter (A-Z)")
	}
	if len(targets) > maxSecretLetters {
		return GenerateResponse{}, badRequest("secret is too long: %d letters after normalization (max %d)", len(targets), maxSecretLetters)
	}

	variation := req.Variation
	if variation < 0 {
		variation = 0
	}
	if variation > 1000 {
		variation = 1000
	}

	history := sanitizeHistory(req.History)
	constraints := def.Template(targets)

	if e.cfg.MockMode {
		cover := mockCoverText(scenario, sender, history, targets, variation, def)
		vr := validateCoverMessage(cover, targets, formula)
		return newGenerateResponse(cover, vr, targets, 1), nil
	}

	messages := []ChatMessage{
		{Role: "system", Content: coverSystemPrompt},
		{Role: "user", Content: buildInitialPrompt(scenario, sender, history, targets, constraints, variation)},
	}

	type candidate struct {
		cover  string
		result validationResult
		cost   int
	}
	var best *candidate

	for attempt := 1; attempt <= maxGenerationAttempts; attempt++ {
		raw, err := e.completeWithBudget(ctx, messages, len(targets))
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return GenerateResponse{}, ctxErr
			}
			return GenerateResponse{}, &apiError{
				Status:  http.StatusBadGateway,
				Message: "LLM request failed: " + err.Error(),
			}
		}

		cleaned := cleanCover(raw)
		vr := validateCoverMessage(cleaned, targets, formula)
		cover := strings.Join(vr.Words, " ")
		cost := attemptCost(vr, targets)
		if best == nil || cost < best.cost {
			best = &candidate{cover: cover, result: vr, cost: cost}
		}
		if vr.OK {
			return newGenerateResponse(cover, vr, targets, attempt), nil
		}
		if attempt < maxGenerationAttempts {
			assistantContent := cleaned
			if assistantContent == "" {
				assistantContent = "(empty response)"
			}
			messages = append(messages,
				ChatMessage{Role: "assistant", Content: assistantContent},
				ChatMessage{Role: "user", Content: buildRetryPrompt(cleaned, vr, targets, constraints)},
			)
		}
	}

	// All attempts were generated but none validated: return the closest attempt
	// with full mismatch metadata so the UI can flag the exact broken letters.
	return newGenerateResponse(best.cover, best.result, targets, maxGenerationAttempts), nil
}

// completeWithBudget calls the completer with a length-aware completion-token
// budget. If the provider still reports finish_reason=length (the response was
// cut off before all words were emitted), the budget is doubled and the same
// attempt is retried instead of returning a silently truncated cover.
func (e *StegoEngine) completeWithBudget(ctx context.Context, messages []ChatMessage, wordCount int) (string, error) {
	budget := generationTokenBudget(e.cfg.LLMMaxTokens, wordCount)
	budgeted, hasBudgetedCompleter := e.completer.(BudgetedCompleter)

	for escalated := 0; ; escalated++ {
		var (
			raw string
			err error
		)
		if hasBudgetedCompleter {
			raw, err = budgeted.CompleteWithMaxTokens(ctx, messages, budget)
		} else {
			raw, err = e.completer.Complete(ctx, messages)
		}
		if err == nil {
			return raw, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}

		var truncated *truncatedResponseError
		if errors.As(err, &truncated) && escalated < maxTruncationEscalations && budget < maxRequestTokens {
			next := nextTokenBudget(budget)
			if next > budget {
				log.Printf("LLM response truncated at max_tokens=%d for %d-word cover; retrying with max_tokens=%d", budget, wordCount, next)
				budget = next
				continue
			}
		}
		return "", err
	}
}

// attemptCost ranks failed attempts when none validates. Every broken letter
// or word costs one point, and a wrong word count costs extra so a candidate
// with the right length is preferred over one with stray or missing words.
func attemptCost(vr validationResult, targets []rune) int {
	diff := len(vr.Words) - len(targets)
	if diff < 0 {
		diff = -diff
	}
	return len(vr.MismatchedIndices) + diff
}

func newGenerateResponse(cover string, vr validationResult, targets []rune, attempts int) GenerateResponse {
	highlights := vr.Highlights
	if highlights == nil {
		highlights = []Highlight{}
	}
	mismatched := vr.MismatchedIndices
	if mismatched == nil {
		mismatched = []int{}
	}
	return GenerateResponse{
		Cover:             strings.Join(strings.Fields(cover), " "),
		NormalizedSecret:  string(targets),
		Decoded:           vr.Decoded,
		ValidationOK:      vr.OK,
		Attempts:          attempts,
		Highlights:        highlights,
		MismatchedIndices: mismatched,
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

func sanitizeHistory(in []HistoryMessage) []HistoryMessage {
	clean := make([]HistoryMessage, 0, len(in))
	for _, h := range in {
		sender := strings.ToUpper(strings.TrimSpace(h.Sender))
		if sender != "A" && sender != "B" {
			continue
		}
		cover := collapseWhitespace(h.Cover)
		if cover == "" {
			continue
		}
		clean = append(clean, HistoryMessage{
			Sender: sender,
			Cover:  truncateRunes(cover, maxHistoryCoverRunes),
		})
	}
	if len(clean) > historyPromptLimit {
		clean = clean[len(clean)-historyPromptLimit:]
	}
	return clean
}
