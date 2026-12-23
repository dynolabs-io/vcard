// Package selftest uses a running vCard the way people do: it makes a card,
// gives it a picture, opens its public page and deletes it again. It is the
// subcommand "self-test" of vcard-api and runs inside the cluster.
package selftest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// All of it together ends well before a function test is stopped after 300
// seconds: a pod that is killed reports nothing and cleans up nothing.
const (
	readyTimeout = 90 * time.Second
	stepsTimeout = 130 * time.Second // two waits of a minute, see call
	cleanTimeout = 20 * time.Second
)

// Main runs the test and prints one line that starts with the pass or the fail
// line. It returns the exit code.
func Main(args []string, out io.Writer) int {
	f := flag.NewFlagSet("self-test", flag.ContinueOnError)
	f.SetOutput(io.Discard) // the error is in our one line
	var t tester
	f.StringVar(&t.api, "api", "", "address of vcard-api")
	f.StringVar(&t.photos, "photos", "", "address of photo-cdn")
	f.StringVar(&t.web, "web", "", "address of web-profile")
	pass := f.String("pass-line", "self-test pass", "start of the line printed when all is well")
	fail := f.String("fail-line", "self-test fail", "start of the line printed otherwise")

	err := f.Parse(args)
	if err == nil && (t.api == "" || t.photos == "" || t.web == "" || f.NArg() > 0) {
		err = errors.New("--api, --photos and --web are needed, and nothing else beside the two lines")
	}
	if err == nil {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		t.readyTimeout, t.pause = readyTimeout, 2*time.Second
		err = t.run(ctx)
	}
	if err != nil {
		printLine(out, *fail, err.Error())
		return 1
	}
	printLine(out, *pass, "made a card, read its picture back, found its name on the public page and deleted it")
	return 0
}

// printLine keeps the whole message on one line, also an error of several.
func printLine(out io.Writer, start, message string) {
	fmt.Fprintln(out, strings.TrimRight(start, " ")+" "+strings.Join(strings.Fields(message), " "))
}

type tester struct {
	api, photos, web string

	readyTimeout, pause time.Duration

	device string // proves that the card is ours
}

func (t *tester) run(ctx context.Context) (err error) {
	t.api, t.photos, t.web = strings.TrimRight(t.api, "/"), strings.TrimRight(t.photos, "/"), strings.TrimRight(t.web, "/")
	if err := t.awaitReady(ctx); err != nil {
		return err
	}
	t.device = "self-test-" + random()
	name := "Self-test " + random()
	defer func() {
		// Also when the test was told to stop, and also when the answer that
		// named our card got lost.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanTimeout)
		defer cancel()
		if left := t.cleanUp(ctx); left != nil {
			err = errors.Join(err, fmt.Errorf("clean up: %w", left))
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, stepsTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"name": name, "deviceId": t.device})
	made, err := t.call(ctx, http.MethodPost, t.api+"/v1/cards", body, http.StatusCreated)
	if err != nil {
		return fmt.Errorf("make a card: %w", err)
	}
	var card struct{ ID, Slug string }
	if err := json.Unmarshal(made, &card); err != nil || card.ID == "" || card.Slug == "" {
		return errors.New("make a card: the answer has no id or slug")
	}

	picture := smallPicture()
	if _, err := t.call(ctx, http.MethodPost, t.photos+"/p/"+card.Slug, picture, http.StatusCreated); err != nil {
		return fmt.Errorf("store a picture: %w", err)
	}
	got, err := t.call(ctx, http.MethodGet, t.photos+"/p/"+card.Slug, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("read the picture: %w", err)
	}
	if !bytes.Equal(got, picture) {
		return fmt.Errorf("read the picture: %d bytes came back that are not the %d stored", len(got), len(picture))
	}

	page, err := t.call(ctx, http.MethodGet, t.web+"/c/"+card.Slug, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("open the public page: %w", err)
	}
	if !bytes.Contains(page, []byte(name)) {
		return errors.New("open the public page: the name of the card is not on it")
	}

	if _, err := t.call(ctx, http.MethodDelete, t.api+"/v1/cards/"+card.ID, nil, http.StatusNoContent); err != nil {
		return fmt.Errorf("delete the card: %w", err)
	}
	if _, err := t.call(ctx, http.MethodGet, t.api+"/v1/c/"+card.Slug, nil, http.StatusNotFound); err != nil {
		return fmt.Errorf("look for the deleted card: %w", err)
	}
	return nil
}

// awaitReady gives services that were installed a moment ago time to start.
func (t *tester) awaitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, t.readyTimeout)
	defer cancel()
	for _, base := range []string{t.api, t.photos, t.web} {
		for {
			err := t.ready(ctx, base)
			if err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("not ready: %w", err)
			case <-time.After(t.pause):
			}
		}
	}
	return nil
}

func (t *tester) ready(ctx context.Context, base string) error {
	// Not the caller's context: when time is up, the error should say what the
	// service answered last and not that time is up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := t.call(ctx, http.MethodGet, base+"/readyz", nil, http.StatusOK)
	return err
}

// cleanUp deletes every card of our device. Its pictures go with it: vcard-api
// has them removed.
func (t *tester) cleanUp(ctx context.Context) error {
	list, err := t.call(ctx, http.MethodGet, t.api+"/v1/cards", nil, http.StatusOK)
	if err != nil {
		return err
	}
	var cards []struct{ ID string }
	if err := json.Unmarshal(list, &cards); err != nil {
		return errors.New("the list of cards cannot be read")
	}
	for _, c := range cards {
		if _, delErr := t.call(ctx, http.MethodDelete, t.api+"/v1/cards/"+c.ID, nil, http.StatusNoContent); delErr != nil {
			err = errors.Join(err, delErr)
		}
	}
	return err
}

// call makes one request. Any status but want is an error. Strangers may have
// used up this minute's writes: then it waits once, as long as the answer says.
func (t *tester) call(ctx context.Context, method, address string, body []byte, want int) ([]byte, error) {
	answer, wait, err := t.once(ctx, method, address, body, want)
	if wait == 0 {
		return answer, err
	}
	select {
	case <-ctx.Done():
		return nil, err
	case <-time.After(wait):
	}
	answer, _, err = t.once(ctx, method, address, body, want)
	return answer, err
}

func (t *tester) once(ctx context.Context, method, address string, body []byte, want int) (answer []byte, wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-Device-Id", t.device)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err // names the method and the address
	}
	defer res.Body.Close()
	answer, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("%s %s: %w", method, address, err)
	}
	if res.StatusCode == http.StatusTooManyRequests {
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		wait = time.Duration(seconds) * time.Second
	}
	if res.StatusCode != want {
		return nil, wait, fmt.Errorf("%s %s: HTTP %d instead of %d: %.200q", method, address, res.StatusCode, want, answer)
	}
	return answer, 0, nil
}

// smallPicture is a real PNG of one pixel in a random colour.
func smallPicture() []byte {
	var c [3]byte
	_, _ = rand.Read(c[:])
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{c[0], c[1], c[2], 255})
	var out bytes.Buffer
	_ = png.Encode(&out, img) // a buffer does not fail
	return out.Bytes()
}

func random() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
