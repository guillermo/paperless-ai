package llmserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Model describes a supported model profile and its Make target.
type Model struct {
	Name   string
	Target string
	ID     string
	Port   int
}

var models = map[string]Model{
	"qwen3.5-9b":  {Name: "qwen3.5-9b", Target: "qwen3.5-9b", ID: "Qwen3.5-9B", Port: 8085},
	"gemma-4-12b": {Name: "gemma-4-12b", Target: "gema-4-12b", ID: "Gemma-4-12B", Port: 8085},
}

// Options configures model server startup and health checking.
type Options struct {
	ModelName string
	Workdir   string
	URL       string
	HealthURL string
	LogDir    string
	Timeout   time.Duration
	Managed   bool
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.b.Bytes()...)
}

// Server owns one managed model process at a time.
type Server struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	output   *lockedBuffer
	done     chan struct{}
	exitErr  error
	health   string
	logDir   string
	logPath  string
	logError error
	model    Model
}

// New creates an idle model server instance.
func New() *Server { return &Server{} }

// Models returns all supported profiles sorted by name.
func (s *Server) Models() []Model {
	result := make([]Model, 0, len(models))
	for _, model := range models {
		result = append(result, model)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// Start starts a configured model server with a background context.
func (s *Server) Start(opts Options) (Model, error) {
	return s.StartContext(context.Background(), opts)
}

// StartContext starts a configured model server and waits for readiness.
func (s *Server) StartContext(ctx context.Context, opts Options) (Model, error) {
	model, ok := models[opts.ModelName]
	if !ok {
		return Model{}, fmt.Errorf("unknown model %q; available: %s", opts.ModelName, s.modelNames())
	}
	if opts.HealthURL == "" {
		opts.HealthURL = strings.TrimRight(opts.URL, "/") + "/health"
	}
	if opts.LogDir == "" {
		opts.LogDir = "."
	}
	s.mu.Lock()
	s.model = model
	s.health = opts.HealthURL
	s.logDir = opts.LogDir
	s.mu.Unlock()
	if !opts.Managed {
		return model, s.TestContext(ctx)
	}
	if err := validateMakeTarget(opts.Workdir, model.Target); err != nil {
		return Model{}, err
	}
	output := &lockedBuffer{}
	cmd := exec.CommandContext(ctx, "make", model.Target)
	cmd.Dir = filepath.Clean(opts.Workdir)
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return Model{}, fmt.Errorf("start model target: %w", err)
	}
	s.mu.Lock()
	s.cmd = cmd
	s.output = output
	s.done = make(chan struct{})
	done := s.done
	s.mu.Unlock()
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		s.exitErr = err
		s.mu.Unlock()
		close(done)
	}()
	deadline := time.Now().Add(2 * opts.Timeout)
	for time.Now().Before(deadline) {
		if err := s.processError(); err != nil {
			return Model{}, s.Failure(err)
		}
		if err := s.TestContext(ctx); err == nil {
			return model, nil
		}
		select {
		case <-ctx.Done():
			return Model{}, s.Failure(ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return Model{}, s.Failure(fmt.Errorf("model did not become healthy at %s", opts.HealthURL))
}

// Test checks server health with a background context.
func (s *Server) Test() error {
	return s.TestContext(context.Background())
}

// TestContext checks whether the configured health endpoint is ready.
func (s *Server) TestContext(ctx context.Context) error {
	s.mu.Lock()
	health := s.health
	s.mu.Unlock()
	if health == "" {
		return errors.New("model health URL is not configured")
	}
	requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, health, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 500 {
		return fmt.Errorf("model health returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// Stop gracefully terminates the managed model process.
func (s *Server) Stop() {
	s.mu.Lock()
	cmd, done := s.cmd, s.done
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil || done == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

// Failure dumps buffered process output and annotates the supplied error.
func (s *Server) Failure(reason error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.output == nil {
		return reason
	}
	if s.logPath != "" {
		return fmt.Errorf("%w; model log: %s", reason, s.logPath)
	}
	if s.logError != nil {
		return fmt.Errorf("%w; failed to write model log: %v", reason, s.logError)
	}
	path, err := filepath.Abs(filepath.Join(s.logDir, "petra-model-"+time.Now().Format("20060102-150405.000")+".log"))
	if err == nil {
		data := append([]byte("failure: "+oneLine(reason.Error())+"\n\n"), s.output.Bytes()...)
		err = os.WriteFile(path, data, 0600)
	}
	if err != nil {
		s.logError = err
		return fmt.Errorf("%w; failed to write model log: %v", reason, err)
	}
	s.logPath = path
	return fmt.Errorf("%w; model log: %s", reason, path)
}

func (s *Server) processError() error {
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.exitErr == nil {
			return errors.New("model server exited")
		}
		return fmt.Errorf("model server exited: %w", s.exitErr)
	default:
		return nil
	}
}

func (s *Server) modelNames() string {
	all := s.Models()
	names := make([]string, len(all))
	for i, model := range all {
		names[i] = model.Name
	}
	return strings.Join(names, ", ")
}

func validateMakeTarget(workdir, target string) error {
	if _, err := os.Stat(filepath.Join(workdir, "Makefile")); err != nil {
		return fmt.Errorf("model Makefile not found in %s: %w", workdir, err)
	}
	check := exec.Command("make", "--no-print-directory", "-n", target)
	check.Dir = filepath.Clean(workdir)
	output, err := check.CombinedOutput()
	if err != nil {
		return fmt.Errorf("model target %q is not available in %s: %w (%s)", target, workdir, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func oneLine(value string) string { return strings.Join(strings.Fields(value), " ") }
