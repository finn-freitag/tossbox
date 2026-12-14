package notify

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeSMTP accepts one plain-text mail and returns the DATA part.
func fakeSMTP(t *testing.T) (port int, data chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	data = make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		w := func(s string) { c.Write([]byte(s + "\r\n")) }
		w("220 fake ESMTP")
		var body strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					data <- body.String()
					w("250 queued")
					continue
				}
				body.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.Fields(line)[0]); cmd {
			case "EHLO", "HELO":
				w("250 fake")
			case "MAIL", "RCPT":
				w("250 ok")
			case "DATA":
				inData = true
				w("354 go ahead")
			case "QUIT":
				w("221 bye")
				return
			default:
				w("502 unknown")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, data
}

func TestEmailSend(t *testing.T) {
	port, data := fakeSMTP(t)
	e := NewEmail(SMTPConfig{Host: "127.0.0.1", Port: port, From: "tb@example.com", TLS: "none"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := Message{ID: "x", Title: "web-1 is ready", Body: "The device is up.", Time: time.Now(), DeviceURL: "https://tb.example/devices/1"}
	if err := e.Send(ctx, Channel{Config: map[string]string{"address": "me@example.com"}}, m); err != nil {
		t.Fatal(err)
	}
	got := <-data
	if !strings.Contains(got, "Subject: [TossBox] web-1 is ready") || !strings.Contains(got, "https://tb.example/devices/1") {
		t.Fatalf("mail: %q", got)
	}
	// STARTTLS is required by default: a server without it is refused.
	port2, _ := fakeSMTP(t)
	e2 := NewEmail(SMTPConfig{Host: "127.0.0.1", Port: port2, From: "tb@example.com"})
	if err := e2.Send(ctx, Channel{Config: map[string]string{"address": "me@example.com"}}, m); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("missing STARTTLS accepted: %v", err)
	}
}
