package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunDefinition(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/cli\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "main.go")
	if err := os.WriteFile(file, []byte(`package main

type Thing struct{}

func Use() {
	Thing{}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := run([]string{"definition", "--file", file, "--line", "6", "--column", "2", "--stats"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run() error = %v, stderr = %s", err, stderr.String())
	}

	var got struct {
		Result struct {
			URI   string `json:"uri"`
			Range struct {
				Start struct {
					Line int `json:"line"`
				} `json:"start"`
			} `json:"range"`
		} `json:"result"`
		Stats map[string]any `json:"stats"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON %q: %v", stdout.String(), err)
	}
	if !strings.HasSuffix(got.Result.URI, "/main.go") {
		t.Fatalf("definition URI = %q, want main.go", got.Result.URI)
	}
	if got.Result.Range.Start.Line != 2 {
		t.Fatalf("definition line = %d, want 2", got.Result.Range.Start.Line)
	}
	if len(got.Stats) == 0 {
		t.Fatal("stats empty, want query stats")
	}
}

func TestRunDocumentSymbols(t *testing.T) {
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(`package main

func Use() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := run([]string{"document-symbols", "--file", file}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run() error = %v, stderr = %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"name": "Use"`) {
		t.Fatalf("output = %s, want Use symbol", stdout.String())
	}
}

func TestRunDiagnostics(t *testing.T) {
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(`package main

func Broken( {
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := run([]string{"diagnostics", "--file", file}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run() error = %v, stderr = %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"source": "golem"`) {
		t.Fatalf("output = %s, want golem diagnostic", stdout.String())
	}
}
