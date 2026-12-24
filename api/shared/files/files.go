// Package files reads settings that are mounted as files, one value per file.
//
// Each variable below switches one thing from the older environment variables
// to files. Without any of them a service behaves as it did before.
//
//   - VCARD_FILES_DIR: the folder of the signing value and of the credentials
//     of the optional features.
//   - VCARD_STRICT=1: what a service needs has to be there as a file, or it
//     does not start.
//   - WALLET_ENABLED, LINKEDIN_ENABLED: see Feature.
//
// Errors and log lines name the file, never what it holds.
package files

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	dirVariable = "VCARD_FILES_DIR"

	// minSigning is the size of the HMAC-SHA-256 output; a shorter key would be
	// the weakest part of the signature.
	minSigning = 32
)

// ErrMissing is a file that does not exist or is empty.
var ErrMissing = errors.New("missing or empty")

// Strict reports whether a service must refuse to start without its files. It
// must when VCARD_STRICT is anything but empty or a false of strconv.ParseBool.
func Strict() bool {
	v := os.Getenv("VCARD_STRICT")
	on, err := strconv.ParseBool(v)
	return v != "" && (on || err != nil)
}

// Read returns what a file holds, without one trailing line break.
func Read(dir, name string) (string, error) {
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err // names the path
	}
	v := string(b)
	if cut, ok := strings.CutSuffix(v, "\n"); ok {
		v = strings.TrimSuffix(cut, "\r")
	}
	if v == "" {
		return "", fmt.Errorf("file %s is %w", path, ErrMissing)
	}
	return v, nil
}

// SigningValue returns the secret behind sessions and signed statements, nil
// when there is none. vcard-api and linkedin-oauth both take it from here, so
// the same file gives them the same keys.
//
// The file signing-value is used byte for byte. The older VCARD_HMAC_SECRET is
// hex. It is read once, at the start: a new value ends every session, and that
// should not happen in one of two services an hour before the other.
func SigningValue() ([]byte, error) {
	dir := os.Getenv(dirVariable)
	if dir == "" && Strict() {
		return nil, errors.New(dirVariable + " is not set, and signing-value is needed from there")
	}
	if dir != "" {
		v, err := Read(dir, "signing-value")
		if err == nil && len(v) < minSigning {
			err = fmt.Errorf("file %s has fewer than %d bytes", filepath.Join(dir, "signing-value"), minSigning)
		}
		if err == nil {
			return []byte(v), nil
		}
		if Strict() || !errors.Is(err, ErrMissing) {
			return nil, err
		}
		slog.Warn("no signing value from a file, looking for VCARD_HMAC_SECRET", "err", err)
	}
	secret, err := hex.DecodeString(os.Getenv("VCARD_HMAC_SECRET"))
	if err != nil {
		return nil, fmt.Errorf("VCARD_HMAC_SECRET must be hex: %w", err)
	}
	if len(secret) == 0 {
		return nil, nil
	}
	return secret, nil
}

// Feature is an optional part of a service that an operator switches on and
// that needs files of VCARD_FILES_DIR. They are read at every use, so a
// changed file counts from the next request on. While one is missing the
// feature is off and the rest of the service works.
type Feature struct {
	name  string
	off   string // why it is off whatever the files say
	files []string

	mu   sync.Mutex
	said string // the state last written to the log
}

// NewFeature reads the variable that switches a feature on or off. It returns
// nil when that is not set: the service then goes by its older variables.
func NewFeature(name, variable string, files ...string) (*Feature, error) {
	v := os.Getenv(variable)
	if v == "" {
		return nil, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return nil, fmt.Errorf("%s must be true or false", variable)
	}
	f := &Feature{name: name, files: files}
	if !on {
		f.off = variable + " is false"
	}
	f.Values() // tells the log how things stand at the start
	return f, nil
}

// Values returns what the files hold, in the order NewFeature got them, or nil
// while the feature is off.
func (f *Feature) Values() []string {
	values, why := f.read()
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.name + " is on"
	if why != "" {
		state = f.name + " is off: " + why
	}
	if state != f.said {
		f.said = state
		slog.Info(state)
	}
	return values
}

func (f *Feature) read() (values []string, why string) {
	if f.off != "" {
		return nil, f.off
	}
	dir := os.Getenv(dirVariable)
	if dir == "" {
		return nil, dirVariable + " is not set"
	}
	for _, name := range f.files {
		v, err := Read(dir, name)
		if err != nil {
			return nil, err.Error()
		}
		values = append(values, v)
	}
	return values, ""
}
