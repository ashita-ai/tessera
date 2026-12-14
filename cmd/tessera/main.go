package main

import (
	"os"

	"github.com/ashita-ai/tessera/internal/cli"
)

func main() {
	cmd, err := cli.NewRootCmd().ExecuteC()
	if err != nil {
		cli.ReportError(cmd, err)
		os.Exit(1)
	}
}
