package main

import (
	"fmt"
	"os"

	"github.com/bpineau/convene/internal/cli"
)

var version = "dev"

func main() {
	sfs, err := skillFS()
	if err != nil {
		fmt.Fprintf(os.Stderr, "convene: internal skill fs error: %v\n", err)
		os.Exit(1)
	}
	os.Exit(cli.Run(os.Args[1:], cli.Deps{
		Version: version,
		SkillFS: sfs,
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}))
}
