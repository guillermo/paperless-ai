package llmserver

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestFailureDumpsBufferedOutput(t *testing.T) {
	output := &lockedBuffer{}
	_, _ = output.Write([]byte("stdout line\nstderr line\n"))
	server := &Server{output: output, logDir: t.TempDir()}
	err := server.Failure(errors.New("server stopped"))
	if err == nil || !strings.Contains(err.Error(), "model log:") {
		t.Fatalf("failure = %v", err)
	}
	data, readErr := os.ReadFile(server.logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(data), "stdout line") || !strings.Contains(string(data), "stderr line") {
		t.Fatalf("log = %q", data)
	}
}
