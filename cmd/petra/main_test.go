package main

import "testing"

func TestLoadConfigUsesExplicitModelSelection(t *testing.T) {
	t.Setenv("PETRA_PAPERLESS_URL", "https://paperless.example.com")
	t.Setenv("PETRA_PAPERLESS_TOKEN", "secret")
	t.Setenv("PETRA_MODEL_MANAGED", "false")
	t.Setenv("PETRA_MODEL_PROFILE", "gemma-4-12b")

	config, err := LoadConfig("qwen3.5-9b")
	if err != nil {
		t.Fatal(err)
	}
	if config.ModelName != "qwen3.5-9b" {
		t.Fatalf("model selection = %q", config.ModelName)
	}
}
