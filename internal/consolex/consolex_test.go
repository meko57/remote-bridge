package consolex

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestPrompter(t *testing.T) {
	var out bytes.Buffer
	p := &Prompter{In: bufio.NewReader(strings.NewReader("\nmerhaba\nx\nevet\nh\n")), Out: &out}
	if got := p.Ask("soru", "varsayilan"); got != "varsayilan" {
		t.Fatalf("empty answer must give the default, got %q", got)
	}
	if got := p.Ask("soru", ""); got != "merhaba" {
		t.Fatalf("got %q", got)
	}
	if !p.Confirm("emin misiniz?", false) { // "x" is retried, "evet" is yes
		t.Fatal("evet must be yes")
	}
	if p.Confirm("emin misiniz?", true) {
		t.Fatal("h must be no")
	}
	// the input ended: defaults apply, nothing loops forever
	if !p.Confirm("son", true) || p.Ask("son", "d") != "d" {
		t.Fatal("EOF must give the defaults")
	}
}
