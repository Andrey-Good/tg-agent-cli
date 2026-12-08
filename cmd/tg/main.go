package main

import (
	"os"
	_ "time/tzdata" // Embed IANA timezone database so --tz works cleanly on Windows.

	"tg-agent-cli/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], cli.Options{}))
}
