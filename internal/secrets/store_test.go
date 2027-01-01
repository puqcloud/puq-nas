// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretStringRedactionAndStorePersistence(t *testing.T) {
	sec := SecretString("super-secret-password")
	if fmt.Sprint(sec) != "[REDACTED]" {
		t.Fatalf("expected [REDACTED], got %q", fmt.Sprint(sec))
	}
	b, _ := json.Marshal(struct {
		Pass SecretString `json:"pass"`
	}{Pass: sec})
	if strings.Contains(string(b), "super-secret") {
		t.Fatalf("secret leaked in JSON: %s", string(b))
	}

	p := filepath.Join(t.TempDir(), "secrets.json")
	st, err := NewStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set("pbs:repo1", "tok-123"); err != nil {
		t.Fatal(err)
	}
	st2, err := NewStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := st2.Get("pbs:repo1"); !ok || got != "tok-123" {
		t.Fatalf("expected tok-123, got %q ok=%v", got, ok)
	}
}

func TestSecretsStoreVaultRejectsReadErrorsAndCorruptJSON(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "secrets.json")
	_ = os.WriteFile(plain, []byte(`{"leaked":"plaintext"}`), 0o600)

	if _, err := NewStoreWithVault(plain, func() ([]byte, error) {
		return nil, errors.New("vault locked")
	}, nil); err == nil {
		t.Fatal("expected error when readHook fails, must not fall back to plaintext")
	}

	if _, err := NewStoreWithVault(plain, func() ([]byte, error) {
		return []byte(`{"broken": `), nil
	}, nil); err == nil {
		t.Fatal("expected error when vault JSON is corrupted")
	}
}
