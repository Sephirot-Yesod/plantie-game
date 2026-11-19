package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"mime"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeSMTP speaks just enough SMTP to accept one message and hand it to the test.
func fakeSMTP(t *testing.T) (host string, port int, received <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan string, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		r, w := bufio.NewReader(conn), bufio.NewWriter(conn)
		say := func(line string) { _, _ = w.WriteString(line + "\r\n"); _ = w.Flush() }
		say("220 fake.test ESMTP")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					out <- data.String()
					say("250 queued")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				say("250 fake.test")
			case strings.HasPrefix(cmd, "MAIL FROM"), strings.HasPrefix(cmd, "RCPT TO"):
				say("250 ok")
			case cmd == "DATA":
				inData = true
				say("354 go ahead")
			case cmd == "QUIT":
				say("221 bye")
				return
			default:
				say("502 not implemented")
			}
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, out
}

func TestSMTPSendsAReadableUTF8Message(t *testing.T) {
	host, port, received := fakeSMTP(t)
	driver := SMTP{Host: host, Port: port, TLS: "none", From: "plantemoji <no-reply@plantemoji.test>", Timeout: 3 * time.Second}

	body := "你的验证码是 123456。\n\n10 分钟内有效。"
	err := driver.Send(context.Background(), Message{
		Channel: ChannelEmail, To: "anna@example.test", Subject: "你的 plantemoji 验证码：123456", Body: body, Code: "123456",
	})
	if err != nil {
		t.Fatal(err)
	}

	var raw string
	select {
	case raw = <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("the server received no message")
	}
	headers, encoded, ok := strings.Cut(raw, "\r\n\r\n")
	if !ok {
		t.Fatalf("no header/body separator in:\n%s", raw)
	}
	for _, want := range []string{
		"To: <anna@example.test>", `From: "plantemoji" <no-reply@plantemoji.test>`,
		"MIME-Version: 1.0", `Content-Type: text/plain; charset="utf-8"`, "Content-Transfer-Encoding: base64", "Message-ID: <",
	} {
		if !strings.Contains(headers, want) {
			t.Errorf("header %q missing in:\n%s", want, headers)
		}
	}
	// Non-ASCII subjects must be encoded words, and decode back to the original.
	var subject string
	for _, line := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(line, "Subject: ") {
			subject = strings.TrimPrefix(line, "Subject: ")
		}
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(subject)
	if err != nil || decoded != "你的 plantemoji 验证码：123456" || strings.ContainsAny(subject, "你验") {
		t.Errorf("subject %q decodes to %q (%v)", subject, decoded, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(encoded), "\r\n") {
		if len(line) > 76 {
			t.Errorf("body line longer than 76 characters: %d", len(line))
		}
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(encoded), "\r\n", ""))
	if err != nil || string(text) != body {
		t.Errorf("body decodes to %q (%v)", text, err)
	}
}

func TestSMTPReportsFailures(t *testing.T) {
	// Nothing listens here: the caller must get an error within the timeout, not hang.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	driver := SMTP{Host: "127.0.0.1", Port: port, TLS: "none", From: "a@b.test", Timeout: time.Second}
	start := time.Now()
	if err := driver.Send(context.Background(), Message{Channel: ChannelEmail, To: "x@y.test", Body: "hi"}); err == nil {
		t.Error("sending to a closed port succeeded")
	}
	if time.Since(start) > 3*time.Second {
		t.Error("a refused connection took too long to report")
	}
	if err := driver.Send(context.Background(), Message{Channel: ChannelSMS, To: "+4915112345678", Body: "hi"}); err == nil {
		t.Error("the mail driver accepted an SMS")
	}
	if err := (SMTP{From: "not an address"}).Send(context.Background(), Message{Channel: ChannelEmail, To: "x@y.test"}); err == nil {
		t.Error("a broken MAIL_FROM was accepted")
	}
}

func TestRouterAndRecorder(t *testing.T) {
	rec := &Recorder{}
	router := Router{Email: rec}
	if err := router.Send(context.Background(), Message{Channel: ChannelEmail, To: "a@b.test", Code: "111111"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Send(context.Background(), Message{Channel: ChannelEmail, To: "a@b.test", Code: "222222"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Send(context.Background(), Message{Channel: ChannelSMS, To: "+49"}); err == nil {
		t.Error("an SMS without an SMS driver was accepted")
	}
	if last, ok := rec.Last("a@b.test"); !ok || last.Code != "222222" || rec.Count("a@b.test") != 2 {
		t.Errorf("recorder: last=%+v count=%d", last, rec.Count("a@b.test"))
	}
	if _, ok := rec.Last("nobody@b.test"); ok {
		t.Error("recorder invented a message")
	}
}
