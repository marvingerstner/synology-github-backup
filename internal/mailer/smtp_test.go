package mailer

import (
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"

	"github.com/marvingerstner/synology-github-backup/internal/config"
)

func testSMTP() config.SMTP {
	return config.SMTP{
		Host: "smtp.example.com", Port: 587,
		From: "GitHub Backup <nas@example.com>", To: "me@example.com",
	}
}

// parse walks the message the way a mail client does, collecting the body
// parts by content type and the inline pictures by Content-ID.
func parse(t *testing.T, raw []byte) (parts map[string]string, inline map[string]int) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("the message is not readable at all: %v", err)
	}

	parts, inline = map[string]string{}, map[string]int{}
	var walk func(r io.Reader, contentType string)
	walk = func(r io.Reader, contentType string) {
		media, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			t.Fatalf("content type %q: %v", contentType, err)
		}
		if !strings.HasPrefix(media, "multipart/") {
			parts[media] = string(readBody(t, r, true))
			return
		}
		mr := multipart.NewReader(r, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatalf("read part of %s: %v", media, err)
			}
			if id := p.Header.Get("Content-ID"); id != "" {
				encoded := p.Header.Get("Content-Transfer-Encoding") == "base64"
				inline[strings.Trim(id, "<>")] = len(readBody(t, p, encoded))
				continue
			}
			walk(p, p.Header.Get("Content-Type"))
		}
	}
	walk(msg.Body, msg.Header.Get("Content-Type"))
	return parts, inline
}

// readBody undoes the transfer encoding, which is what a mail client does
// before showing anything. multipart.Reader hands the bytes over untouched.
func readBody(t *testing.T, r io.Reader, base64Encoded bool) []byte {
	t.Helper()
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read part: %v", err)
	}
	if !base64Encoded {
		return raw
	}
	decoded, err := base64.StdEncoding.DecodeString(
		strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r", ""), "\n", ""))
	if err != nil {
		t.Fatalf("decode part: %v", err)
	}
	return decoded
}

func TestMessageCarriesBothBodiesAndTheMark(t *testing.T) {
	raw, err := compose(testSMTP(), []string{"me@example.com"},
		"GitHub Backup: 3 Repositorys gesichert",
		"plain body text", `<html><body><img src="cid:`+LogoCID+`"></body></html>`)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}

	parts, inline := parse(t, raw)
	if got := parts["text/plain"]; !strings.Contains(got, "plain body text") {
		t.Errorf("the plain-text part is %q", got)
	}
	if got := parts["text/html"]; !strings.Contains(got, "cid:"+LogoCID) {
		t.Errorf("the HTML part is %q", got)
	}
	// Without the picture part the HTML shows a broken image in every client.
	if size := inline[LogoCID]; size < 1000 {
		t.Errorf("the mark is %d bytes, want the embedded PNG (ids present: %v)", size, inline)
	}
}

func TestSubjectSurvivesUmlauts(t *testing.T) {
	raw, err := compose(testSMTP(), []string{"me@example.com"},
		"GitHub Backup: 1 von 3 Repositorys fehlgeschlagen – Größe", "plain", "<html></html>")
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	subject, err := (&mime.WordDecoder{}).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("decode subject: %v", err)
	}
	if !strings.Contains(subject, "Größe") {
		t.Errorf("subject decoded to %q", subject)
	}
}

func TestRecipientListIsSplitOnCommasAndSemicolons(t *testing.T) {
	got := splitAddresses(" one@example.com, two@example.com ;three@example.com ;; ")
	want := []string{"one@example.com", "two@example.com", "three@example.com"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestEnvelopeUsesTheBareAddress(t *testing.T) {
	if got := addressOnly("GitHub Backup <nas@example.com>"); got != "nas@example.com" {
		t.Errorf("got %q", got)
	}
	if got := addressOnly("  nas@example.com "); got != "nas@example.com" {
		t.Errorf("got %q", got)
	}
}
