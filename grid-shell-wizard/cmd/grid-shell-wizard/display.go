package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
)

func printStatus(out io.Writer, text string) {
	for _, line := range strings.Split(text, "\n") {
		printWrapped(out, line, "")
	}
}

func printSection(out io.Writer, title string, lines ...string) {
	if out == nil {
		return
	}
	if terminalOutput(out) && os.Getenv("NO_COLOR") == "" {
		title = lipgloss.NewStyle().Bold(true).Render(title)
	}
	fmt.Fprintf(out, "\n%s\n", title)
	for _, line := range lines {
		printWrapped(out, line, "")
	}
}

func printWrapped(out io.Writer, text, indent string) {
	if out == nil {
		return
	}
	if text == "" {
		fmt.Fprintln(out)
		return
	}
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "http") || strings.HasPrefix(text, "grid-shell-wizard ") {
		fmt.Fprintln(out, indent+text)
		return
	}
	width := 78 - len(indent)
	if file, ok := out.(interface{ Fd() uintptr }); ok && terminalOutput(out) {
		if columns, _, err := term.GetSize(file.Fd()); err == nil && columns > 20 && columns < width {
			width = columns - len(indent)
		}
	}
	for len(text) > width {
		cut := strings.LastIndexByte(text[:width+1], ' ')
		if cut <= 0 {
			break
		}
		fmt.Fprintln(out, indent+text[:cut])
		text = text[cut+1:]
	}
	fmt.Fprintln(out, indent+text)
}

func (w *wizard) step(index, total int, title string) error {
	if index > 1 && !w.o.AutoProgress && !w.o.Yes && !w.c.nonInteractive {
		answer, err := w.c.choose("Continue to "+title+"?", []choice{
			{"Continue", "continue"},
			{"Cancel", "cancel"},
		}, "continue")
		if err != nil && !errors.Is(err, huh.ErrUserAborted) {
			return err
		}
		if answer != "continue" {
			return fmt.Errorf("stopped before %s; rerun the wizard to continue", title)
		}
	}
	printSection(w.c.out, fmt.Sprintf("Step %d of %d: %s", index, total, title))
	w.logEvent("INFO", fmt.Sprintf("step: entered; index=%d; total=%d; title=%s", index, total, title))
	return nil
}

func (w *wizard) logEvent(level, message string) {
	if w.sessionLog != nil {
		fmt.Fprint(w.sessionLog, diagnosticLine(level, "Wizard", message))
	}
	if w.c != nil && w.c.ctx != nil {
		diagnosticRecord(w.c.ctx, level, "Wizard", message)
	}
}

func terminalOutput(out io.Writer) bool {
	file, ok := out.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(file.Fd()) && os.Getenv("TERM") != "dumb"
}

func (c *console) formsEnabled() bool {
	return !c.nonInteractive && c.terminalInput != nil && terminalOutput(c.out)
}

func (c *console) newForm(field huh.Field, options ...tea.ProgramOption) *huh.Form {
	theme := huh.ThemeBase()
	plain := lipgloss.NewStyle()
	theme.Form.Base, theme.Group.Base = plain, plain
	theme.Focused.Base, theme.Blurred.Base = plain, plain
	theme.Focused.Card, theme.Blurred.Card = plain, plain
	theme.Focused.SelectSelector = plain.SetString("❯ ")
	theme.Focused.FocusedButton = plain.Bold(true).MarginRight(2).Transform(func(label string) string { return "❯ " + label })
	theme.Focused.BlurredButton = plain.PaddingLeft(2).MarginRight(2)
	theme.Focused.Title = plain.Bold(true)
	theme.Blurred.Title = plain
	options = append(options, tea.WithoutSignalHandler())
	form := huh.NewForm(huh.NewGroup(field)).WithProgramOptions(options...).WithTheme(theme).WithInput(terminalKeyReader{c.terminalInput}).WithOutput(c.out).WithWidth(76)
	if file, ok := c.out.(interface{ Fd() uintptr }); ok {
		if width, _, err := term.GetSize(file.Fd()); err == nil && width > 0 && width < 76 {
			form.WithWidth(width)
		}
	}
	return form
}

func (c *console) form(field huh.Field) error { return c.newForm(field).RunWithContext(c.context()) }

func (c *console) binaryForm(title, left, right string, selected *bool, keys *huh.KeyMap) error {
	field := huh.NewConfirm().Title(title).Affirmative(left).Negative(right).Value(selected).WithButtonAlignment(lipgloss.Left)
	keys.Confirm.Toggle.SetHelp("←/→", "move")
	keys.Confirm.Submit.SetHelp("enter", "select")
	directionalKeys := tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
		key, ok := msg.(tea.KeyMsg)
		if !ok {
			return msg
		}
		switch key.String() {
		case "left", "h":
			if *selected {
				return nil
			}
			return tea.KeyMsg{Type: tea.KeyLeft}
		case "right", "l":
			if !*selected {
				return nil
			}
			return tea.KeyMsg{Type: tea.KeyRight}
		default:
			return msg
		}
	})
	return c.newForm(field, directionalKeys).WithKeyMap(keys).RunWithContext(c.context())
}

func resultLine(out io.Writer, text string, failed bool) string {
	marker := "OK "
	if failed {
		marker = "Failed: "
	}
	if terminalOutput(out) {
		marker = "✓ "
		if failed {
			marker = "× "
		}
	}
	return marker + text
}

func printSuccess(out io.Writer, text string) { printStatus(out, resultLine(out, text, false)) }

type taskResult struct{ err error }

var gridSpinner = spinner.Spinner{
	Frames: []string{"⠾⠇", "⠷⠇", "⠿⠆", "⠿⠅", "⠿⠃", "⠟⠇", "⠻⠇", "⠽⠇"},
	FPS:    100 * time.Millisecond,
}

type taskProgress struct {
	spinner spinner.Model
	active  string
	started time.Time
	result  *taskResult
	wait    tea.Cmd
}

func (m taskProgress) Init() tea.Cmd { return tea.Batch(m.spinner.Tick, m.wait) }
func (m taskProgress) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	if result, ok := message.(taskResult); ok {
		m.result = &result
		return m, tea.Quit
	}
	var command tea.Cmd
	m.spinner, command = m.spinner.Update(message)
	return m, command
}
func (m taskProgress) View() string {
	if m.result != nil {
		return ""
	}
	return fmt.Sprintf("%s %s (%s)", m.spinner.View(), m.active, time.Since(m.started).Truncate(time.Second))
}

func (c *console) task(active, completed string, work func() error) error {
	if !terminalOutput(c.out) || c.nonInteractive {
		printStatus(c.out, active)
		err := work()
		text := completed
		if err != nil {
			text = active
		}
		printStatus(c.out, resultLine(c.out, text, err != nil))
		return err
	}
	done := make(chan struct{})
	var workErr error
	go func() { defer close(done); workErr = work() }()
	model := taskProgress{spinner: spinner.New(spinner.WithSpinner(gridSpinner)), active: active, started: time.Now(), wait: func() tea.Msg { <-done; return taskResult{workErr} }}
	_, renderErr := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(c.out), tea.WithoutSignalHandler()).Run()
	<-done
	text := completed
	if workErr != nil {
		text = active
	}
	printStatus(c.out, resultLine(c.out, text, workErr != nil))
	if workErr != nil {
		return workErr
	}
	return renderErr
}

func (w *wizard) task(active, completed string, work func() error) error {
	if w.c == nil {
		return work()
	}
	start := time.Now()
	w.logEvent("DEBUG", "task: start; action="+active)
	err := w.c.task(active, completed, work)
	if err != nil {
		w.logEvent("ERROR", fmt.Sprintf("task: failed; action=%s; duration=%s; error=%v", active, time.Since(start).Truncate(time.Millisecond), err))
	} else {
		w.logEvent("INFO", fmt.Sprintf("task: complete; action=%s; duration=%s", completed, time.Since(start).Truncate(time.Millisecond)))
	}
	return err
}

type choice struct{ label, value string }

func (c *console) choose(title string, choices []choice, initial string) (string, error) {
	if c.nonInteractive {
		return "", fmt.Errorf("%s: supply the required flag in non-interactive mode", title)
	}
	if len(choices) == 0 {
		return "", fmt.Errorf("%s: no choices available", title)
	}
	selected := initial
	validInitial := false
	for _, item := range choices {
		if item.value == selected {
			validInitial = true
		}
	}
	if !validInitial {
		selected = choices[0].value
	}
	if c.formsEnabled() {
		keys := huh.NewDefaultKeyMap()
		keys.Quit.SetKeys("ctrl+c", "q")
		keys.Quit.SetHelp("q", "cancel")
		fmt.Fprintln(c.out)
		if len(choices) == 2 {
			left := selected == choices[0].value
			keys.Confirm.Accept.SetEnabled(false)
			keys.Confirm.Reject.SetEnabled(false)
			if err := c.binaryForm(title, choices[0].label, choices[1].label, &left, keys); err != nil {
				return "", fmt.Errorf("selection cancelled: %w", err)
			}
			if left {
				return choices[0].value, nil
			}
			return choices[1].value, nil
		}
		options := make([]huh.Option[string], len(choices))
		for index, item := range choices {
			options[index] = huh.NewOption(item.label, item.value)
		}
		field := huh.NewSelect[string]().Title(title).Options(options...).Value(&selected)
		keys.Select.Filter.SetEnabled(false)
		keys.Select.Up.SetHelp("↑/k", "up")
		keys.Select.Down.SetHelp("↓/j", "down")
		keys.Select.Submit.SetHelp("enter", "select")
		if err := c.newForm(field).WithKeyMap(keys).RunWithContext(c.context()); err != nil {
			return "", fmt.Errorf("selection cancelled: %w", err)
		}
		return selected, nil
	}
	printSection(c.out, title)
	for index, item := range choices {
		printStatus(c.out, fmt.Sprintf("%d. %s", index+1, item.label))
	}
	answer, err := c.ask("Choose a number or value (Enter keeps " + selected + ")")
	if err != nil {
		return "", err
	}
	if answer == "" {
		return selected, nil
	}
	for _, item := range choices {
		if answer == item.value {
			return item.value, nil
		}
	}
	for index, item := range choices {
		if answer == fmt.Sprint(index+1) {
			return item.value, nil
		}
	}
	return "", fmt.Errorf("selection cancelled or invalid; choose one of the listed values")
}
