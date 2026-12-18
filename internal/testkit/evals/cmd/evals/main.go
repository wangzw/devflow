package main

import (
	"os"

	// Import the scenarios package to register all evaluation scenarios.
	_ "github.com/wangzw/devflow/internal/testkit/evals/scenarios"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func main() {
	os.Exit(evals.RunCLI(os.Args[1:], os.Stdout, os.Stderr))
}
