package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

// Brevo sends e-mail through Brevo's transactional API, the provider the plantie system
// uses. The sender address must be one that is verified in the Brevo account.
type Brevo struct {
	APIKey string
	From   string // "Name <address>"
	// URL is the endpoint; empty means Brevo's own.
	URL    string
	Client *http.Client
	// Sandbox asks Brevo to check the request and then drop the message instead of
	// delivering it: for trying out an account without mailing anyone.
	Sandbox bool
}

const brevoURL = "https://api.brevo.com/v3/smtp/email"

// Send implements Notifier.
func (b Brevo) Send(ctx context.Context, m Message) error {
	from, err := mail.ParseAddress(b.From)
	if err != nil {
		return fmt.Errorf("brevo: sender %q: %w", b.From, err)
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("brevo: recipient: %w", err)
	}
	sender := map[string]string{"email": from.Address}
	if from.Name != "" {
		sender["name"] = from.Name
	}
	payload := map[string]any{
		"sender": sender, "to": []map[string]string{{"email": to.Address}},
		"subject": m.Subject, "textContent": m.Body,
	}
	if b.Sandbox {
		payload["headers"] = map[string]string{"X-Sib-Sandbox": "drop"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := b.URL
	if url == "" {
		url = brevoURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("api-key", b.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("brevo: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	var refusal struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
	_ = json.Unmarshal(raw, &refusal)
	return &RefusedError{Status: res.StatusCode, Code: refusal.Code, Detail: refusal.Message}
}

// RefusedError is a refusal by the mail provider.
type RefusedError struct {
	Status int
	Code   string // the provider's short code, e.g. "unauthorized"
	// Detail is the provider's own explanation. It can repeat the recipient's address, so
	// it is not part of Error(): show it only where the recipient is nobody's address.
	Detail string
}

func (e *RefusedError) Error() string { return fmt.Sprintf("brevo: status %d (%s)", e.Status, e.Code) }

// Reserved reports whether no mailbox can exist at an e-mail address, because its domain
// is set aside for examples and tests (RFC 2606 and RFC 6761): example.com and its
// siblings, and everything under .test, .example, .invalid and .localhost.
func Reserved(address string) bool {
	at := strings.LastIndexByte(address, '@')
	if at < 0 {
		return false
	}
	domain := strings.ToLower(strings.TrimSuffix(address[at+1:], "."))
	for _, name := range []string{"example.com", "example.net", "example.org"} {
		if domain == name || strings.HasSuffix(domain, "."+name) {
			return true
		}
	}
	for _, tld := range []string{"test", "example", "invalid", "localhost"} {
		if domain == tld || strings.HasSuffix(domain, "."+tld) {
			return true
		}
	}
	return false
}

// SkipReserved leaves out e-mail that cannot arrive. With a real provider, mail to
// made-up addresses bounces and counts against the sender's reputation; in a test
// environment such addresses are the normal case, and their codes are read through the
// developer tools instead.
type SkipReserved struct {
	Next Notifier
	Log  *slog.Logger
}

// Send implements Notifier.
func (s SkipReserved) Send(ctx context.Context, m Message) error {
	if m.Channel == ChannelEmail && Reserved(m.To) {
		if s.Log != nil {
			s.Log.Info("message not sent: the address is reserved for tests", "channel", m.Channel)
		}
		return nil
	}
	return s.Next.Send(ctx, m)
}

// Limited stops sending when Allow refuses: a ceiling on what one environment may send
// through a mail account it shares with others.
type Limited struct {
	Next  Notifier
	Allow func(ctx context.Context) error
}

// Send implements Notifier.
func (l Limited) Send(ctx context.Context, m Message) error {
	if l.Allow != nil {
		if err := l.Allow(ctx); err != nil {
			return fmt.Errorf("notify: the sending limit is reached: %w", err)
		}
	}
	return l.Next.Send(ctx, m)
}
