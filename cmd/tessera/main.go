package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/ashita-ai/tessera/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().Execute(); err != nil {
		if !errors.Is(err, cli.ErrBreaking) && !errors.Is(err, cli.ErrMissingBaseline) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
