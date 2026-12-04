// Package ui prints to the terminal. It takes its look from gh-infra: the
// terminal's own red, green, yellow and cyan, bold and faint, the same
// icons, indents and separators. It does not depend on domain packages.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/term"
)

// Styles.
var (
	Green  = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	Red    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	Yellow = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	Cyan   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	Bold   = lipgloss.NewStyle().Bold(true)
	Dim    = lipgloss.NewStyle().Faint(true)
	accent = lipgloss.NewStyle().Foreground(lipgloss.Color("5")).Bold(true)
)

// Icons.
const (
	IconAdd     = "+"
	IconChange  = "~"
	IconRemove  = "-"
	IconSuccess = "✓"
	IconError   = "✗"
	IconWarning = "⚠"
	IconArrow   = "→"
	IconImplied = "↳"
)

// Indents of a plan body.
const (
	IndentRoot = "  "
	IndentItem = "      "
	IndentSub  = "          "
	IndentSub2 = "              "
)

// Separator is the line between the parts of the output.
const Separator = "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

// HeaderColumn is where the right-hand text of a target's header starts.
const HeaderColumn = 60

// Icon returns icon in its color.
func Icon(icon string) string {
	switch icon {
	case IconAdd:
		return Green.Render(icon)
	case IconChange:
		return Yellow.Render(icon)
	case IconRemove, IconError:
		return Red.Render(icon)
	case IconSuccess:
		return Green.Render(icon)
	case IconWarning:
		return Yellow.Render(icon)
	}
	return icon
}

// Printer writes the plan body to out, and progress, errors and summaries
// to err, as gh-infra does. Writes are serialized, so goroutines can report
// progress line by line.
type Printer struct {
	mu       sync.Mutex
	out, err io.Writer
	terminal bool
	width    int
	pending  bool
}

// NewStd returns a printer on stdout and stderr. Colors are dropped when
// the stream is not a terminal or NO_COLOR is set.
func NewStd() *Printer {
	terminal := term.IsTerminal(os.Stdout.Fd())
	width := 0
	if terminal {
		if w, _, err := term.GetSize(os.Stdout.Fd()); err == nil {
			width = w
		}
	}
	return &Printer{
		out:      colorprofile.NewWriter(os.Stdout, os.Environ()),
		err:      colorprofile.NewWriter(os.Stderr, os.Environ()),
		terminal: terminal,
		width:    width,
	}
}

// New returns a printer on out and err with no terminal and no width:
// separators are left out and long lines are not wrapped. Colors are kept
// as given.
func New(out, err io.Writer) *Printer { return &Printer{out: out, err: err} }

// Out is where the printer writes its standard output, for a document
// printed instead of the text.
func (p *Printer) Out() io.Writer { return p.out }

// Err is where the printer writes progress, messages and errors.
func (p *Printer) Err() io.Writer { return p.err }

// Width is the terminal's width, or 0 when there is no terminal.
func (p *Printer) Width() int { return p.width }

// Terminal reports whether stdout is a terminal.
func (p *Printer) Terminal() bool { return p.terminal }

func (p *Printer) write(w io.Writer, s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending {
		_, _ = fmt.Fprintln(w)
		p.pending = false
	}
	_, _ = fmt.Fprint(w, s)
}

// Progress prints one line of progress.
func (p *Printer) Progress(line string) { p.write(p.err, line+"\n") }

// Blank prints an empty line on the progress stream.
func (p *Printer) Blank() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = false
	_, _ = fmt.Fprintln(p.err)
}

// Block prints the lines of one block of the body. Blocks are separated by
// one blank line.
func (p *Printer) Block(lines []string) {
	p.write(p.out, strings.Join(lines, "\n")+"\n")
	p.mu.Lock()
	p.pending = true
	p.mu.Unlock()
}

// Separator prints the separator between parts, on a terminal only.
func (p *Printer) Separator() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = false
	if p.terminal {
		_, _ = fmt.Fprintf(p.err, "\n%s\n\n", Dim.Render(Separator))
	} else {
		_, _ = fmt.Fprintln(p.err)
	}
}

// Summary prints the closing lines after a separator.
func (p *Printer) Summary(msg string) {
	p.Separator()
	p.write(p.err, msg+"\n")
}

// ErrorReport prints a target's error: its name, then the detail indented
// and faint.
func (p *Printer) ErrorReport(name, detail string) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s%s\n", IndentRoot, Bold.Render(name+":"))
	for line := range strings.SplitSeq(detail, "\n") {
		fmt.Fprintf(&b, "%s  %s\n", IndentRoot, Dim.Render(line))
	}
	p.write(p.err, b.String())
}

// Warning prints a warning that belongs to no target.
func (p *Printer) Warning(name, detail string) {
	p.write(p.err, fmt.Sprintf("%s%s %s  %s\n", IndentRoot, Icon(IconWarning), Bold.Render(name), detail))
}

// Error prints an error that ends the command.
func (p *Printer) Error(err error) {
	msg := strings.ReplaceAll(err.Error(), "\n", "\n"+IndentRoot)
	p.write(p.err, fmt.Sprintf("%s %s\n", Red.Render("Error:"), msg))
}

// Message prints a line on the progress stream.
func (p *Printer) Message(msg string) { p.write(p.err, msg+"\n") }

// Header returns the first line of a target's block: the icon, the kind
// faint, the name bold, and right faint from HeaderColumn on.
func Header(icon, kind, name, right string) string {
	line := IndentRoot + Icon(icon) + " " + Dim.Render(kind) + " " + Bold.Render(name)
	width := len(IndentRoot) + 2 + utf8.RuneCountInString(kind) + 1 + utf8.RuneCountInString(name)
	if right != "" {
		line += strings.Repeat(" ", max(2, HeaderColumn-width)) + Dim.Render(right)
	}
	return line
}

// Prompt is the question apply asks before it writes.
func Prompt(title string) string {
	return fmt.Sprintf("\n%s %s  %s %s   %s %s ", accent.Render(">"), accent.Render(title),
		Green.Render("y"), Dim.Render("yes"), Red.Render("n"), Dim.Render("no"))
}

// Answer is the line that replaces the prompt once answered.
func Answer(title string, yes bool) string {
	a := Red.Render("No")
	if yes {
		a = Green.Render("Yes")
	}
	return fmt.Sprintf("%s %s %s", accent.Render(">"), accent.Render(title), a)
}

// Disable drops every style, for tests that compare plain text.
func Disable() {
	Green, Red, Yellow, Cyan = lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle()
	Bold, Dim, accent = lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle()
}
