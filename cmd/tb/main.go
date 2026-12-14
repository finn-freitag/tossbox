// Command tb is the command-line client for the Tossbox REST API: create,
// connect to and delete throwaway devices from a terminal or CI.
// See docs/CLI.md.
package main

import (
	"os"

	"github.com/finn-freitag/tossbox/internal/tbcli"
)

func main() {
	os.Exit(tbcli.New().Run(os.Args[1:]))
}
