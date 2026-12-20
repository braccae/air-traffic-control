package alertnotify

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// SMTP transport modes accepted by MailConfig.TLS.
const (
	mailTLSStartTLS = "starttls"
	mailTLSImplicit = "implicit"
	mailTLSNone     = "none"
)

const (
	defaultSMTPPort    = 587
	defaultSMTPTimeout = 10 * time.Second
)

// Mailer delivers one alert batch. MailConfig implements it; tests fake it.
type Mailer interface {
	Send(ctx context.Context, subject, body string) error
}

// MailConfig is one SMTP mailbox: where to connect, who the mail is from and
// to, and how to authenticate and encrypt it. The zero value is not usable;
// MailConfigFromEnv builds a validated one.
type MailConfig struct {
	Host     string
	Port     int
	From     string
	To       []string
	Username string
	// Password is sent only to the SMTP server. It is never logged and never
	// part of an error.
	Password string
	// TLS is "starttls" (default), "implicit" or "none".
	TLS string
	// Timeout bounds one send when the context has no earlier deadline.
	Timeout time.Duration
	// TLSConfig overrides the TLS configuration for tests and private CAs.
	// Nil means the default config that verifies the certificate against
	// Host.
	TLSConfig *tls.Config
}

var _ Mailer = MailConfig{}

// MailConfigFromEnv reads the ATC_ALERT_SMTP_* variables through lookup. It
// reports false (email disabled) when ATC_ALERT_SMTP_HOST is unset, and an
// error when a set value is invalid. Errors name the variable and value, but
// never the password.
func MailConfigFromEnv(lookup func(string) string) (MailConfig, bool, error) {
	if lookup == nil {
		lookup = func(string) string { return "" }
	}
	host := strings.TrimSpace(lookup("ATC_ALERT_SMTP_HOST"))
	if host == "" {
		return MailConfig{}, false, nil
	}

	cfg := MailConfig{
		Host:     host,
		Port:     defaultSMTPPort,
		From:     strings.TrimSpace(lookup("ATC_ALERT_SMTP_FROM")),
		Username: strings.TrimSpace(lookup("ATC_ALERT_SMTP_USERNAME")),
		Password: lookup("ATC_ALERT_SMTP_PASSWORD"),
		TLS:      strings.ToLower(strings.TrimSpace(lookup("ATC_ALERT_SMTP_TLS"))),
		Timeout:  defaultSMTPTimeout,
	}
	for _, raw := range strings.Split(lookup("ATC_ALERT_SMTP_TO"), ",") {
		if address := strings.TrimSpace(raw); address != "" {
			cfg.To = append(cfg.To, address)
		}
	}

	if raw := strings.TrimSpace(lookup("ATC_ALERT_SMTP_PORT")); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return MailConfig{}, false, fmt.Errorf("ATC_ALERT_SMTP_PORT=%q is not a valid port", raw)
		}
		cfg.Port = port
	}
	if raw := strings.TrimSpace(lookup("ATC_ALERT_SMTP_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return MailConfig{}, false, fmt.Errorf("ATC_ALERT_SMTP_TIMEOUT=%q is not a positive duration", raw)
		}
		cfg.Timeout = timeout
	}
	switch cfg.TLS {
	case "":
		cfg.TLS = mailTLSStartTLS
	case mailTLSStartTLS, mailTLSImplicit, mailTLSNone:
	default:
		return MailConfig{}, false, fmt.Errorf("ATC_ALERT_SMTP_TLS=%q must be starttls, implicit or none", cfg.TLS)
	}
	if err := cfg.Validate(); err != nil {
		return MailConfig{}, false, err
	}
	return cfg, true, nil
}

// Validate reports whether the config can send: a host, a real port, parseable
// From and To addresses without line breaks, a known TLS mode and a positive
// timeout.
func (c MailConfig) Validate() error {
	if strings.TrimSpace(c.Host) == "" {
		return errors.New("smtp host is empty")
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("smtp port %d is outside 1..65535", c.Port)
	}
	if err := validateMailAddress("from", c.From); err != nil {
		return err
	}
	if len(c.To) == 0 {
		return errors.New("smtp has no recipients")
	}
	for _, to := range c.To {
		if err := validateMailAddress("to", to); err != nil {
			return err
		}
	}
	switch c.tlsMode() {
	case mailTLSStartTLS, mailTLSImplicit, mailTLSNone:
	default:
		return fmt.Errorf("smtp TLS mode %q must be starttls, implicit or none", c.TLS)
	}
	if c.Timeout <= 0 {
		return errors.New("smtp timeout must be positive")
	}
	return nil
}

// tlsMode normalizes TLS, treating the empty string as the starttls default.
func (c MailConfig) tlsMode() string {
	mode := strings.ToLower(strings.TrimSpace(c.TLS))
	if mode == "" {
		return mailTLSStartTLS
	}
	return mode
}

func validateMailAddress(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("smtp %s address is empty", field)
	}
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("smtp %s address contains a line break", field)
	}
	if _, err := mail.ParseAddress(value); err != nil {
		return fmt.Errorf("smtp %s address %q does not parse", field, value)
	}
	return nil
}

// Send delivers one plain-text message over SMTP, honoring the context and the
// configured timeout. It talks directly to the server: dial, optional implicit
// TLS, optional STARTTLS, optional AUTH PLAIN, then MAIL/RCPT/DATA/QUIT. The
// connection and the SMTP client are always closed.
func (c MailConfig) Send(ctx context.Context, subject, body string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	timeout := c.Timeout
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	address := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	dialer := &net.Dialer{Timeout: timeout, Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("smtp dial %s: %w", address, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	// A cancellation must also interrupt a blocked read or write.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	// fail prefers the context error: a cancelled send is reported as such,
	// not as the timeout it caused.
	fail := func(prefix string, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%s: %w", prefix, err)
	}

	mode := c.tlsMode()
	if mode == mailTLSImplicit {
		tlsConn := tls.Client(conn, c.tlsConfig())
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fail("smtp TLS handshake", err)
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return fail("smtp greeting", err)
	}
	defer client.Close()

	if mode == mailTLSStartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("server does not advertise STARTTLS")
		}
		if err := client.StartTLS(c.tlsConfig()); err != nil {
			return fail("smtp STARTTLS", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if c.Username != "" {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("server does not advertise AUTH")
		}
		if err := client.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return fail("smtp auth", err)
		}
	}

	// The envelope carries the bare address: a header may have a display name
	// ("ATC <atc@example.com>") but the SMTP command must not.
	envelope := func(value string) string {
		if address, err := mail.ParseAddress(value); err == nil {
			return address.Address
		}
		return value
	}
	if err := client.Mail(envelope(c.From)); err != nil {
		return fail("smtp MAIL FROM", err)
	}
	for _, to := range c.To {
		if err := client.Rcpt(envelope(to)); err != nil {
			return fail("smtp RCPT TO", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return fail("smtp DATA", err)
	}
	if _, err := writer.Write(c.message(subject, body)); err != nil {
		_ = writer.Close()
		return fail("smtp message", err)
	}
	if err := writer.Close(); err != nil {
		return fail("smtp message", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := client.Quit(); err != nil {
		return fail("smtp QUIT", err)
	}
	return nil
}

// tlsConfig is the TLS configuration for STARTTLS and implicit TLS. TLSConfig
// overrides it for tests and private CAs; nil means the default config that
// verifies the certificate against the mail host.
func (c MailConfig) tlsConfig() *tls.Config {
	if c.TLSConfig != nil {
		return c.TLSConfig
	}
	return &tls.Config{ServerName: c.Host}
}

// message renders one RFC 5322 plain-text message with CRLF line endings.
// Every header value is sanitized: a host name or alert message can carry a
// line break and must never inject a header.
func (c MailConfig) message(subject, body string) []byte {
	var b strings.Builder
	header := func(name, value string) {
		b.WriteString(name)
		b.WriteString(": ")
		b.WriteString(sanitizeHeader(value))
		b.WriteString("\r\n")
	}
	header("Date", time.Now().UTC().Format(time.RFC1123Z))
	header("From", c.From)
	header("To", strings.Join(c.To, ", "))
	header("Subject", subject)
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	b.WriteString("\r\n")
	b.WriteString(normalizeCRLF(body))
	return []byte(b.String())
}

// sanitizeHeader replaces line breaks and other control runes with spaces so a
// value can never start a new header line.
func sanitizeHeader(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

// normalizeCRLF rewrites every line ending as CRLF so the body follows the
// message framing.
func normalizeCRLF(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.ReplaceAll(text, "\n", "\r\n")
}
