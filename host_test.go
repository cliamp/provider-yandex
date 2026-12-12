package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestPluginManifest(t *testing.T) {
	data, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ABI      int
		ID       string
		Provider *struct{ Features []string }
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	got, err := handle("command.check", json.RawMessage(`[]`))
	if err != nil || got != m.ID || m.ABI != 1 || m.Provider == nil {
		t.Fatalf("plugin manifest: %v %v", got, err)
	}
	if _, err := handle("provider.tracks", json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected an error without a cliamp host")
	}
}
