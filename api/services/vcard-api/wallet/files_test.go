package wallet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dynolabs-io/api/shared/assertion"
	"github.com/dynolabs-io/api/shared/files"
)

// With WALLET_ENABLED the secret behind the passes is the file, read at every
// call, and never the older variable beside it.
func TestSecretFromFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VCARD_FILES_DIR", dir)
	const serial = "abcd2345-online"
	put := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "wallet-updates"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handlers{AuthToken: "variable", PassBuilder: func(context.Context, string, string) ([]byte, time.Time, error) {
		return []byte("pass"), time.Now(), nil
	}}
	want := func(when string, status int, secret string) {
		t.Helper()
		mux := http.NewServeMux()
		h.Mount(mux)
		r := httptest.NewRequest("GET", "/v1/passes/pass.example/"+serial, nil)
		r.Header.Set("Authorization", "ApplePass "+assertion.WalletToken(secret, serial))
		rec := httptest.NewRecorder()
		if mux.ServeHTTP(rec, r); rec.Code != status {
			t.Errorf("%s: %d, want %d", when, rec.Code, status)
		}
	}
	feature := func(enabled string) {
		t.Helper()
		t.Setenv("WALLET_ENABLED", enabled)
		var err error
		if h.Files, err = files.NewFeature("wallet updates", "WALLET_ENABLED", "wallet-updates"); err != nil {
			t.Fatal(err)
		}
	}

	feature("")
	want("today's variable", 200, "variable")
	feature("true")
	want("no file yet, the variable", 401, "variable")
	want("no file yet, an empty secret", 401, "")
	put("one\n")
	want("the file", 200, "one")
	want("the variable beside the file", 401, "variable")
	put("two")
	want("a new value", 200, "two")
	want("the value before it", 401, "one")
	feature("false")
	want("switched off", 401, "two")
}
