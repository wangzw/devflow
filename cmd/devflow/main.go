package main

import (
	"os"

	"github.com/wangzw/devflow/internal/host"
)

func main() {
	os.Exit(host.Main(os.Args[1:], os.Stdout, os.Stderr))
}
