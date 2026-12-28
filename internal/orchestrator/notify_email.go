package orchestrator

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
)

// emailTimeout bounds one SMTP conversation, from dial to QUIT. Mail servers
// are slower to answer than a webhook endpoint.
const emailTimeout = 20 * time.Second

// emailTLSConfig is the TLS used for smtps and STARTTLS. Tests replace it to
// trust their own server.
var emailTLSConfig = func(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

// sendEmail delivers an email destination's stored message over SMTP. TLS is
// required (smtps, or STARTTLS on smtp) unless the server is on a loopback
// address. A 4xx reply or a network error is retried; a 5xx reply is not.
// Errors never carry the URL or its credentials.
func sendEmail(ctx context.Context, rawURL string, body []byte) webhookResult {
	t, err := config.ParseEmailURL(rawURL)
	if err != nil {
		return webhookResult{err: errors.New("email destination: " + err.Error())}
	}
	var msg emailMessage
	if err := json.Unmarshal(body, &msg); err != nil || msg.Subject == "" {
		return webhookResult{err: errors.New("email destination: the payload is not an email message")}
	}
	raw, err := buildEmail(t, msg, time.Now())
	if err != nil {
		return webhookResult{err: err}
	}

	ctx, cancel := context.WithTimeout(ctx, emailTimeout)
	defer cancel()
	dialer := &net.Dialer{Timeout: emailTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", t.Addr)
	if err != nil {
		return webhookResult{retryable: true, err: fmt.Errorf("connect to the mail server: %w", stripAddrErr(err))}
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	// Close the connection when the context ends, so a stalled server
	// returns at once on shutdown.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if t.ImplicitTLS {
		tc := tls.Client(conn, emailTLSConfig(t.Host))
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return webhookResult{retryable: true, err: fmt.Errorf("TLS with the mail server: %w", stripAddrErr(err))}
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, t.Host)
	if err != nil {
		_ = conn.Close()
		return smtpResult("greeting", err)
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return smtpResult("EHLO", err)
	}
	if !t.ImplicitTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(emailTLSConfig(t.Host)); err != nil {
				return smtpResult("STARTTLS", err)
			}
		} else if !isLoopbackHost(t.Host) {
			return webhookResult{err: errors.New("the mail server offers no STARTTLS; use smtps:// or a server with TLS")}
		}
	}
	if t.HasAuth {
		if ok, _ := c.Extension("AUTH"); !ok {
			return webhookResult{err: errors.New("the mail server offers no AUTH; remove the user name from the URL")}
		}
		if err := c.Auth(smtp.PlainAuth("", t.Username, t.Password, t.Host)); err != nil {
			return smtpResult("login", err)
		}
	}
	if err := c.Mail(t.From); err != nil {
		return smtpResult("MAIL FROM", err)
	}
	for _, to := range t.To {
		if err := c.Rcpt(to); err != nil {
			return smtpResult("RCPT TO", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return smtpResult("DATA", err)
	}
	if _, err := w.Write(raw); err != nil {
		return smtpResult("DATA", err)
	}
	if err := w.Close(); err != nil {
		return smtpResult("DATA", err)
	}
	_ = c.Quit()
	return webhookResult{status: 250}
}

// smtpResult maps an SMTP error: a reply carries its code, and 4xx is
// transient; anything without a reply is a connection problem and retried.
func smtpResult(step string, err error) webhookResult {
	var reply *textproto.Error
	if errors.As(err, &reply) {
		return webhookResult{
			status:    reply.Code,
			retryable: reply.Code >= 400 && reply.Code < 500,
			err:       fmt.Errorf("mail server refused %s: %d %s", step, reply.Code, reply.Msg),
		}
	}
	return webhookResult{retryable: true, err: fmt.Errorf("mail server %s: %w", step, stripAddrErr(err))}
}

// stripAddrErr drops the dial address from a net error: it is harmless, but
// keeps errors short and alike across destinations.
func stripAddrErr(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// buildEmail renders the message: plain text in UTF-8, quoted-printable,
// marked as automatic so mail clients do not auto-reply to it.
func buildEmail(t config.EmailTarget, msg emailMessage, now time.Time) ([]byte, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	domain := "platform.local"
	if i := strings.LastIndexByte(t.From, '@'); i >= 0 {
		domain = t.From[i+1:]
	}
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	header("From", mime.QEncoding.Encode("utf-8", "Delta Agent")+" <"+t.From+">")
	header("To", strings.Join(t.To, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", strings.ReplaceAll(msg.Subject, "\n", " ")))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id[:])+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	header("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(strings.ReplaceAll(msg.Text, "\n", "\r\n"))); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
