package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestNormalizeSecret(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"trims and strips punctuation and digits", "  Meet me at 8!! ", "MEETMEAT"},
		{"strips symbols and emoji", "café ☕ 42", "CAFE"},
		{"folds eszett", "ßeta", "SSETA"},
		{"folds ligatures and accents", "Ægir œuf naïve Łódź", "AEGIROEUFNAIVELODZ"},
		{"folds typographic ligatures", "ﬁle ﬃ", "FILEFFI"},
		{"drops unsupported scripts", "秘密", ""},
		{"only punctuation", "!!! 123 ...", ""},
		{"separators disappear", "a-b_c.d\ne", "ABCDE"},
		{"turkish dotted I", "İstanbul", "ISTANBUL"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeSecretString(tc.in); got != tc.want {
				t.Fatalf("normalizeSecretString(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestNormalizeSecretIdempotent(t *testing.T) {
	once := normalizeSecretString("  Café—time!  ")
	if twice := normalizeSecretString(once); twice != once {
		t.Fatalf("normalization is not idempotent: %q -> %q", once, twice)
	}
}

func TestValidateCoverMessageSuccess(t *testing.T) {
	targets := []rune("MEET")
	cases := []struct {
		name        string
		cover       string
		wantIndices []int
	}{
		{"plain", "Maybe everyone eats tacos.", []int{0, 0, 0, 0}},
		{"attached punctuation", `"Maybe," "everyone" (eats) tacos!`, []int{1, 1, 1, 0}},
		{"case insensitive", "maybe EVERYONE Eats TACOS", []int{0, 0, 0, 0}},
		{"accented initials fold", "Mardi évidemment eats tacos", []int{0, 0, 0, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := validateCoverMessage(tc.cover, targets, FormulaFirstLetter)
			if !got.OK {
				t.Fatalf("expected OK, got %+v", got)
			}
			if got.Decoded != "MEET" {
				t.Fatalf("decoded = %q, want MEET", got.Decoded)
			}
			if len(got.MismatchedIndices) != 0 {
				t.Fatalf("mismatched = %v, want none", got.MismatchedIndices)
			}
			if len(got.Highlights) != 4 {
				t.Fatalf("highlights = %+v, want 4", got.Highlights)
			}
			for i, h := range got.Highlights {
				if h.WordIndex != i || h.CharIndex != tc.wantIndices[i] {
					t.Fatalf("highlight[%d] = %+v, want word %d char %d", i, h, i, tc.wantIndices[i])
				}
			}
		})
	}
}

func TestValidateCoverMessageMismatches(t *testing.T) {
	targets := []rune("MEET")

	t.Run("wrong initial", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone adores tacos.", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if got.Decoded != "MEAT" {
			t.Fatalf("decoded = %q, want MEAT", got.Decoded)
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{2})
		if len(got.Feedback) != 1 || got.Feedback[0] != "Word #3 started with 'A', must start with 'E'." {
			t.Fatalf("feedback = %q", got.Feedback)
		}
	})

	t.Run("extra word", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone eats tacos tonight.", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if got.Decoded != "MEETT" {
			t.Fatalf("decoded = %q, want MEETT", got.Decoded)
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{4})
		if len(got.Feedback) != 1 || !strings.Contains(got.Feedback[0], "Extra word #5") {
			t.Fatalf("feedback = %q", got.Feedback)
		}
	})

	t.Run("missing word", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone eats.", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if got.Decoded != "MEE" {
			t.Fatalf("decoded = %q, want MEE", got.Decoded)
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{3})
		if len(got.Feedback) != 1 || got.Feedback[0] != "Word #4 is missing; it must start with 'T'." {
			t.Fatalf("feedback = %q", got.Feedback)
		}
	})

	t.Run("word with no letter", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone ... tacos.", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if got.Decoded != "ME?T" {
			t.Fatalf("decoded = %q, want ME?T", got.Decoded)
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{2})
		if len(got.Feedback) != 1 || !strings.Contains(got.Feedback[0], "contains no letter") {
			t.Fatalf("feedback = %q", got.Feedback)
		}
		// A letter-less word has no highlightable character.
		if len(got.Highlights) != 3 {
			t.Fatalf("highlights = %+v, want 3", got.Highlights)
		}
	})

	t.Run("digit initial", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone 9lives tacos.", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if got.Decoded != "ME?T" {
			t.Fatalf("decoded = %q, want ME?T", got.Decoded)
		}
		if len(got.Feedback) != 1 || got.Feedback[0] != "Word #3 started with '9', must start with 'E'." {
			t.Fatalf("feedback = %q", got.Feedback)
		}
	})

	t.Run("multiple problems", func(t *testing.T) {
		got := validateCoverMessage("Maybe monkeys eat tacos extra.", []rune("MEET"), FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{1, 4})
		if len(got.Feedback) != 2 {
			t.Fatalf("feedback = %q, want 2 issues", got.Feedback)
		}
	})

	t.Run("empty output", func(t *testing.T) {
		got := validateCoverMessage("   ", targets, FormulaFirstLetter)
		if got.OK {
			t.Fatal("expected validation failure")
		}
		assertInts(t, "mismatched", got.MismatchedIndices, []int{0, 1, 2, 3})
		if got.Highlights == nil || len(got.Highlights) != 0 {
			t.Fatalf("highlights = %#v, want empty non-nil slice", got.Highlights)
		}
	})

	t.Run("unknown formula", func(t *testing.T) {
		got := validateCoverMessage("Maybe everyone eats tacos.", targets, Formula("bogus"))
		if got.OK {
			t.Fatal("expected validation failure")
		}
		if len(got.Feedback) != 1 || !strings.Contains(got.Feedback[0], "Unsupported decoding formula") {
			t.Fatalf("feedback = %q", got.Feedback)
		}
	})
}

func assertInts(t *testing.T, label string, got, want []int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", label, got, want)
		}
	}
}

func TestCleanCover(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			"plain lines",
			"Maybe\neveryone\neats\ntacos.",
			"Maybe everyone eats tacos.",
		},
		{
			"code fence",
			"```text\nMaybe\neveryone\neats\ntacos.\n```",
			"Maybe everyone eats tacos.",
		},
		{
			"numbered lines",
			"1. Maybe\n2. everyone\n3. eats\n4. tacos.",
			"Maybe everyone eats tacos.",
		},
		{
			"echoed template",
			"1. [M] - Maybe\n2. [E] - everyone\n3. [E] - eats\n4. [T] - tacos.",
			"Maybe everyone eats tacos.",
		},
		{
			"bullets and CRLF",
			"- Maybe\r\n- everyone\r\n- eats\r\n- tacos.",
			"Maybe everyone eats tacos.",
		},
		{
			"markdown and quotes",
			"**Maybe**\n\"everyone\"\n`eats`\n'tacos.'",
			"Maybe everyone eats tacos.",
		},
		{
			"numbering without space",
			"1.Maybe\n2)everyone\n3: eats\n4. tacos.",
			"Maybe everyone eats tacos.",
		},
		{
			"empty",
			"```\n\n```",
			"",
		},
		{
			"does not remove real words",
			"Sure! Here it is:\nMaybe\neveryone\neats\ntacos.",
			"Sure! Here it is: Maybe everyone eats tacos.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanCover(tc.raw); got != tc.want {
				t.Fatalf("cleanCover(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNumberedLetterTemplate(t *testing.T) {
	got := numberedLetterTemplate([]rune("SECRET"))
	want := "1. [S] - ...\n2. [E] - ...\n3. [C] - ...\n4. [R] - ...\n5. [E] - ...\n6. [T] - ..."
	if got != want {
		t.Fatalf("template =\n%s\nwant:\n%s", got, want)
	}
}

func TestBuildInitialPrompt(t *testing.T) {
	history := make([]HistoryMessage, 0, 15)
	for i := 0; i < 15; i++ {
		history = append(history, HistoryMessage{
			Sender: "A",
			Cover:  "message-" + string(rune('a'+i)),
		})
	}
	clean := sanitizeHistory(history)
	if len(clean) != historyPromptLimit {
		t.Fatalf("history length = %d, want %d", len(clean), historyPromptLimit)
	}
	if clean[0].Cover != "message-d" || clean[len(clean)-1].Cover != "message-o" {
		t.Fatalf("history window = %q ... %q", clean[0].Cover, clean[len(clean)-1].Cover)
	}

	targets := []rune("SECRET")
	prompt := buildInitialPrompt("Two devs debugging Docker", "B", clean, targets, numberedLetterTemplate(targets), 0)
	for _, want := range []string{
		"Cover scenario: Two devs debugging Docker",
		"Sender: Person B",
		"Person A: message-d",
		"Person A: message-o",
		"EXACTLY 6 words",
		"1. [S] - ...",
		"6. [T] - ...",
		"must spell SECRET",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "message-c") {
		t.Error("prompt included history older than the last 12 messages")
	}
	if strings.Contains(prompt, "regeneration") {
		t.Error("non-regeneration prompt unexpectedly mentions regeneration")
	}

	regenPrompt := buildInitialPrompt("Topic", "A", nil, targets, numberedLetterTemplate(targets), 2)
	if !strings.Contains(regenPrompt, "opening message") || !strings.Contains(regenPrompt, "regeneration") {
		t.Errorf("regeneration prompt missing expected context:\n%s", regenPrompt)
	}
}

func TestSanitizeHistory(t *testing.T) {
	long := strings.Repeat("x", 700)
	got := sanitizeHistory([]HistoryMessage{
		{Sender: "a", Cover: "  hello   there  "},
		{Sender: "C", Cover: "ignored"},
		{Sender: "B", Cover: "   "},
		{Sender: "b", Cover: long},
	})
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Sender != "A" || got[0].Cover != "hello there" {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].Sender != "B" || utf8.RuneCountInString(got[1].Cover) != maxHistoryCoverRunes+1 {
		t.Fatalf("second not truncated to %d runes + ellipsis: %d runes", maxHistoryCoverRunes, utf8.RuneCountInString(got[1].Cover))
	}
	if !strings.HasSuffix(got[1].Cover, "…") {
		t.Fatal("truncated cover should end with an ellipsis")
	}
}

func TestBuildRetryPrompt(t *testing.T) {
	targets := []rune("MEET")
	vr := validateCoverMessage("Maybe everyone adores tacos.", targets, FormulaFirstLetter)
	prompt := buildRetryPrompt("Maybe everyone adores tacos.", vr, targets, numberedLetterTemplate(targets))
	for _, want := range []string{
		"rejected by the strict validator",
		"Maybe everyone adores tacos.",
		"- Word #3 started with 'A', must start with 'E'.",
		"EXACTLY 4 words",
		"1. [M] - ...",
		"4. [T] - ...",
		"must spell MEET",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("retry prompt missing %q\n%s", want, prompt)
		}
	}
}

// fakeCompleter records every call (including requested token budgets) and
// returns scripted replies/errors.
type fakeCompleter struct {
	mu        sync.Mutex
	replies   []string
	errs      []error
	calls     [][]ChatMessage
	maxTokens []int
}

func (f *fakeCompleter) Complete(_ context.Context, messages []ChatMessage) (string, error) {
	return f.complete(messages, 0)
}

func (f *fakeCompleter) CompleteWithMaxTokens(_ context.Context, messages []ChatMessage, maxTokens int) (string, error) {
	return f.complete(messages, maxTokens)
}

func (f *fakeCompleter) complete(messages []ChatMessage, maxTokens int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := append([]ChatMessage(nil), messages...)
	f.calls = append(f.calls, cp)
	f.maxTokens = append(f.maxTokens, maxTokens)
	idx := len(f.calls) - 1
	if idx < len(f.errs) && f.errs[idx] != nil {
		return "", f.errs[idx]
	}
	if idx < len(f.replies) {
		return f.replies[idx], nil
	}
	return "", errors.New("fake completer ran out of replies")
}

func newLiveTestEngine(fc Completer) *StegoEngine {
	cfg := Config{
		MockMode:       false,
		LLMModel:       "test-model",
		LLMBaseURL:     "http://example.invalid/v1",
		LLMTimeout:     0,
		LLMTemperature: 0.8,
		LLMMaxTokens:   200,
	}
	return &StegoEngine{cfg: cfg, completer: fc}
}

func mockEngine() *StegoEngine {
	return NewStegoEngine(Config{MockMode: true, LLMModel: defaultModel})
}

func TestGenerationTokenBudget(t *testing.T) {
	cases := []struct {
		name       string
		configured int
		words      int
		want       int
	}{
		{"19-letter secret with 512 base", 512, 19, 512 + 96*19},
		{"64-letter secret with default base", 256, 64, 256 + 96*64},
		{"configured larger base is preserved", 8192, 64, 8192 + 96*64},
		{"zero configured uses default base", 0, 1, defaultMaxTokens + 96},
		{"negative configured uses default base", -10, 0, defaultMaxTokens},
		{"negative word count treated as zero", 512, -5, 512},
		{"hard cap", 8192, 1000, maxRequestTokens},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := generationTokenBudget(tc.configured, tc.words); got != tc.want {
				t.Fatalf("generationTokenBudget(%d, %d) = %d, want %d", tc.configured, tc.words, got, tc.want)
			}
		})
	}

	short := generationTokenBudget(512, 4)
	long := generationTokenBudget(512, 19)
	if long <= 512 {
		t.Fatalf("long-secret budget %d did not grow beyond the configured base", long)
	}
	if long <= short {
		t.Fatalf("long-secret budget %d should exceed short-secret budget %d", long, short)
	}
	if got := nextTokenBudget(2336); got != 4672 {
		t.Fatalf("nextTokenBudget(2336) = %d, want 4672", got)
	}
	if got := nextTokenBudget(maxRequestTokens); got != maxRequestTokens {
		t.Fatalf("nextTokenBudget(cap) = %d, want %d", got, maxRequestTokens)
	}
}

func TestEngineLongSecretRequestsScaledTokenBudget(t *testing.T) {
	secret := "SECRETMESSAGEFORTWO"
	targets := normalizeSecret(secret)
	if len(targets) != 19 {
		t.Fatalf("test secret length = %d, want 19", len(targets))
	}
	cover := mockCoverText("Two devs debugging Docker", "A", nil, targets, 0, formulaRegistry[FormulaFirstLetter])
	if got := len(strings.Fields(cover)); got != 19 {
		t.Fatalf("fixture cover has %d words, want 19: %q", got, cover)
	}

	fc := &fakeCompleter{replies: []string{cover}}
	engine := newLiveTestEngine(fc)
	engine.cfg.LLMMaxTokens = 512

	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: secret, Scenario: "Two devs debugging Docker", Formula: FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !resp.ValidationOK || resp.Attempts != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	if got := len(strings.Fields(resp.Cover)); got != 19 {
		t.Fatalf("returned cover has %d words, want all 19: %q", got, resp.Cover)
	}
	if got, want := len(strings.Fields(resp.Cover)), len(strings.Fields(cover)); got != want {
		t.Fatalf("cover truncated from %d to %d words", want, got)
	}
	wantBudget := generationTokenBudget(512, 19)
	if len(fc.maxTokens) != 1 || fc.maxTokens[0] != wantBudget {
		t.Fatalf("requested max_tokens = %v, want [%d]", fc.maxTokens, wantBudget)
	}
	if fc.maxTokens[0] <= 512 {
		t.Fatalf("long secret still used the low fixed budget: %d", fc.maxTokens[0])
	}
}

func TestEngineEscalatesTokenBudgetOnTruncatedResponse(t *testing.T) {
	secret := "SECRETMESSAGEFORTWO"
	targets := normalizeSecret(secret)
	cover := mockCoverText("Topic", "A", nil, targets, 0, formulaRegistry[FormulaFirstLetter])

	fc := &fakeCompleter{
		// Call 0 is cut off by the provider; call 1 succeeds after escalation.
		replies: []string{"", cover},
		errs: []error{&truncatedResponseError{
			FinishReason: "length",
			Partial:      "Still\nexperiencing\ncontainer\nrestarts\nevery\ntime",
		}},
	}
	engine := newLiveTestEngine(fc)
	engine.cfg.LLMMaxTokens = 512

	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: secret, Scenario: "Topic", Formula: FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !resp.ValidationOK || resp.Attempts != 1 {
		t.Fatalf("truncation escalation should not consume a validation attempt: %+v", resp)
	}
	if got := len(strings.Fields(resp.Cover)); got != 19 {
		t.Fatalf("cover has %d words, want 19", got)
	}
	initial := generationTokenBudget(512, 19)
	assertInts(t, "token budgets", fc.maxTokens, []int{initial, nextTokenBudget(initial)})
	if len(fc.calls) != 2 {
		t.Fatalf("completer calls = %d, want 2", len(fc.calls))
	}
	if fc.calls[1][1].Content != fc.calls[0][1].Content {
		t.Fatal("truncation escalation should retry the same prompt with a larger budget")
	}
}

func TestEngineTruncationEscalationIsBounded(t *testing.T) {
	truncated := &truncatedResponseError{FinishReason: "length", Partial: "Half a cover"}
	fc := &fakeCompleter{errs: []error{truncated, truncated, truncated, truncated, truncated, truncated}}
	engine := newLiveTestEngine(fc)
	engine.cfg.LLMMaxTokens = 512

	_, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: "MEET", Scenario: "Topic", Formula: FormulaFirstLetter,
	})
	if err == nil {
		t.Fatal("expected an error when every escalated request is still truncated")
	}
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || !strings.Contains(apiErr.Message, "truncated") {
		t.Fatalf("unexpected error: %#v", err)
	}
	wantCalls := maxTruncationEscalations + 1
	if len(fc.calls) != wantCalls {
		t.Fatalf("completer calls = %d, want %d", len(fc.calls), wantCalls)
	}
	if len(fc.maxTokens) != wantCalls {
		t.Fatalf("recorded budgets = %v, want %d entries", fc.maxTokens, wantCalls)
	}
	for i := 1; i < len(fc.maxTokens); i++ {
		if fc.maxTokens[i] <= fc.maxTokens[i-1] {
			t.Fatalf("token budgets did not increase: %v", fc.maxTokens)
		}
	}
}

func TestEngineMockModeAllLetters(t *testing.T) {
	engine := mockEngine()
	secret := "The quick brown fox jumps over the lazy dog!"
	req := GenerateRequest{
		Sender:   "A",
		Secret:   secret,
		Scenario: "Two devs debugging Docker",
		Formula:  FormulaFirstLetter,
	}

	first, err := engine.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !first.ValidationOK {
		t.Fatalf("mock output failed validation: %+v", first)
	}
	if first.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", first.Attempts)
	}
	if first.NormalizedSecret != "THEQUICKBROWNFOXJUMPSOVERTHELAZYDOG" || first.Decoded != first.NormalizedSecret {
		t.Fatalf("secret/decoded = %q / %q", first.NormalizedSecret, first.Decoded)
	}
	if len(first.Highlights) != len(first.NormalizedSecret) {
		t.Fatalf("highlights = %d, want %d", len(first.Highlights), len(first.NormalizedSecret))
	}
	if len(first.MismatchedIndices) != 0 {
		t.Fatalf("mismatched = %v, want none", first.MismatchedIndices)
	}
	if got := len(strings.Fields(first.Cover)); got != len(first.NormalizedSecret) {
		t.Fatalf("cover has %d words, want %d", got, len(first.NormalizedSecret))
	}
	if !strings.HasSuffix(first.Cover, ".") {
		t.Fatalf("mock cover should end with a period: %q", first.Cover)
	}

	again, err := engine.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("Generate again: %v", err)
	}
	if again.Cover != first.Cover {
		t.Fatalf("mock output is not deterministic: %q vs %q", first.Cover, again.Cover)
	}

	regen := req
	regen.Variation = 1
	varied, err := engine.Generate(context.Background(), regen)
	if err != nil {
		t.Fatalf("Generate variation: %v", err)
	}
	if !varied.ValidationOK {
		t.Fatalf("variation failed validation: %+v", varied)
	}
	if varied.Cover == first.Cover {
		t.Fatalf("variation did not change cover: %q", varied.Cover)
	}

	otherSender := req
	otherSender.Sender = "B"
	fromB, err := engine.Generate(context.Background(), otherSender)
	if err != nil {
		t.Fatalf("Generate as B: %v", err)
	}
	if fromB.Cover == first.Cover {
		t.Fatal("sender should influence deterministic mock output")
	}
}

func TestMockCuratedPhrasesAreValid(t *testing.T) {
	if len(mockCuratedPhrases) == 0 {
		t.Fatal("expected curated mock phrases")
	}
	for secret, phrases := range mockCuratedPhrases {
		targets := normalizeSecret(secret)
		if string(targets) != secret {
			t.Errorf("curated key %q is not normalized (got %q)", secret, string(targets))
		}
		if len(phrases) < 2 {
			t.Errorf("%s has %d phrases; need at least 2 so regeneration changes wording", secret, len(phrases))
		}
		for _, phrase := range phrases {
			vr := validateCoverMessage(phrase, targets, FormulaFirstLetter)
			if !vr.OK {
				t.Errorf("curated phrase %q for %s failed validation: decoded %q, feedback %v", phrase, secret, vr.Decoded, vr.Feedback)
			}
		}
	}
}

func TestMockCuratedPhrasesDriveDemoSecrets(t *testing.T) {
	engine := mockEngine()
	gen := func(sender, secret string, variation int) GenerateResponse {
		t.Helper()
		resp, err := engine.Generate(context.Background(), GenerateRequest{
			Sender: sender, Secret: secret, Scenario: "Two devs debugging Docker", Formula: FormulaFirstLetter, Variation: variation,
		})
		if err != nil {
			t.Fatalf("%s/%s/%d: %v", sender, secret, variation, err)
		}
		return resp
	}

	first := gen("A", "MEET", 0)
	if !first.ValidationOK || first.Cover != "Maybe everyone eats tacos." || first.Decoded != "MEET" {
		t.Fatalf("A MEET v0 = %+v", first)
	}
	if again := gen("A", "MEET", 0); again.Cover != first.Cover {
		t.Fatalf("curated mock output is not deterministic: %q vs %q", again.Cover, first.Cover)
	}
	regen := gen("A", "MEET", 1)
	if regen.Cover == first.Cover || regen.Cover != "Most engineers eventually test." || !regen.ValidationOK {
		t.Fatalf("A MEET v1 = %+v", regen)
	}
	fromB := gen("B", "MEET", 0)
	if fromB.Cover != "Most engineers eventually test." || !fromB.ValidationOK {
		t.Fatalf("B MEET v0 = %+v", fromB)
	}
	wrapped := gen("A", "MEET", 3)
	if wrapped.Cover != first.Cover {
		t.Fatalf("variation should cycle curated phrases: %q", wrapped.Cover)
	}

	pizza := gen("B", "pizza!!!", 0)
	if !pizza.ValidationOK || pizza.Cover != "Please, I'm zealously zapping appetizers." {
		t.Fatalf("B PIZZA v0 = %+v", pizza)
	}
}

func TestEngineMockModeShortSecrets(t *testing.T) {
	engine := mockEngine()
	for _, secret := range []string{"A", "zz", "hi!", "Café", "AAAA"} {
		resp, err := engine.Generate(context.Background(), GenerateRequest{
			Sender: "B", Secret: secret, Scenario: "Friends planning pizza night", Formula: FormulaFirstLetter,
		})
		if err != nil {
			t.Fatalf("%q: %v", secret, err)
		}
		if !resp.ValidationOK || resp.Decoded != resp.NormalizedSecret {
			t.Fatalf("%q: bad mock response %+v", secret, resp)
		}
	}
}

func TestEngineRetryThenSuccess(t *testing.T) {
	fc := &fakeCompleter{replies: []string{
		"Maybe everyone adores tacos.",
		"Maybe everyone eats tacos.",
	}}
	engine := newLiveTestEngine(fc)

	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender:   "A",
		Secret:   "MEET",
		Scenario: "Two devs debugging Docker",
		Formula:  FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !resp.ValidationOK || resp.Cover != "Maybe everyone eats tacos." || resp.Decoded != "MEET" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", resp.Attempts)
	}
	if len(fc.calls) != 2 {
		t.Fatalf("completer calls = %d, want 2", len(fc.calls))
	}

	firstCall := fc.calls[0]
	if len(firstCall) != 2 || firstCall[0].Role != "system" || firstCall[1].Role != "user" {
		t.Fatalf("initial messages malformed: %+v", firstCall)
	}
	for _, want := range []string{
		"Two devs debugging Docker",
		"EXACTLY 4 words, one word per line, matching the starting letter strictly",
		"1. [M] - ...",
		"2. [E] - ...",
		"3. [E] - ...",
		"4. [T] - ...",
	} {
		if !strings.Contains(firstCall[1].Content, want) {
			t.Errorf("initial prompt missing %q", want)
		}
	}

	secondCall := fc.calls[1]
	if len(secondCall) != 4 {
		t.Fatalf("retry messages = %d, want 4", len(secondCall))
	}
	if secondCall[2].Role != "assistant" || secondCall[2].Content != "Maybe everyone adores tacos." {
		t.Fatalf("retry assistant message = %+v", secondCall[2])
	}
	if secondCall[3].Role != "user" || !strings.Contains(secondCall[3].Content, "Word #3 started with 'A', must start with 'E'.") {
		t.Fatalf("retry feedback missing exact mismatch: %+v", secondCall[3])
	}
}

func TestEngineReturnsBestAttemptAfterThreeFailures(t *testing.T) {
	fc := &fakeCompleter{replies: []string{
		"Maybe everyone adores tacos.",         // cost 1: letter mismatch at #3
		"Maybe everyone adores tacos tonight.", // cost 2: mismatch at #3 + extra word #5
		"Wrong.",                               // cost 4
	}}
	engine := newLiveTestEngine(fc)

	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "B", Secret: "MEET", Scenario: "Colleagues discussing deadlines", Formula: FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.ValidationOK {
		t.Fatal("expected validation_ok=false")
	}
	if resp.Attempts != maxGenerationAttempts || len(fc.calls) != maxGenerationAttempts {
		t.Fatalf("attempts = %d, calls = %d, want %d", resp.Attempts, len(fc.calls), maxGenerationAttempts)
	}
	if resp.Cover != "Maybe everyone adores tacos." {
		t.Fatalf("best cover = %q, want the first (lowest-cost) attempt", resp.Cover)
	}
	if resp.Decoded != "MEAT" {
		t.Fatalf("decoded = %q, want MEAT", resp.Decoded)
	}
	assertInts(t, "mismatched", resp.MismatchedIndices, []int{2})
	if resp.NormalizedSecret != "MEET" {
		t.Fatalf("normalized_secret = %q", resp.NormalizedSecret)
	}
	if len(resp.Highlights) != 4 {
		t.Fatalf("highlights = %+v, want 4", resp.Highlights)
	}

	thirdCall := fc.calls[2]
	if len(thirdCall) != 6 {
		t.Fatalf("third call messages = %d, want 6", len(thirdCall))
	}
	last := thirdCall[5].Content
	for _, want := range []string{
		"Word #3 started with 'A', must start with 'E'.",
		"Extra word #5",
	} {
		if !strings.Contains(last, want) {
			t.Errorf("second retry feedback missing %q:\n%s", want, last)
		}
	}
}

func TestEngineBestAttemptPrefersRightWordCount(t *testing.T) {
	fc := &fakeCompleter{replies: []string{
		"Maybe everyone eats tacos tonight.", // exact letters, one extra word -> cost 2
		"Maybe everyone adores tacos.",       // right length, one wrong letter -> cost 1
		"Maybe everyone adores tacos extra.", // wrong letter + extra word -> cost 3
	}}
	engine := newLiveTestEngine(fc)
	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: "MEET", Scenario: "Topic", Formula: FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.ValidationOK || resp.Attempts != 3 {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Cover != "Maybe everyone adores tacos." || resp.Decoded != "MEAT" {
		t.Fatalf("best = %q decoded %q, want the right-length candidate", resp.Cover, resp.Decoded)
	}
	assertInts(t, "mismatched", resp.MismatchedIndices, []int{2})
}

func TestEngineStripsFormattingNoise(t *testing.T) {
	fc := &fakeCompleter{replies: []string{
		"```\n1. [M] - Maybe\n2. [E] - everyone\n3. [E] - eats\n4. [T] - tacos.\n```",
	}}
	engine := newLiveTestEngine(fc)
	resp, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: "MEET", Scenario: "Roommates picking a movie", Formula: FormulaFirstLetter,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !resp.ValidationOK || resp.Cover != "Maybe everyone eats tacos." || resp.Attempts != 1 {
		t.Fatalf("formatting noise was not cleaned before validation: %+v", resp)
	}
}

func TestEngineUpstreamError(t *testing.T) {
	fc := &fakeCompleter{errs: []error{errors.New("connection refused")}}
	engine := newLiveTestEngine(fc)
	_, err := engine.Generate(context.Background(), GenerateRequest{
		Sender: "A", Secret: "HI", Scenario: "Topic", Formula: FormulaFirstLetter,
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error type = %T, want *apiError", err)
	}
	if apiErr.Status != 502 || !strings.Contains(apiErr.Message, "LLM request failed: connection refused") {
		t.Fatalf("unexpected API error: %+v", apiErr)
	}
}

func TestEngineRequestValidation(t *testing.T) {
	engine := mockEngine()
	valid := func() GenerateRequest {
		return GenerateRequest{Sender: "A", Secret: "MEET", Scenario: "Topic", Formula: FormulaFirstLetter}
	}
	cases := []struct {
		name    string
		mutate  func(*GenerateRequest)
		wantSub string
	}{
		{"missing scenario", func(r *GenerateRequest) { r.Scenario = "   " }, "scenario is required"},
		{"too long scenario", func(r *GenerateRequest) { r.Scenario = strings.Repeat("x", maxScenarioRunes+1) }, "scenario is too long"},
		{"invalid sender", func(r *GenerateRequest) { r.Sender = "C" }, "sender must be"},
		{"empty sender", func(r *GenerateRequest) { r.Sender = "" }, "sender must be"},
		{"normalizes to empty", func(r *GenerateRequest) { r.Secret = "123 !!! ☕" }, "at least one letter"},
		{"too long secret", func(r *GenerateRequest) { r.Secret = strings.Repeat("a", maxSecretLetters+1) }, "secret is too long"},
		{"planned but unimplemented formula", func(r *GenerateRequest) { r.Formula = FormulaNthLetter }, "unsupported decoding formula"},
		{"unknown formula", func(r *GenerateRequest) { r.Formula = "not_a_formula" }, "unsupported decoding formula"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid()
			tc.mutate(&req)
			_, err := engine.Generate(context.Background(), req)
			if err == nil {
				t.Fatal("expected error")
			}
			var apiErr *apiError
			if !errors.As(err, &apiErr) || apiErr.Status != 400 || !strings.Contains(apiErr.Message, tc.wantSub) {
				t.Fatalf("error = %#v, want 400 containing %q", err, tc.wantSub)
			}
		})
	}

	t.Run("empty formula defaults to first_letter", func(t *testing.T) {
		req := valid()
		req.Formula = ""
		resp, err := engine.Generate(context.Background(), req)
		if err != nil || !resp.ValidationOK {
			t.Fatalf("resp=%+v err=%v", resp, err)
		}
	})

	t.Run("normalizes accented and punctuated secret", func(t *testing.T) {
		req := valid()
		req.Secret = "  café—42! "
		resp, err := engine.Generate(context.Background(), req)
		if err != nil || resp.NormalizedSecret != "CAFE" || resp.Decoded != "CAFE" || !resp.ValidationOK {
			t.Fatalf("resp=%+v err=%v", resp, err)
		}
	})

	t.Run("clamps variation", func(t *testing.T) {
		req := valid()
		req.Variation = -5
		negative, err := engine.Generate(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		req.Variation = 0
		zero, err := engine.Generate(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if negative.Cover != zero.Cover {
			t.Fatalf("negative variation should clamp to 0: %q vs %q", negative.Cover, zero.Cover)
		}
	})
}
