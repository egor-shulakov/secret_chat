package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	appName          = "StegaChat"
	defaultModel     = "gpt-4o-mini"
	defaultBaseURL   = "https://api.openai.com/v1"
	mockModelName    = "mock-stega-v1"
	maxRequestBody   = 64 << 10
	defaultTimeoutS  = 45
	defaultMaxTokens = 256
	defaultTemp      = 0.8
)

// staticFiles holds the frontend so the app ships as a single binary.
//
//go:embed static
var staticFiles embed.FS

// Config is the non-secret runtime configuration assembled from the
// environment (and an optional .env file).
type Config struct {
	Addr           string
	MockMode       bool
	LLMAPIKey      string
	LLMBaseURL     string
	LLMModel       string
	LLMTimeout     time.Duration
	LLMTemperature float64
	LLMMaxTokens   int
}

// ActiveModel is the model name shown in the UI and returned by /api/config.
func (c Config) ActiveModel() string {
	if c.MockMode {
		return mockModelName
	}
	return c.LLMModel
}

// loadDotEnv loads KEY=VALUE pairs from path without overriding variables that
// are already present in the process environment. A missing file is fine.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, parseDotEnvValue(value)); err != nil {
			return fmt.Errorf("set %s from %s: %w", key, path, err)
		}
	}
	return scanner.Err()
}

func parseDotEnvValue(raw string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 {
		first, last := v[0], v[len(v)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			v = v[1 : len(v)-1]
			if first == '"' {
				v = strings.ReplaceAll(v, `\n`, "\n")
				v = strings.ReplaceAll(v, `\"`, `"`)
			}
			return v
		}
	}
	// Allow trailing comments on unquoted values: KEY=value # comment.
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}

// parseMockModeFlag interprets MOCK_MODE. An empty value means "auto": mock
// mode is used when no API key is present.
func parseMockMode(raw string, hasAPIKey bool) (mock bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return !hasAPIKey, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid MOCK_MODE %q (use true, false, or leave empty for auto)", raw)
	}
}

func loadConfig() (Config, error) {
	cfg := Config{}
	cfg.LLMAPIKey = strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	cfg.LLMBaseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("LLM_BASE_URL")), "/")
	if cfg.LLMBaseURL == "" {
		cfg.LLMBaseURL = defaultBaseURL
	}
	cfg.LLMModel = strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if cfg.LLMModel == "" {
		cfg.LLMModel = defaultModel
	}

	mock, err := parseMockMode(os.Getenv("MOCK_MODE"), cfg.LLMAPIKey != "")
	if err != nil {
		return Config{}, err
	}
	cfg.MockMode = mock

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	if strings.Contains(port, ":") {
		cfg.Addr = port
	} else {
		cfg.Addr = ":" + port
	}

	timeoutS := defaultTimeoutS
	if raw := strings.TrimSpace(os.Getenv("LLM_TIMEOUT_SECONDS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 600 {
			return Config{}, fmt.Errorf("invalid LLM_TIMEOUT_SECONDS %q (use 1-600)", raw)
		}
		timeoutS = n
	}
	cfg.LLMTimeout = time.Duration(timeoutS) * time.Second

	cfg.LLMTemperature = defaultTemp
	if raw := strings.TrimSpace(os.Getenv("LLM_TEMPERATURE")); raw != "" {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 2 {
			return Config{}, fmt.Errorf("invalid LLM_TEMPERATURE %q (use 0-2)", raw)
		}
		cfg.LLMTemperature = f
	}

	cfg.LLMMaxTokens = defaultMaxTokens
	if raw := strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 32 || n > 8192 {
			return Config{}, fmt.Errorf("invalid LLM_MAX_TOKENS %q (use 32-8192)", raw)
		}
		cfg.LLMMaxTokens = n
	}

	return cfg, nil
}

// apiError is an error that maps directly to an HTTP status for API clients.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

func badRequest(format string, args ...any) error {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func methodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	formulas := availableFormulaInfo()
	ids := make([]string, 0, len(formulas))
	for _, f := range formulas {
		ids = append(ids, string(f.ID))
	}
	writeJSON(w, http.StatusOK, ConfigResponse{
		Model:             s.engine.cfg.ActiveModel(),
		MockMode:          s.engine.cfg.MockMode,
		Mode:              map[bool]string{true: "mock", false: "live"}[s.engine.cfg.MockMode],
		Formulas:          formulas,
		AvailableFormulas: ids,
		DefaultFormula:    string(FormulaFirstLetter),
		SoftSecretLimit:   softSecretLimit,
		MaxSecretLength:   maxSecretLetters,
		Scenarios:         defaultScenarios(),
		MaxAttempts:       maxGenerationAttempts,
	})
}

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	dec := json.NewDecoder(r.Body)
	var req GenerateRequest
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if err := ensureJSONEOF(dec); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	resp, err := s.engine.Generate(r.Context(), req)
	if err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			writeError(w, apiErr.Status, apiErr.Message)
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			log.Printf("generate: request canceled: %v", err)
			writeError(w, http.StatusGatewayTimeout, "generation timed out or was canceled")
			return
		}
		log.Printf("generate: %v", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return errors.New("unexpected data after JSON object")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (s *Server) handleAPINotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "API endpoint not found")
}

// Server wires HTTP handlers to the steganography engine.
type Server struct {
	engine *StegoEngine
}

func newMux(engine *StegoEngine) *http.ServeMux {
	s := &Server{engine: engine}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/generate", s.handleGenerate)
	mux.HandleFunc("/api/", s.handleAPINotFound)

	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		// The embed directive guarantees this exists; panic early if it does not.
		panic(fmt.Sprintf("static assets missing: %v", err))
	}
	fileServer := http.FileServer(http.FS(sub))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			methodNotAllowed(w, http.MethodGet, http.MethodHead)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	}))
	return mux
}

func withCommonHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func main() {
	if err := loadDotEnv(".env"); err != nil {
		log.Printf("warning: could not load .env: %v", err)
	}
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("%s: configuration error: %v", appName, err)
	}

	engine := NewStegoEngine(cfg)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           withCommonHeaders(newMux(engine)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	displayAddr := cfg.Addr
	if strings.HasPrefix(displayAddr, ":") {
		displayAddr = "localhost" + displayAddr
	}
	log.Printf("%s listening on http://%s", appName, displayAddr)
	if cfg.MockMode {
		log.Printf("mode: MOCK (%s) — deterministic covers, no API calls", mockModelName)
	} else {
		log.Printf("mode: LIVE — model %q via %s", cfg.LLMModel, cfg.LLMBaseURL)
		if cfg.LLMAPIKey == "" {
			log.Printf("LLM_API_KEY is empty; this only works with keyless endpoints such as local Ollama")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("%s: server error: %v", appName, err)
	}
}
