package main

import (
	"os"

	"github.com/js0ny/mxpack/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
