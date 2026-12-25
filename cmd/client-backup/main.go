package main

import (
	"os"

	"tools-client-backup/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:]))
}
