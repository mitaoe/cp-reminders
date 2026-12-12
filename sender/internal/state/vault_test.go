package state

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func newTestVault(t *testing.T) *Vault {
	t.Helper()
	identity, _, err := GenerateIdentity()
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	v, err := NewVault(identity)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	return v
}

func classicIdentity(t *testing.T) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("GenerateX25519Identity: %v", err)
	}
	return id.String()
}

func sealedHeaderLine(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(data), "\n", 3)
	if len(lines) < 3 || lines[0] != "age-encryption.org/v1" {
		t.Fatalf("not an age file: %.40q", data)
	}
	return lines[1]
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateIdentity(t *testing.T) {
	identity, recipient, err := GenerateIdentity()
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	if !strings.HasPrefix(identity, "AGE-SECRET-KEY-PQ-1") {
		t.Errorf("identity prefix: got %.20q", identity)
	}
	if !strings.HasPrefix(recipient, "age1pq1") {
		t.Errorf("recipient prefix: got %.10q", recipient)
	}
	v, err := NewVault(identity)
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	if v.Recipient() != recipient {
		t.Errorf("Recipient: got %q, want %q", v.Recipient(), recipient)
	}
}

func TestSealWritesAPostQuantumHeader(t *testing.T) {
	v := newTestVault(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "p")
	sealed := filepath.Join(dir, "s.age")
	writeFile(t, plain, "data")
	if err := v.Seal(sealed, plain); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if line := sealedHeaderLine(t, sealed); !strings.HasPrefix(line, "-> mlkem768x25519 ") {
		t.Errorf("recipient line: got %.30q", line)
	}
}

func TestNewVaultAcceptsAClassicIdentity(t *testing.T) {
	v, err := NewVault(classicIdentity(t))
	if err != nil {
		t.Fatalf("NewVault: %v", err)
	}
	if !strings.HasPrefix(v.Recipient(), "age1") || strings.HasPrefix(v.Recipient(), "age1pq1") {
		t.Errorf("Recipient: got %.10q", v.Recipient())
	}
	dir := t.TempDir()
	plain := filepath.Join(dir, "p")
	sealed := filepath.Join(dir, "s.age")
	restored := filepath.Join(dir, "r")
	writeFile(t, plain, "classic data")
	if err := v.Seal(sealed, plain); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if line := sealedHeaderLine(t, sealed); !strings.HasPrefix(line, "-> X25519 ") {
		t.Errorf("recipient line: got %.30q", line)
	}
	if err := v.Unseal(restored, sealed); err != nil {
		t.Fatalf("Unseal: %v", err)
	}
	got, err := os.ReadFile(restored)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "classic data" {
		t.Errorf("round trip: got %q", got)
	}
}

func TestNewVaultRejectsInvalidIdentityWithoutEchoingIt(t *testing.T) {
	identity, recipient, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]string{
		"empty":                "",
		"fake post-quantum":    "AGE-SECRET-KEY-PQ-1NOTAREALKEYBUTSECRETLOOKING",
		"fake classic":         "AGE-SECRET-KEY-1NOTAREALKEYBUTSECRETLOOKING",
		"lowercase":            strings.ToLower(identity),
		"recipient":            recipient,
		"trailing text":        identity + " extra",
		"two lines":            identity + "\n" + other,
		"classic as lowercase": strings.ToLower(classicIdentity(t)),
	}
	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			v, err := NewVault(input)
			if err == nil {
				t.Fatalf("NewVault accepted %q", name)
			}
			if v != nil {
				t.Error("NewVault returned a vault with an error")
			}
			if !errors.Is(err, errInvalidIdentity) {
				t.Fatalf("got %v, want errInvalidIdentity", err)
			}
			text := err.Error()
			for _, leak := range []string{"NOTAREAL", "s[", "X25519"} {
				if strings.Contains(text, leak) {
					t.Errorf("error %q contains %q", text, leak)
				}
			}
			if len(input) > 24 && strings.Contains(text, input[:24]) {
				t.Errorf("error %q contains the start of the input", text)
			}
		})
	}
}

func TestNewVaultTrimsWhitespace(t *testing.T) {
	identity, _, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewVault("  " + identity + "\r\n"); err != nil {
		t.Errorf("NewVault with surrounding whitespace: %v", err)
	}
	if _, err := NewVault("\t" + classicIdentity(t) + "\n"); err != nil {
		t.Errorf("NewVault with a classic identity and surrounding whitespace: %v", err)
	}
}

func TestSealUnsealRoundTrip(t *testing.T) {
	v := newTestVault(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "session.db")
	sealed := filepath.Join(dir, "session.db.age")
	restored := filepath.Join(dir, "restored.db")
	want := bytes.Repeat([]byte("sqlite page\x00\x01"), 10000)
	if err := os.WriteFile(plain, want, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := v.Seal(sealed, plain); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	ciphertext, err := os.ReadFile(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte("sqlite page")) {
		t.Fatal("sealed file contains plaintext")
	}
	if err := v.Unseal(restored, sealed); err != nil {
		t.Fatalf("Unseal: %v", err)
	}
	got, err := os.ReadFile(restored)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip mismatch: got %d bytes, want %d", len(got), len(want))
	}
}

func TestSealReplacesExistingFileAndLeavesNoTemp(t *testing.T) {
	v := newTestVault(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "p")
	sealed := filepath.Join(dir, "s.age")
	writeFile(t, sealed, "old")
	writeFile(t, plain, "new")
	if err := v.Seal(sealed, plain); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("unexpected files after Seal: %v", names)
	}
}

func TestUnsealWithWrongIdentityFails(t *testing.T) {
	a, b := newTestVault(t), newTestVault(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "p")
	sealed := filepath.Join(dir, "s.age")
	writeFile(t, plain, "data")
	if err := a.Seal(sealed, plain); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := b.Unseal(out, sealed); err == nil {
		t.Fatal("Unseal with wrong identity succeeded")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("partial output left behind: %v", err)
	}
}
