package main

import (
	"os"

	"github.com/cottondesu/mandala/internal/mandala"
)

func main() {
	os.Exit(mandala.RunCurrentDirectory(os.Args[1:], os.Stdout, os.Stderr))
}
