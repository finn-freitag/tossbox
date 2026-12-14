package tbcli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

type lineReader struct{ r *bufio.Reader }

// readLine reads one line from stdin (shared buffer, so several prompts and
// piped input work together).
func (a *App) readLine() (string, error) {
	if a.in == nil {
		a.in = &lineReader{r: bufio.NewReader(a.Stdin)}
	}
	line, err := a.in.r.ReadString('\n')
	if err == io.EOF && line != "" {
		err = nil
	}
	return strings.TrimRight(line, "\r\n"), err
}

func (a *App) prompt(question string) (string, error) {
	fmt.Fprint(a.Stderr, question)
	return a.readLine()
}

// readSecretTTY turns off terminal echo with stty (Unix) while reading. On
// Windows or without a terminal the input is read as a normal line.
func (a *App) readSecretTTY(question string) (string, error) {
	fmt.Fprint(a.Stderr, question)
	if runtime.GOOS == "windows" || !a.StdinIsTerminal() || a.Stdin != os.Stdin {
		return a.readLine()
	}
	stty := func(arg string) error {
		c := exec.Command("stty", arg)
		c.Stdin = os.Stdin
		return c.Run()
	}
	if err := stty("-echo"); err != nil {
		return a.readLine()
	}
	defer func() {
		stty("echo")
		fmt.Fprintln(a.Stderr)
	}()
	return a.readLine()
}
