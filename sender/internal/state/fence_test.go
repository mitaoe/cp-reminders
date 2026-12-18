package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFenceMissingFileIsANewSessionAtGenerationZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), FenceFile)
	first, err := LoadFence(path)
	if err != nil {
		t.Fatalf("LoadFence: %v", err)
	}
	second, err := LoadFence(path)
	if err != nil {
		t.Fatalf("LoadFence: %v", err)
	}
	if first.Generation != 0 || second.Generation != 0 {
		t.Errorf("generations: got %d and %d, want 0", first.Generation, second.Generation)
	}
	if len(first.Session) != 26 || first.Session == second.Session {
		t.Errorf("sessions: got %q and %q, want two different 26-character ids", first.Session, second.Session)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("LoadFence wrote the file")
	}
}

func TestLoadFenceReadsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FenceFile)
	if err := os.WriteFile(path, []byte(`{"session":"abc","generation":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFence(path)
	if err != nil {
		t.Fatalf("LoadFence: %v", err)
	}
	if want := (Fence{Session: "abc", Generation: 7}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadFenceRejectsInvalidContent(t *testing.T) {
	for name, content := range map[string]string{
		"malformed JSON":      `{not json`,
		"empty file":          ``,
		"missing session":     `{"generation":1}`,
		"empty session":       `{"session":"","generation":1}`,
		"session too long":    `{"session":"` + strings.Repeat("a", 101) + `","generation":1}`,
		"negative generation": `{"session":"abc","generation":-1}`,
		"fractional":          `{"session":"abc","generation":1.5}`,
		"string generation":   `{"session":"abc","generation":"1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), FenceFile)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadFence(path); err == nil {
				t.Fatal("LoadFence accepted it")
			}
		})
	}
}

func TestLoadFenceAcceptsASessionOfExactlyOneHundredCharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), FenceFile)
	want := Fence{Session: strings.Repeat("a", 100), Generation: 0}
	if err := WriteFence(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFence(path)
	if err != nil || got != want {
		t.Fatalf("LoadFence: got %+v, %v", got, err)
	}
}

func TestWriteFenceRoundTripsAndLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FenceFile)
	want := Fence{Session: NewFence().Session, Generation: 42}
	if err := WriteFence(path, want); err != nil {
		t.Fatalf("WriteFence: %v", err)
	}
	got, err := LoadFence(path)
	if err != nil || got != want {
		t.Fatalf("LoadFence: got %+v, %v, want %+v", got, err, want)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("directory holds %v, want only %s", entries, FenceFile)
	}
}

func TestWriteFenceReplacesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FenceFile)
	if err := WriteFence(path, Fence{Session: "a", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFence(path, Fence{Session: "b", Generation: 0}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFence(path)
	if err != nil || got != (Fence{Session: "b", Generation: 0}) {
		t.Fatalf("LoadFence: got %+v, %v", got, err)
	}
}
