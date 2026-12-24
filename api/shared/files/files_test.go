package files

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dynolabs-io/api/shared/assertion"
)

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadCutsOneLineBreak(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string]string{
		"plain":       "plain",
		"unix\n":      "unix",
		"windows\r\n": "windows",
		"two\n\n":     "two\n",
		" spaces  \n": " spaces  ",
		"p@ss/w\r":    "p@ss/w\r",
	} {
		put(t, dir, "v", content)
		if got, err := Read(dir, "v"); err != nil || got != want {
			t.Errorf("%q: %q, %v", content, got, err)
		}
	}
	for _, empty := range []string{"", "\n", "\r\n"} {
		put(t, dir, "v", empty)
		if _, err := Read(dir, "v"); !errors.Is(err, ErrMissing) {
			t.Errorf("%q: %v", empty, err)
		}
	}
	_, err := Read(dir, "absent")
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), filepath.Join(dir, "absent")) {
		t.Errorf("no file: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, "folder"); err == nil || errors.Is(err, ErrMissing) {
		t.Errorf("what cannot be read is not the same as missing: %v", err)
	}
}

const old = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestSigningValue(t *testing.T) {
	const raw = "0123456789abcdef0123456789abcdef-raw" // hex up to the end
	for _, c := range []struct {
		name, file, hex string
		noFolder        bool
		strict          string
		want            string // the bytes, "" for none
		fails           string // part of the error
	}{
		{name: "today's variable", noFolder: true, hex: old, want: "\x00\x11\x22"},
		{name: "nothing at all", noFolder: true},
		{name: "variable is not hex", noFolder: true, hex: "zz", fails: "VCARD_HMAC_SECRET must be hex"},
		{name: "the file is raw and goes first", file: raw + "\n", hex: old, want: raw},
		{name: "strict with the file", file: raw, strict: "1", want: raw},
		{name: "hex digits in the file are not decoded", file: old, want: old},
		{name: "no file yet", hex: old, want: "\x00\x11\x22"},
		{name: "strict, no file", hex: old, strict: "1", fails: "signing-value is missing or empty"},
		{name: "strict, no folder", noFolder: true, hex: old, strict: "1", fails: "VCARD_FILES_DIR is not set"},
		{name: "too short", file: "short-and-secret", hex: old, fails: "signing-value has fewer than 32 bytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.file != "" {
				put(t, dir, "signing-value", c.file)
			}
			if c.noFolder {
				dir = ""
			}
			t.Setenv("VCARD_FILES_DIR", dir)
			t.Setenv("VCARD_STRICT", c.strict)
			t.Setenv("VCARD_HMAC_SECRET", c.hex)
			got, err := SigningValue()
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) || strings.Contains(err.Error(), "short-and-secret") {
					t.Errorf("error %v, want one with %q", err, c.fails)
				}
				return
			}
			if err != nil || !strings.HasPrefix(string(got), c.want) || (c.want == "") != (got == nil) {
				t.Errorf("%q, %v", got, err)
			}
		})
	}
}

// Both services take the value from here. This is what they make of it.
func TestSameFileSameKeys(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "signing-value", strings.Repeat("\xff\x00\n", 11)+"\n") // no text at all
	t.Setenv("VCARD_FILES_DIR", dir)
	a, err := SigningValue()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := SigningValue()
	if len(a) != 33 || !bytes.Equal(assertion.DeriveKey(a), assertion.DeriveKey(b)) {
		t.Errorf("%d bytes", len(a))
	}
}

func TestFeature(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)
	said := func(want string) {
		t.Helper()
		if got := log.String(); want == "" && got != "" || !strings.Contains(got, want) || strings.Count(got, "\n") > 1 {
			t.Errorf("log %q, want one line with %q", got, want)
		}
		log.Reset()
	}

	dir := t.TempDir()
	t.Setenv("VCARD_FILES_DIR", dir)
	if f, err := NewFeature("LinkedIn", "LINKEDIN_ENABLED", "a", "b"); f != nil || err != nil {
		t.Fatalf("no variable: %v %v", f, err)
	}
	said("")
	t.Setenv("LINKEDIN_ENABLED", "perhaps")
	if _, err := NewFeature("LinkedIn", "LINKEDIN_ENABLED", "a", "b"); err == nil {
		t.Fatal("neither true nor false was accepted")
	}

	put(t, dir, "a", "one\n")
	t.Setenv("LINKEDIN_ENABLED", "true")
	f, err := NewFeature("LinkedIn", "LINKEDIN_ENABLED", "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	said("LinkedIn is off: file " + filepath.Join(dir, "b") + " is missing or empty")
	put(t, dir, "b", "")
	if v := f.Values(); v != nil {
		t.Errorf("on with an empty file: %q", v)
	}
	said("")
	for _, second := range []string{"two", "changed"} {
		put(t, dir, "b", second)
		if v := f.Values(); !slices.Equal(v, []string{"one", second}) {
			t.Errorf("%q", v)
		}
	}
	said("LinkedIn is on")
	if err := os.Remove(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if v := f.Values(); v != nil {
		t.Errorf("on without its file: %q", v)
	}
	said("LinkedIn is off")

	put(t, dir, "a", "one")
	t.Setenv("LINKEDIN_ENABLED", "false")
	f, err = NewFeature("LinkedIn", "LINKEDIN_ENABLED", "a", "b")
	if err != nil || f.Values() != nil {
		t.Errorf("on although switched off: %v", err)
	}
	said("LINKEDIN_ENABLED is false")

	t.Setenv("LINKEDIN_ENABLED", "true")
	t.Setenv("VCARD_FILES_DIR", "")
	f, err = NewFeature("LinkedIn", "LINKEDIN_ENABLED", "a", "b")
	if err != nil || f.Values() != nil {
		t.Errorf("on without a folder: %v", err)
	}
	said("VCARD_FILES_DIR is not set")
}

func TestStrict(t *testing.T) {
	for v, want := range map[string]bool{"": false, "0": false, "false": false, "1": true, "true": true, "yes": true} {
		t.Setenv("VCARD_STRICT", v)
		if Strict() != want {
			t.Errorf("VCARD_STRICT=%q: %v", v, !want)
		}
	}
}
