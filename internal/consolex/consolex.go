// Package consolex makes Turkish output readable on the Windows console and offers the small
// pieces the installer wizards of both programs share (interactive prompts, "was I started by
// double-click" detection).
package consolex

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var kernel32 = windows.NewLazySystemDLL("kernel32.dll")

// UTF8 switches the console's input and output code page to UTF-8 (65001) so that the
// UTF-8 text Go writes (ğ ş ı ö ü ç) is shown correctly. It does nothing when there is no console.
func UTF8() {
	kernel32.NewProc("SetConsoleOutputCP").Call(65001)
	kernel32.NewProc("SetConsoleCP").Call(65001)
}

func isConsole(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// Interactive reports whether a person is typing: both stdin and stdout are a console (not a
// pipe or a file). Scripts and the MCP server are never interactive.
func Interactive() bool { return isConsole(os.Stdin) && isConsole(os.Stdout) }

// OwnConsole reports whether this process is the only one attached to its console. That is the
// case when Explorer starts the exe by double-click, or after a "run as administrator"
// relaunch: the console window disappears the moment the program ends, so the wizard waits for Enter.
func OwnConsole() bool {
	var pids [4]uint32
	n, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

// Prompter asks questions on a text terminal. In and Out are injectable so the wizards can be tested.
type Prompter struct {
	In  *bufio.Reader
	Out io.Writer
}

// NewPrompter reads from stdin and writes to stdout.
func NewPrompter() *Prompter { return &Prompter{In: bufio.NewReader(os.Stdin), Out: os.Stdout} }

func (p *Prompter) line() (string, bool) {
	s, err := p.In.ReadString('\n')
	if err != nil && s == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// Ask prints the question (with the default in brackets) and returns the answer, or def when
// the answer is empty or the input has ended.
func (p *Prompter) Ask(q, def string) string {
	if def != "" {
		fmt.Fprintf(p.Out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.Out, "%s: ", q)
	}
	s, ok := p.line()
	if !ok || s == "" {
		return def
	}
	return s
}

// Confirm asks a yes/no question. Accepts e/evet/y/yes and h/hayır/n/no; anything else repeats the question.
func (p *Prompter) Confirm(q string, def bool) bool {
	hint := "[E/h]"
	if !def {
		hint = "[e/H]"
	}
	for {
		fmt.Fprintf(p.Out, "%s %s: ", q, hint)
		s, ok := p.line()
		if !ok {
			return def
		}
		switch strings.ToLower(s) {
		case "":
			return def
		case "e", "evet", "y", "yes":
			return true
		case "h", "hayır", "hayir", "n", "no":
			return false
		}
		fmt.Fprintln(p.Out, "  Lütfen e (evet) veya h (hayır) yazın.")
	}
}

// Choose prints nothing itself: it reads a menu number and returns it ("" when the input ended).
func (p *Prompter) Choose(q string) string {
	fmt.Fprintf(p.Out, "%s: ", q)
	s, _ := p.line()
	return s
}

// Pause waits for Enter (used before a console window that would otherwise vanish).
func (p *Prompter) Pause(msg string) {
	if msg == "" {
		msg = "Pencereyi kapatmak için Enter'a basın"
	}
	fmt.Fprintf(p.Out, "\n%s...", msg)
	p.line()
}
