// Package mailer sends the backup report over SMTP.
package mailer

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"github.com/marvingerstner/synology-github-backup/internal/config"
)

// dialTimeout bounds the connection attempt so a wrong host or a blocked port
// fails in seconds rather than hanging the run.
const dialTimeout = 30 * time.Second

// Send delivers a message using the SMTP settings in cfg.
func Send(cfg config.SMTP, subject, plain, html string) error {
	if cfg.Host == "" {
		return errors.New("no SMTP server configured")
	}
	if cfg.From == "" || cfg.To == "" {
		return errors.New("sender and recipient address are required")
	}

	client, err := connect(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	if ok, mechanisms := client.Extension("AUTH"); ok || cfg.Username != "" {
		if auth := pickAuth(mechanisms, cfg.Username, cfg.Password, cfg.Host); auth != nil {
			if err := client.Auth(auth); err != nil {
				return fmt.Errorf("SMTP login failed: %w", err)
			}
		}
	}

	if err := client.Mail(addressOnly(cfg.From)); err != nil {
		return fmt.Errorf("server rejected the sender %q: %w", cfg.From, err)
	}
	recipients := splitAddresses(cfg.To)
	if len(recipients) == 0 {
		return errors.New("no valid recipient address")
	}
	for _, to := range recipients {
		if err := client.Rcpt(addressOnly(to)); err != nil {
			return fmt.Errorf("server rejected the recipient %q: %w", to, err)
		}
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("server refused the message body: %w", err)
	}
	body, err := compose(cfg, recipients, subject, plain, html)
	if err != nil {
		return err
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("send message: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("server rejected the message: %w", err)
	}
	return client.Quit()
}

func connect(cfg config.SMTP) (*smtp.Client, error) {
	addr := net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
	dialer := &net.Dialer{Timeout: dialTimeout}
	tlsCfg := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}

	if cfg.TLS == config.TLSImplicit {
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return nil, fmt.Errorf("TLS connection to %s failed: %w", addr, err)
		}
		client, err := smtp.NewClient(conn, cfg.Host)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("SMTP handshake with %s failed: %w", addr, err)
		}
		return client, nil
	}

	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", addr, err)
	}
	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SMTP handshake with %s failed: %w", addr, err)
	}

	if cfg.TLS == config.TLSStartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			client.Close()
			return nil, fmt.Errorf("%s does not offer STARTTLS - switch the encryption setting to SSL/TLS or none", addr)
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			client.Close()
			return nil, fmt.Errorf("STARTTLS failed: %w", err)
		}
	}
	return client, nil
}

// compose builds a multipart/alternative message so plain-text and HTML
// readers both get something sensible.
func compose(cfg config.SMTP, recipients []string, subject, plain, html string) ([]byte, error) {
	var buf strings.Builder
	mp := multipart.NewWriter(&buf)

	header := textproto.MIMEHeader{}
	header.Set("From", cfg.From)
	header.Set("To", strings.Join(recipients, ", "))
	header.Set("Subject", mime.QEncoding.Encode("utf-8", subject))
	header.Set("Date", time.Now().Format(time.RFC1123Z))
	header.Set("MIME-Version", "1.0")
	header.Set("Content-Type", "multipart/alternative; boundary="+mp.Boundary())
	header.Set("X-Mailer", "GitHub Backup for Synology")

	var out strings.Builder
	for _, k := range []string{"From", "To", "Subject", "Date", "MIME-Version", "Content-Type", "X-Mailer"} {
		fmt.Fprintf(&out, "%s: %s\r\n", k, header.Get(k))
	}
	out.WriteString("\r\n")

	if err := writePart(mp, "text/plain; charset=utf-8", plain); err != nil {
		return nil, err
	}
	if err := writePart(mp, "text/html; charset=utf-8", html); err != nil {
		return nil, err
	}
	if err := mp.Close(); err != nil {
		return nil, fmt.Errorf("finalise message: %w", err)
	}

	out.WriteString(buf.String())
	return []byte(out.String()), nil
}

func writePart(mp *multipart.Writer, contentType, body string) error {
	h := textproto.MIMEHeader{}
	h.Set("Content-Type", contentType)
	h.Set("Content-Transfer-Encoding", "base64")
	w, err := mp.CreatePart(h)
	if err != nil {
		return fmt.Errorf("build message part: %w", err)
	}
	if _, err := w.Write([]byte(base64Lines(body))); err != nil {
		return fmt.Errorf("write message part: %w", err)
	}
	return nil
}

// addressOnly extracts the bare address from a "Name <a@b>" form, which is what
// the SMTP envelope requires.
func addressOnly(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j >= 0 {
			return strings.TrimSpace(s[i+1 : i+j])
		}
	}
	return s
}

// splitAddresses accepts a comma- or semicolon-separated recipient list.
func splitAddresses(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
