package main

import (
	"net"
	"strings"
	"testing"
	"unicode"

	"vdsbridge/internal/agent/winsvc"
)

func TestGenPasswordMeetsComplexityRules(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		pw, err := genPassword(20)
		if err != nil {
			t.Fatal(err)
		}
		if len(pw) != 20 {
			t.Fatalf("length %d", len(pw))
		}
		var up, lo, dg, sy bool
		for _, r := range pw {
			switch {
			case unicode.IsUpper(r):
				up = true
			case unicode.IsLower(r):
				lo = true
			case unicode.IsDigit(r):
				dg = true
			default:
				sy = true
			}
			if strings.ContainsRune("0O1lI", r) {
				t.Fatalf("look-alike character %q in %q", r, pw)
			}
		}
		if !(up && lo && dg && sy) {
			t.Fatalf("password %q lacks a character class", pw)
		}
		if seen[pw] {
			t.Fatalf("duplicate password %q", pw)
		}
		seen[pw] = true
	}
	if pw, _ := genPassword(3); len(pw) < 12 {
		t.Fatalf("too short a request must be raised, got %d", len(pw))
	}
}

func TestValidUserName(t *testing.T) {
	for _, ok := range []string{"VdsClaude", "claude-bot", "a"} {
		if err := winsvc.ValidUserName(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "has space", `a\b`, "a/b", "a:b", "trailing.", "x@y", strings.Repeat("a", 21)} {
		if err := winsvc.ValidUserName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestReorderFlagsAfterSubcommand(t *testing.T) {
	got := reorder([]string{"create", "--name", "Bot", "--standard"})
	want := []string{"--name", "Bot", "--standard", "create"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestPublicIPv4(t *testing.T) {
	for ip, want := range map[string]bool{
		"93.184.216.34": true, "8.8.8.8": true,
		"10.0.0.5": false, "192.168.1.2": false, "172.16.4.4": false, "127.0.0.1": false,
		"169.254.1.1": false, "100.64.1.1": false, "224.0.0.1": false, "0.0.0.0": false,
	} {
		if got := isPublicIPv4(net.ParseIP(ip)); got != want {
			t.Errorf("isPublicIPv4(%s)=%v, want %v", ip, got, want)
		}
	}
}
