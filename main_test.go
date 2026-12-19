package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseMockMode(t *testing.T) {
	cases := []struct {
		raw      string
		hasKey   bool
		wantMock bool
		wantErr  bool
	}{
		{"", false, true, false},
		{"", true, false, false},
		{"auto", false, true, false},
		{"auto", true, false, false},
		{"true", false, true, false},
		{"TRUE", true, true, false},
		{"1", false, true, false},
		{"yes", false, true, false},
		{"on", false, true, false},
		{"false", false, false, false},
		{"FALSE", true, false, false},
		{"0", true, false, false},
		{"no", true, false, false},
		{"off", true, false, false},
		{"maybe", false, false, true},
	}
	for _, tc := range cases {
		got, err := parseMockMode(tc.raw, tc.hasKey)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseMockMode(%q, %v) error = %v, wantErr %v", tc.raw, tc.hasKey, err, tc.wantErr)
			continue
		}
		if got != tc.wantMock {
			t.Errorf("parseMockMode(%q, %v) = %v, want %v", tc.raw, tc.hasKey, got, tc.wantMock)
		}
	}
}

func setCleanConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PORT", "MOCK_MODE", "LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL",
		"LLM_TIMEOUT_SECONDS", "LLM_TEMPERATURE", "LLM_MAX_TOKENS",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadConfigDefaultsInAutoMock(t *testing.T) {
	setCleanConfigEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !cfg.MockMode {
		t.Error("expected automatic mock mode with empty API key")
	}
	if cfg.Addr != ":8080" {
		t.Errorf("Addr = %q, want :8080", cfg.Addr)
	}
	if cfg.LLMBaseURL != defaultBaseURL || cfg.LLMModel != defaultModel {
		t.Errorf("defaults = %q, %q", cfg.LLMBaseURL, cfg.LLMModel)
	}
	if cfg.LLMTimeout != 45*time.Second || cfg.LLMTemperature != 0.8 || cfg.LLMMaxTokens != 256 {
		t.Errorf("LLM tuning defaults = %v, %v, %d", cfg.LLMTimeout, cfg.LLMTemperature, cfg.LLMMaxTokens)
	}
	if cfg.ActiveModel() != mockModelName {
		t.Errorf("ActiveModel() = %q, want mock model", cfg.ActiveModel())
	}
}

func TestLoadConfigPrecedence(t *testing.T) {
	t.Run("auto with API key is live", func(t *testing.T) {
		setCleanConfigEnv(t)
		t.Setenv("LLM_API_KEY", "sk-test")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MockMode || cfg.ActiveModel() != defaultModel {
			t.Fatalf("expected live mode, got mock=%v model=%q", cfg.MockMode, cfg.ActiveModel())
		}
	})

	t.Run("explicit false without key allows keyless local endpoint", func(t *testing.T) {
		setCleanConfigEnv(t)
		t.Setenv("MOCK_MODE", "false")
		t.Setenv("LLM_BASE_URL", "http://localhost:11434/v1")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MockMode {
			t.Fatal("MOCK_MODE=false should disable mock mode even without an API key")
		}
		if cfg.LLMBaseURL != "http://localhost:11434/v1" {
			t.Errorf("base URL = %q", cfg.LLMBaseURL)
		}
	})

	t.Run("explicit true wins over API key", func(t *testing.T) {
		setCleanConfigEnv(t)
		t.Setenv("MOCK_MODE", "true")
		t.Setenv("LLM_API_KEY", "sk-test")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.MockMode || cfg.ActiveModel() != mockModelName {
			t.Fatalf("expected mock mode, got mock=%v model=%q", cfg.MockMode, cfg.ActiveModel())
		}
	})
}

func TestLoadConfigCustomValues(t *testing.T) {
	setCleanConfigEnv(t)
	t.Setenv("PORT", "9090")
	t.Setenv("LLM_API_KEY", "sk-test")
	t.Setenv("LLM_BASE_URL", "https://openrouter.ai/api/v1///")
	t.Setenv("LLM_MODEL", "openai/gpt-4o-mini")
	t.Setenv("LLM_TIMEOUT_SECONDS", "12")
	t.Setenv("LLM_TEMPERATURE", "0.25")
	t.Setenv("LLM_MAX_TOKENS", "512")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Addr != ":9090" {
		t.Errorf("Addr = %q", cfg.Addr)
	}
	if cfg.LLMBaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("base URL = %q", cfg.LLMBaseURL)
	}
	if cfg.LLMModel != "openai/gpt-4o-mini" || cfg.ActiveModel() != "openai/gpt-4o-mini" {
		t.Errorf("model = %q / %q", cfg.LLMModel, cfg.ActiveModel())
	}
	if cfg.LLMTimeout != 12*time.Second || cfg.LLMTemperature != 0.25 || cfg.LLMMaxTokens != 512 {
		t.Errorf("tuning = %v, %v, %d", cfg.LLMTimeout, cfg.LLMTemperature, cfg.LLMMaxTokens)
	}

	t.Run("explicit port with colon is kept", func(t *testing.T) {
		setCleanConfigEnv(t)
		t.Setenv("PORT", ":7777")
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Addr != ":7777" {
			t.Errorf("Addr = %q", cfg.Addr)
		}
	})
}

func TestLoadConfigRejectsInvalidTuning(t *testing.T) {
	cases := []struct {
		key   string
		value string
	}{
		{"MOCK_MODE", "sometimes"},
		{"LLM_TIMEOUT_SECONDS", "0"},
		{"LLM_TIMEOUT_SECONDS", "abc"},
		{"LLM_TIMEOUT_SECONDS", "601"},
		{"LLM_TEMPERATURE", "2.5"},
		{"LLM_TEMPERATURE", "nan"},
		{"LLM_MAX_TOKENS", "8"},
		{"LLM_MAX_TOKENS", "abc"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			setCleanConfigEnv(t)
			t.Setenv(tc.key, tc.value)
			if _, err := loadConfig(); err == nil {
				t.Fatalf("expected error for %s=%q", tc.key, tc.value)
			}
		})
	}
}

func TestParseDotEnvValue(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain", "plain"},
		{"  spaced  ", "spaced"},
		{`"quoted value"`, "quoted value"},
		{`'single quoted'`, "single quoted"},
		{`"line\nbreak"`, "line\nbreak"},
		{`value # trailing comment`, "value"},
		{"value#notcomment", "value#notcomment"},
		{`""`, ""},
	}
	for _, tc := range cases {
		if got := parseDotEnvValue(tc.in); got != tc.want {
			t.Errorf("parseDotEnvValue(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "\ufeff# comment\n" +
		"STEGA_TEST_NEW=from-file\n" +
		"export STEGA_TEST_EXPORTED=\"hello world\"\n" +
		"STEGA_TEST_QUOTED='single value'\n" +
		"STEGA_TEST_COMMENT=value # note\n" +
		"STEGA_TEST_EXISTING=from-file\n" +
		"IGNORED LINE\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"STEGA_TEST_NEW", "STEGA_TEST_EXPORTED", "STEGA_TEST_QUOTED", "STEGA_TEST_COMMENT"} {
		os.Unsetenv(key)
		t.Cleanup(func() { _ = os.Unsetenv(key) })
	}
	t.Setenv("STEGA_TEST_EXISTING", "keep-me")

	if err := loadDotEnv(path); err != nil {
		t.Fatalf("loadDotEnv: %v", err)
	}
	want := map[string]string{
		"STEGA_TEST_NEW":      "from-file",
		"STEGA_TEST_EXPORTED": "hello world",
		"STEGA_TEST_QUOTED":   "single value",
		"STEGA_TEST_COMMENT":  "value",
		"STEGA_TEST_EXISTING": "keep-me",
	}
	for key, expected := range want {
		if got := os.Getenv(key); got != expected {
			t.Errorf("%s = %q, want %q", key, got, expected)
		}
	}

	if err := loadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Errorf("missing .env should be ignored, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// HTTP tests
// ---------------------------------------------------------------------------

func newTestApp(t *testing.T, cfg Config, engine *StegoEngine) *httptest.Server {
	t.Helper()
	if engine == nil {
		engine = NewStegoEngine(cfg)
	}
	srv := httptest.NewServer(withCommonHeaders(newMux(engine)))
	t.Cleanup(srv.Close)
	return srv
}

func request(t *testing.T, client *http.Client, method, url, body string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestAPIConfigMock(t *testing.T) {
	cfg := Config{MockMode: true, LLMAPIKey: "super-secret-key", LLMModel: defaultModel}
	srv := newTestApp(t, cfg, nil)
	resp, body := request(t, srv.Client(), http.MethodGet, srv.URL+"/api/config", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	if strings.Contains(string(body), "super-secret-key") {
		t.Fatal("config response leaked API key")
	}
	if resp.Header.Get("Content-Security-Policy") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("security headers missing on API response")
	}

	var got ConfigResponse
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if got.Model != mockModelName || !got.MockMode || got.Mode != "mock" {
		t.Errorf("mode fields = %+v", got)
	}
	if len(got.Formulas) != 1 || got.Formulas[0].ID != FormulaFirstLetter || got.Formulas[0].Label == "" {
		t.Errorf("formulas = %+v", got.Formulas)
	}
	if len(got.AvailableFormulas) != 1 || got.AvailableFormulas[0] != string(FormulaFirstLetter) {
		t.Errorf("available_formulas = %v", got.AvailableFormulas)
	}
	if got.DefaultFormula != string(FormulaFirstLetter) || got.SoftSecretLimit != 36 || got.MaxSecretLength != 64 || got.MaxAttempts != 3 {
		t.Errorf("limits/defaults = %+v", got)
	}
	if len(got.Scenarios) < 3 {
		t.Errorf("scenarios = %v", got.Scenarios)
	}
}

func TestAPIConfigLiveDoesNotExposeKey(t *testing.T) {
	cfg := Config{MockMode: false, LLMAPIKey: "sk-live-secret", LLMModel: "my-live-model", LLMBaseURL: "http://example.invalid/v1", LLMTimeout: time.Second}
	srv := newTestApp(t, cfg, nil)
	resp, body := request(t, srv.Client(), http.MethodGet, srv.URL+"/api/config", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if bytes.Contains(body, []byte("sk-live-secret")) || bytes.Contains(body, []byte("example.invalid")) {
		t.Fatalf("live config leaked secrets/endpoint: %s", body)
	}
	var got ConfigResponse
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.MockMode || got.Mode != "live" || got.Model != "my-live-model" {
		t.Errorf("mode fields = %+v", got)
	}
}

func TestAPIGenerateMock(t *testing.T) {
	cfg := Config{MockMode: true}
	srv := newTestApp(t, cfg, nil)
	body := `{
		"sender": "A",
		"secret": "Meet me at 8!",
		"scenario": "Two devs debugging Docker",
		"formula": "first_letter",
		"history": [
			{"sender": "A", "cover": "Maybe everyone eats tacos."},
			{"sender": "B", "cover": "Sounds good."}
		]
	}`
	resp, raw := request(t, srv.Client(), http.MethodPost, srv.URL+"/api/generate", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(string(raw), `"mismatched_indices":[]`) {
		t.Errorf("expected empty mismatched_indices array in JSON: %s", raw)
	}
	var got GenerateResponse
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.ValidationOK || got.Attempts != 1 {
		t.Errorf("validation/attempts = %v/%d, body = %s", got.ValidationOK, got.Attempts, raw)
	}
	if got.NormalizedSecret != "MEETMEAT" || got.Decoded != "MEETMEAT" {
		t.Errorf("normalized/decoded = %q/%q", got.NormalizedSecret, got.Decoded)
	}
	if len(got.Highlights) != 8 || len(got.MismatchedIndices) != 0 {
		t.Errorf("highlights = %+v, mismatched = %v", got.Highlights, got.MismatchedIndices)
	}
	if len(strings.Fields(got.Cover)) != 8 {
		t.Errorf("cover = %q", got.Cover)
	}
}

func TestAPIGenerateBadRequests(t *testing.T) {
	cfg := Config{MockMode: true}
	srv := newTestApp(t, cfg, nil)

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantSub    string
	}{
		{"empty body", "", 400, "invalid JSON body"},
		{"malformed JSON", `{"sender":`, 400, "invalid JSON body"},
		{"trailing data", `{"sender":"A","secret":"HI","scenario":"T"} {"x":1}`, 400, "invalid JSON body"},
		{"wrong sender", `{"sender":"C","secret":"HI","scenario":"Topic"}`, 400, "sender must be"},
		{"missing scenario", `{"sender":"A","secret":"HI","scenario":"  "}`, 400, "scenario is required"},
		{"empty normalized secret", `{"sender":"A","secret":"42!!!","scenario":"Topic"}`, 400, "at least one letter"},
		{"unknown formula", `{"sender":"A","secret":"HI","scenario":"Topic","formula":"every_kth_word"}`, 400, "unsupported decoding formula"},
		{"wrong field type", `{"sender":"A","secret":42,"scenario":"Topic"}`, 400, "invalid JSON body"},
		{"body too large", `{"sender":"A","secret":"` + strings.Repeat("A", maxRequestBody+100) + `","scenario":"Topic"}`, 413, "too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := request(t, srv.Client(), http.MethodPost, srv.URL+"/api/generate", tc.body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", resp.StatusCode, tc.wantStatus, raw)
			}
			var got map[string]string
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("error response is not JSON: %s", raw)
			}
			if !strings.Contains(got["error"], tc.wantSub) {
				t.Errorf("error = %q, want substring %q", got["error"], tc.wantSub)
			}
		})
	}
}

func TestAPIGenerateUpstreamFailureIs502(t *testing.T) {
	fc := &fakeCompleter{errs: []error{errors.New("upstream exploded")}}
	cfg := Config{MockMode: false, LLMModel: "test-model", LLMBaseURL: "http://example.invalid/v1", LLMTimeout: time.Second}
	srv := newTestApp(t, cfg, newLiveTestEngine(fc))
	resp, raw := request(t, srv.Client(), http.MethodPost, srv.URL+"/api/generate",
		`{"sender":"A","secret":"MEET","scenario":"Topic","formula":"first_letter"}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body = %s", resp.StatusCode, raw)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("not JSON: %s", raw)
	}
	if !strings.Contains(got["error"], "LLM request failed: upstream exploded") {
		t.Errorf("error = %q", got["error"])
	}
}

func TestAPIMethodsAndUnknownRoutes(t *testing.T) {
	cfg := Config{MockMode: true}
	srv := newTestApp(t, cfg, nil)

	resp, raw := request(t, srv.Client(), http.MethodGet, srv.URL+"/api/generate", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
		t.Errorf("GET /api/generate: status=%d Allow=%q body=%s", resp.StatusCode, resp.Header.Get("Allow"), raw)
	}
	resp, raw = request(t, srv.Client(), http.MethodPost, srv.URL+"/api/config", "{}")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET" {
		t.Errorf("POST /api/config: status=%d Allow=%q body=%s", resp.StatusCode, resp.Header.Get("Allow"), raw)
	}
	resp, raw = request(t, srv.Client(), http.MethodGet, srv.URL+"/api/unknown", "")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), `"error"`) {
		t.Errorf("GET /api/unknown: status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = request(t, srv.Client(), http.MethodPost, srv.URL+"/", "{}")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status=%d body=%s", resp.StatusCode, raw)
	}
}

func TestStaticAssetsAndHeaders(t *testing.T) {
	cfg := Config{MockMode: true}
	srv := newTestApp(t, cfg, nil)

	resp, html := request(t, srv.Client(), http.MethodGet, srv.URL+"/", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !bytes.Contains(html, []byte("StegaChat")) || !bytes.Contains(html, []byte(`id="feed"`)) {
		t.Error("index.html does not look like the StegaChat UI")
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}

	resp, css := request(t, srv.Client(), http.MethodGet, srv.URL+"/styles.css", "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") || len(css) == 0 {
		t.Errorf("GET /styles.css: status=%d type=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(css))
	}
	resp, js := request(t, srv.Client(), http.MethodGet, srv.URL+"/app.js", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "javascript") || len(js) == 0 {
		t.Errorf("GET /app.js: status=%d type=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(js))
	}
	resp, _ = request(t, srv.Client(), http.MethodGet, srv.URL+"/does-not-exist.txt", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET missing static: status = %d, want 404", resp.StatusCode)
	}
}
