package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailLines(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "log")
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", i%3))
		b.WriteString("\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := tailLines(p, 5)
	if len(lines) != 5 {
		t.Fatalf("got %d lines", len(lines))
	}
	if !strings.HasPrefix(lines[4], "line ") {
		t.Fatalf("unexpected tail: %+v", lines)
	}
	if got := tailLines(filepath.Join(dir, "missing"), 3); got != nil {
		t.Fatalf("missing file should return nil, got %v", got)
	}
}

func TestOriginOK(t *testing.T) {
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true},
		{"null", true},
		{"http://127.0.0.1:18787", true},
		{"http://evil.example", false},
		{"not a url", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("POST", "http://127.0.0.1:18787/api/send", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := originOK(req); got != tc.want {
			t.Fatalf("origin %q: got %v want %v", tc.origin, got, tc.want)
		}
	}
}

func TestExpandTemplate(t *testing.T) {
	if got := expandTemplate("批 {n}/{total}", 3, 10); got != "批 3/10" {
		t.Fatalf("got %q", got)
	}
	if got := expandTemplate("plain", 1, 1); got != "plain" {
		t.Fatalf("got %q", got)
	}
	if got := expandTemplate("{x} {n}", 2, 2); got != "{x} 2" {
		t.Fatalf("got %q", got)
	}
}

func TestForwardedFlags(t *testing.T) {
	f := &commonFlags{port: 5000, group: "239.1.1.1", peers: stringList{"10.0.0.2:5000"}, interfaces: stringList{"eth0"}, noMulticast: true}
	args := strings.Join(f.forwarded(), " ")
	for _, want := range []string{"--port 5000", "--group 239.1.1.1", "--peer 10.0.0.2:5000", "--interface eth0", "--no-multicast"} {
		if !strings.Contains(args, want) {
			t.Fatalf("forwarded args %q missing %q", args, want)
		}
	}
}

func TestHostOf(t *testing.T) {
	if got := hostOf("127.0.0.1:8787"); got != "127.0.0.1" {
		t.Fatalf("got %q", got)
	}
	if got := hostOf("0.0.0.0:8787"); got != "0.0.0.0" {
		t.Fatalf("got %q", got)
	}
}
