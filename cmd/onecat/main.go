package main

import (
	"context"
	"os"

	"github.com/monshunter/onecat/internal/cli"
)

var version = "dev"

func main() {
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, version))
}
